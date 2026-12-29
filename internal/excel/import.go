package excel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"verity-qa/internal/auth"
)

var (
	ErrValidationFailed         = errors.New("workbook validation failed")
	ErrModifiedTestCasesConfirm = errors.New("modified existing test cases require version confirmation")
)

// ModifiedTestCase describes an existing test case whose Excel row differs from the stored version.
type ModifiedTestCase struct {
	Code           string
	Title          string
	CurrentVersion int
	ChangedFields  []string
}

// ValidationError describes a structural or row-level problem in an uploaded workbook.
type ValidationError struct {
	Sheet   string
	Row     int
	Column  string
	Message string
}

// ParsedExecution represents a row from Sheet 06 Test Execution History.
type ParsedExecution struct {
	ExecCode     string
	TestCaseCode string
	BuildVersion string
	Environment  string
	ExecutedAt   time.Time
	ExecutedBy   string
	ActualResult string
	Status       string
	Notes        string
}

// ParsedEvidence represents a row from Sheet 07 Evidence & Log Register.
type ParsedEvidence struct {
	Code         string
	TestCaseCode string
	ExecCode     string
	FileName     string
	FileFormat   string
	StorageKey   string
}

// ParsedWorkbook holds validated records extracted from the 12-sheet workbook.
type ParsedWorkbook struct {
	ProjectName     string
	ReleaseVersion  string
	BuildUnderTest  string
	TestCases       []ExportTestCase
	Executions      []ParsedExecution
	Evidence        []ParsedEvidence
	Defects         []ExportDefect
	Requirements    []ExportRequirement
	SampleRowsFound int
}

// ImportSummary reports the outcome of a transactional workbook import.
type ImportSummary struct {
	TestCasesCreated    int
	TestCasesUpdated    int
	TestCasesSkipped    int
	ModifiedCases       []ModifiedTestCase
	InstancesCreated    int
	ExecutionsCreated   int
	EvidenceCreated     int
	RequirementsCreated int
	RequirementsSkipped int
	DefectsCreated      int
	DefectsSkipped      int
	SampleRowsIgnored   int
}

var expectedHeaders = map[string][]string{
	"04 Master Test Catalogue": {"Test ID", "Test Name", "Testing Category"},
	"05 Detailed Test Cases":   {"Test Case ID", "Related Test ID", "Test Category", "Test Name"},
	"06 Test Execution History": {"Execution ID", "Test Case ID", "Test ID"},
	"09 Defect Register":       {"Defect ID", "Related Test ID", "Related Test Case ID"},
	"10 Traceability Matrix":   {"Requirement ID", "Requirement Description", "Module"},
}

// ValidateWorkbook verifies all 12 sheets, expected headers, and row-level data integrity.
func ValidateWorkbook(f *excelize.File) (ParsedWorkbook, []ValidationError) {
	var errs []ValidationError
	var parsed ParsedWorkbook

	sheetSet := make(map[string]bool)
	for _, s := range f.GetSheetList() {
		sheetSet[s] = true
	}

	for _, req := range RequiredSheets {
		if !sheetSet[req] {
			errs = append(errs, ValidationError{
				Sheet:   req,
				Row:     0,
				Column:  "—",
				Message: fmt.Sprintf("Missing required sheet %q", req),
			})
		}
	}
	if len(errs) > 0 {
		return parsed, errs
	}

	// Read Sheet 01 Overview metadata.
	parsed.ProjectName, _ = f.GetCellValue("01 Overview & Instructions", "C6")
	parsed.ReleaseVersion, _ = f.GetCellValue("01 Overview & Instructions", "C7")
	parsed.BuildUnderTest, _ = f.GetCellValue("01 Overview & Instructions", "C8")

	// Validate key header columns on row 5.
	for sheet, prefix := range expectedHeaders {
		rows, err := f.GetRows(sheet)
		if err != nil || len(rows) < 5 {
			errs = append(errs, ValidationError{Sheet: sheet, Row: 5, Column: "A", Message: "Missing header row 5"})
			continue
		}
		hdr := rows[4]
		for i, want := range prefix {
			if i >= len(hdr) || strings.TrimSpace(hdr[i]) != want {
				col, _ := excelize.ColumnNumberToName(i + 1)
				errs = append(errs, ValidationError{
					Sheet:   sheet,
					Row:     5,
					Column:  col,
					Message: fmt.Sprintf("Expected header %q, got %q", want, safeIdx(hdr, i)),
				})
			}
		}
	}
	if len(errs) > 0 {
		return parsed, errs
	}

	// Build category lookup from Sheet 04.
	catByTestID := make(map[string]string)
	moduleByTestID := make(map[string]string)
	priorityByTestID := make(map[string]string)
	if catRows, err := f.GetRows("04 Master Test Catalogue"); err == nil {
		for i := 5; i < len(catRows); i++ {
			row := catRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 16) {
				parsed.SampleRowsFound++
				continue
			}
			testID := strings.TrimSpace(safeIdx(row, 0))
			if testID != "" {
				catByTestID[testID] = strings.TrimSpace(safeIdx(row, 2))
				moduleByTestID[testID] = strings.TrimSpace(safeIdx(row, 3))
				priorityByTestID[testID] = strings.TrimSpace(safeIdx(row, 10))
			}
		}
	}

	// Parse Sheet 05 Detailed Test Cases.
	if tcRows, err := f.GetRows("05 Detailed Test Cases"); err == nil {
		for i := 5; i < len(tcRows); i++ {
			row := tcRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 21) {
				parsed.SampleRowsFound++
				continue
			}
			rowNum := i + 1
			code := strings.TrimSpace(safeIdx(row, 0))
			testID := strings.TrimSpace(safeIdx(row, 1))
			cat := strings.TrimSpace(safeIdx(row, 2))
			if cat == "" || strings.HasPrefix(cat, "⚠") {
				cat = catByTestID[testID]
			}
			if cat == "" {
				cat = "Core workflows"
			}
			title := strings.TrimSpace(safeIdx(row, 3))
			steps := strings.TrimSpace(safeIdx(row, 9))
			expected := strings.TrimSpace(safeIdx(row, 10))

			if code == "" {
				errs = append(errs, ValidationError{Sheet: "05 Detailed Test Cases", Row: rowNum, Column: "A", Message: "Test Case ID is required"})
			}
			if title == "" {
				errs = append(errs, ValidationError{Sheet: "05 Detailed Test Cases", Row: rowNum, Column: "D", Message: "Test Name is required"})
			}
			if steps == "" {
				errs = append(errs, ValidationError{Sheet: "05 Detailed Test Cases", Row: rowNum, Column: "J", Message: "Execution Steps are required"})
			}
			if expected == "" {
				errs = append(errs, ValidationError{Sheet: "05 Detailed Test Cases", Row: rowNum, Column: "K", Message: "Expected Output is required"})
			}

			pri := priorityByTestID[testID]
			if pri != "Critical" && pri != "High" && pri != "Medium" && pri != "Low" {
				pri = "Medium"
			}

			scenType := normalizeScenarioType(safeIdx(row, 4))

			parsed.TestCases = append(parsed.TestCases, ExportTestCase{
				Code:           code,
				TestID:         testID,
				Category:       cat,
				Module:         moduleByTestID[testID],
				ScenarioType:   scenType,
				Title:          title,
				Description:    strings.TrimSpace(safeIdx(row, 5)),
				Preconditions:  strings.TrimSpace(safeIdx(row, 6)),
				Inputs:         strings.TrimSpace(safeIdx(row, 8)),
				Steps:          steps,
				ExpectedResult: expected,
				Priority:       pri,
			})
		}
	}

	// Parse Sheet 06 Test Execution History.
	if exRows, err := f.GetRows("06 Test Execution History"); err == nil {
		for i := 5; i < len(exRows); i++ {
			row := exRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 18) {
				parsed.SampleRowsFound++
				continue
			}
			rowNum := i + 1
			execCode := strings.TrimSpace(safeIdx(row, 0))
			tcCode := strings.TrimSpace(safeIdx(row, 1))
			if execCode == "" || tcCode == "" {
				continue // Skip trailing empty/formula-only rows without execution ID & test case ID.
			}
			buildVer := strings.TrimSpace(safeIdx(row, 3))
			if buildVer == "" {
				buildVer = strings.TrimSpace(parsed.BuildUnderTest)
			}
			env := strings.TrimSpace(safeIdx(row, 4))
			if env == "" {
				env = "Staging"
			}
			execAt := parseExcelDateTime(safeIdx(row, 5))
			status := MapExcelExecStatusToDB(safeIdx(row, 10))
			if status == "" {
				errs = append(errs, ValidationError{Sheet: "06 Test Execution History", Row: rowNum, Column: "K", Message: fmt.Sprintf("Invalid Execution Status %q", safeIdx(row, 10))})
			}

			parsed.Executions = append(parsed.Executions, ParsedExecution{
				ExecCode:     execCode,
				TestCaseCode: tcCode,
				BuildVersion: buildVer,
				Environment:  env,
				ExecutedAt:   execAt,
				ExecutedBy:   strings.TrimSpace(safeIdx(row, 6)),
				ActualResult: strings.TrimSpace(safeIdx(row, 9)),
				Status:       status,
				Notes:        strings.TrimSpace(safeIdx(row, 12)),
			})
		}
	}

	// Parse Sheet 07 Evidence & Log Register.
	if evRows, err := f.GetRows("07 Evidence & Log Register"); err == nil {
		for i := 5; i < len(evRows); i++ {
			row := evRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 16) {
				parsed.SampleRowsFound++
				continue
			}
			code := strings.TrimSpace(safeIdx(row, 0))
			tcCode := strings.TrimSpace(safeIdx(row, 2))
			execCode := strings.TrimSpace(safeIdx(row, 3))
			fileName := strings.TrimSpace(safeIdx(row, 5))
			if code == "" || fileName == "" {
				continue
			}
			parsed.Evidence = append(parsed.Evidence, ParsedEvidence{
				Code:         code,
				TestCaseCode: tcCode,
				ExecCode:     execCode,
				FileName:     fileName,
				FileFormat:   strings.TrimSpace(safeIdx(row, 6)),
				StorageKey:   strings.TrimSpace(safeIdx(row, 8)),
			})
		}
	}

	// Parse Sheet 09 Defect Register.
	if defRows, err := f.GetRows("09 Defect Register"); err == nil {
		for i := 5; i < len(defRows); i++ {
			row := defRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 24) {
				parsed.SampleRowsFound++
				continue
			}
			rowNum := i + 1
			code := strings.TrimSpace(safeIdx(row, 0))
			title := strings.TrimSpace(safeIdx(row, 5))
			sev := strings.TrimSpace(safeIdx(row, 10))
			if code == "" {
				errs = append(errs, ValidationError{Sheet: "09 Defect Register", Row: rowNum, Column: "A", Message: "Defect ID is required"})
			}
			if title == "" {
				errs = append(errs, ValidationError{Sheet: "09 Defect Register", Row: rowNum, Column: "F", Message: "Title is required"})
			}
			if sev != "Critical" && sev != "High" && sev != "Medium" && sev != "Low" {
				errs = append(errs, ValidationError{Sheet: "09 Defect Register", Row: rowNum, Column: "K", Message: fmt.Sprintf("Invalid Severity %q (must be Critical, High, Medium, or Low)", sev)})
			}

			parsed.Defects = append(parsed.Defects, ExportDefect{
				Code:         code,
				TestCaseCode: strings.TrimSpace(safeIdx(row, 2)),
				ExecCode:     strings.TrimSpace(safeIdx(row, 4)),
				Title:        title,
				Description:  strings.TrimSpace(safeIdx(row, 6)),
				Steps:        strings.TrimSpace(safeIdx(row, 7)),
				Expected:     strings.TrimSpace(safeIdx(row, 8)),
				Actual:       strings.TrimSpace(safeIdx(row, 9)),
				Severity:     sev,
				Priority:     MapExcelDefectPriorityToDB(safeIdx(row, 11)),
				Status:       MapExcelDefectStatusToDB(safeIdx(row, 15)),
			})
		}
	}

	// Parse Sheet 10 Traceability Matrix.
	if rtmRows, err := f.GetRows("10 Traceability Matrix"); err == nil {
		for i := 5; i < len(rtmRows); i++ {
			row := rtmRows[i]
			if isRowEmpty(row) {
				continue
			}
			if isSampleRow(row, 12) {
				parsed.SampleRowsFound++
				continue
			}
			rowNum := i + 1
			reqID := strings.TrimSpace(safeIdx(row, 0))
			desc := strings.TrimSpace(safeIdx(row, 1))
			if reqID == "" {
				errs = append(errs, ValidationError{Sheet: "10 Traceability Matrix", Row: rowNum, Column: "A", Message: "Requirement ID is required"})
			}
			if desc == "" {
				errs = append(errs, ValidationError{Sheet: "10 Traceability Matrix", Row: rowNum, Column: "B", Message: "Requirement Description is required"})
			}

			parsed.Requirements = append(parsed.Requirements, ExportRequirement{
				Code:         reqID,
				Description:  desc,
				Module:       strings.TrimSpace(safeIdx(row, 2)),
				TestCaseCode: strings.TrimSpace(safeIdx(row, 5)),
			})
		}
	}

	return parsed, errs
}

// ImportWorkbook validates and imports test cases, testing instances, executions,
// evidence metadata, requirements, and defects into PostgreSQL inside a single transaction.
func ImportWorkbook(ctx context.Context, pool *pgxpool.Pool, f *excelize.File, projectID int64, actor *auth.SessionUser) (ImportSummary, []ValidationError, error) {
	return ImportWorkbookWithOptions(ctx, pool, f, projectID, actor, false)
}

// ImportWorkbookWithOptions behaves like ImportWorkbook, optionally creating new immutable
// test case versions when existing test case rows differ from the stored library version.
func ImportWorkbookWithOptions(ctx context.Context, pool *pgxpool.Pool, f *excelize.File, projectID int64, actor *auth.SessionUser, updateExisting bool) (ImportSummary, []ValidationError, error) {
	parsed, errs := ValidateWorkbook(f)
	if len(errs) > 0 {
		return ImportSummary{}, errs, ErrValidationFailed
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return ImportSummary{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	summary := ImportSummary{SampleRowsIgnored: parsed.SampleRowsFound}
	tcIDByCode := make(map[string]int64)
	tcVerByCode := make(map[string]int64)
	var modifiedCases []ModifiedTestCase

	var projVisibility string
	_ = tx.QueryRow(ctx, `SELECT test_cases_visibility FROM projects WHERE id = $1`, projectID).Scan(&projVisibility)
	var importProjID *int64
	if projVisibility == "private" {
		importProjID = &projectID
	}

	// 1. Import Test Cases (detect changes on existing codes and version if confirmed).
	for _, tc := range parsed.TestCases {
		var existingID, existingVerID int64
		var curVerNum int
		var exCat, exMod, exPri, exScen, exTitle, exDesc, exPre, exIn, exExp string
		var exStepsRaw []byte
		err := tx.QueryRow(ctx, `
			SELECT tc.id, v.id, tc.current_version_number,
			       cat.name, tc.module, tc.priority, COALESCE(NULLIF(v.scenario_type, ''), tc.scenario_type, 'Positive'),
			       v.title, v.description, v.preconditions, v.test_inputs, v.steps, v.expected_result
			FROM test_cases tc
			JOIN test_categories cat ON cat.id = tc.category_id
			JOIN test_case_versions v ON v.test_case_id = tc.id AND v.version_number = tc.current_version_number
			WHERE tc.code = $1
			  AND (($2::bigint IS NULL AND tc.project_id IS NULL) OR tc.project_id = $2::bigint)
		`, tc.Code, importProjID).Scan(&existingID, &existingVerID, &curVerNum,
			&exCat, &exMod, &exPri, &exScen, &exTitle, &exDesc, &exPre, &exIn, &exStepsRaw, &exExp)
		if err == nil {
			var exStepsSlice []string
			_ = json.Unmarshal(exStepsRaw, &exStepsSlice)
			changed := diffTestCaseFields(tc, exCat, exMod, exPri, exScen, exTitle, exDesc, exPre, exIn, strings.Join(exStepsSlice, "\n"), exExp)
			if len(changed) == 0 {
				tcIDByCode[tc.Code] = existingID
				tcVerByCode[tc.Code] = existingVerID
				_, _ = tx.Exec(ctx,
					`INSERT INTO project_test_cases (project_id, test_case_id, added_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
					projectID, existingID, actor.ID,
				)
				summary.TestCasesSkipped++
				continue
			}
			if !updateExisting {
				modifiedCases = append(modifiedCases, ModifiedTestCase{
					Code:           tc.Code,
					Title:          tc.Title,
					CurrentVersion: curVerNum,
					ChangedFields:  changed,
				})
				continue
			}

			var catID int64
			if err := tx.QueryRow(ctx,
				`INSERT INTO test_categories (name, description) VALUES ($1, '')
				 ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
				 RETURNING id`,
				tc.Category,
			).Scan(&catID); err != nil {
				return ImportSummary{}, nil, err
			}

			nextVer := curVerNum + 1
			stepsSlice := splitLines(tc.Steps)
			stepsJSON, _ := json.Marshal(stepsSlice)
			scen := normalizeScenarioType(tc.ScenarioType)

			var newVerID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO test_case_versions (test_case_id, version_number, scenario_type, title, description, preconditions, test_inputs, steps, expected_result, created_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				RETURNING id
			`, existingID, nextVer, scen, tc.Title, tc.Description, tc.Preconditions, tc.Inputs, stepsJSON, tc.ExpectedResult, actor.ID).Scan(&newVerID); err != nil {
				return ImportSummary{}, nil, err
			}

			if _, err := tx.Exec(ctx, `
				UPDATE test_cases
				SET category_id = $1, module = $2, scenario_type = $3, priority = $4,
				    current_version_number = $5, updated_by = $6, updated_at = NOW()
				WHERE id = $7
			`, catID, tc.Module, scen, tc.Priority, nextVer, actor.ID, existingID); err != nil {
				return ImportSummary{}, nil, err
			}

			// Sync active Not-run instance assignments to the new version.
			if _, err := tx.Exec(ctx, `
				UPDATE test_instance_cases tic
				SET test_case_version_id = $1
				FROM testing_instances ti
				WHERE tic.testing_instance_id = ti.id
				  AND tic.test_case_id = $2
				  AND ti.status <> 'Completed'
				  AND NOT EXISTS (SELECT 1 FROM test_executions te WHERE te.test_instance_case_id = tic.id)
			`, newVerID, existingID); err != nil {
				return ImportSummary{}, nil, err
			}

			_, _ = tx.Exec(ctx,
				`INSERT INTO audit_logs (actor_id, entity_type, entity_id, action, summary)
				 VALUES ($1, 'test_case', $2, 'revised', $3)`,
				actor.ID, existingID, fmt.Sprintf("Re-imported %s as v%d (%s)", tc.Code, nextVer, strings.Join(changed, ", ")),
			)

			tcIDByCode[tc.Code] = existingID
			tcVerByCode[tc.Code] = newVerID
			summary.TestCasesUpdated++
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return ImportSummary{}, nil, err
		}

		var catID int64
		if err := tx.QueryRow(ctx,
			`INSERT INTO test_categories (name, description) VALUES ($1, '')
			 ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			 RETURNING id`,
			tc.Category,
		).Scan(&catID); err != nil {
			return ImportSummary{}, nil, err
		}

		scen := normalizeScenarioType(tc.ScenarioType)
		var tcID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO test_cases (code, project_id, origin_project_id, category_id, module, scenario_type, priority, status, current_version_number, created_by, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'Approved', 1, $8, $8)
			RETURNING id
		`, tc.Code, importProjID, projectID, catID, tc.Module, scen, tc.Priority, actor.ID).Scan(&tcID); err != nil {
			return ImportSummary{}, nil, err
		}
		_, _ = tx.Exec(ctx,
			`INSERT INTO project_test_cases (project_id, test_case_id, added_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			projectID, tcID, actor.ID,
		)

		stepsSlice := splitLines(tc.Steps)
		stepsJSON, _ := json.Marshal(stepsSlice)
		var verID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO test_case_versions (test_case_id, version_number, scenario_type, title, description, preconditions, test_inputs, steps, expected_result, created_by)
			VALUES ($1, 1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING id
		`, tcID, scen, tc.Title, tc.Description, tc.Preconditions, tc.Inputs, stepsJSON, tc.ExpectedResult, actor.ID).Scan(&verID); err != nil {
			return ImportSummary{}, nil, err
		}

		tcIDByCode[tc.Code] = tcID
		tcVerByCode[tc.Code] = verID
		summary.TestCasesCreated++
	}

	if len(modifiedCases) > 0 && !updateExisting {
		summary.ModifiedCases = modifiedCases
		return summary, nil, ErrModifiedTestCasesConfirm
	}

	// 2. Import Testing Instances & Execution History from Sheet 06.
	instByKey := make(map[string]int64)
	execIDByCode := make(map[string]int64)
	for _, ex := range parsed.Executions {
		tcID, okTC := tcIDByCode[ex.TestCaseCode]
		verID := tcVerByCode[ex.TestCaseCode]
		if !okTC {
			if err := tx.QueryRow(ctx, `
				SELECT tc.id, v.id
				FROM test_cases tc
				JOIN test_case_versions v ON v.test_case_id = tc.id AND v.version_number = tc.current_version_number
				WHERE tc.code = $1
			`, ex.TestCaseCode).Scan(&tcID, &verID); err != nil {
				continue
			}
			tcIDByCode[ex.TestCaseCode] = tcID
			tcVerByCode[ex.TestCaseCode] = verID
		}

		build := ex.BuildVersion
		if build == "" {
			build = "1.0.0"
		}
		instName := fmt.Sprintf("Workbook · %s (%s)", build, ex.Environment)
		if parsed.ReleaseVersion != "" {
			instName = fmt.Sprintf("%s · %s (%s)", strings.TrimSpace(parsed.ReleaseVersion), build, ex.Environment)
		}
		instKey := instName
		instID, okInst := instByKey[instKey]
		if !okInst {
			err := tx.QueryRow(ctx, `SELECT id FROM testing_instances WHERE project_id = $1 AND name = $2`, projectID, instName).Scan(&instID)
			if errors.Is(err, pgx.ErrNoRows) {
				if err := tx.QueryRow(ctx, `
					INSERT INTO testing_instances (project_id, name, build_version, environment, cycle_label, owner_id, status, started_at)
					VALUES ($1, $2, $3, $4, 'Imported Cycle', $5, 'In progress', NOW())
					RETURNING id
				`, projectID, instName, build, ex.Environment, actor.ID).Scan(&instID); err != nil {
					return ImportSummary{}, nil, err
				}
				summary.InstancesCreated++
			} else if err != nil {
				return ImportSummary{}, nil, err
			}
			instByKey[instKey] = instID
		}

		var ticID int64
		err := tx.QueryRow(ctx, `SELECT id FROM test_instance_cases WHERE testing_instance_id = $1 AND test_case_id = $2`, instID, tcID).Scan(&ticID)
		if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.QueryRow(ctx, `
				INSERT INTO test_instance_cases (testing_instance_id, test_case_id, test_case_version_id, assignee_id)
				VALUES ($1, $2, $3, $4)
				RETURNING id
			`, instID, tcID, verID, actor.ID).Scan(&ticID); err != nil {
				return ImportSummary{}, nil, err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO project_test_cases (project_id, test_case_id, added_by)
				VALUES ($1, $2, $3) ON CONFLICT DO NOTHING
			`, projectID, tcID, actor.ID); err != nil {
				return ImportSummary{}, nil, err
			}
		} else if err != nil {
			return ImportSummary{}, nil, err
		}

		notes := ex.ExecCode
		if ex.Notes != "" {
			notes = ex.ExecCode + " · " + ex.Notes
		}
		var execID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO test_executions (test_instance_case_id, test_case_version_id, executed_by, status, actual_result, notes, executed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id
		`, ticID, verID, actor.ID, ex.Status, ex.ActualResult, notes, ex.ExecutedAt).Scan(&execID); err != nil {
			return ImportSummary{}, nil, err
		}
		execIDByCode[ex.ExecCode] = execID
		summary.ExecutionsCreated++
	}

	// 3. Import Evidence metadata from Sheet 07 (linked to imported executions).
	for _, ev := range parsed.Evidence {
		execID, ok := execIDByCode[ev.ExecCode]
		if !ok {
			continue
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO evidence_attachments (code, test_execution_id, file_name, content_type, file_size_bytes, storage_key, uploaded_by)
			VALUES ($1, $2, $3, $4, 0, $5, $6)
			ON CONFLICT (code) DO NOTHING
		`, ev.Code, execID, ev.FileName, ev.FileFormat, ev.StorageKey, actor.ID)
		if err != nil {
			return ImportSummary{}, nil, err
		}
		summary.EvidenceCreated += int(tag.RowsAffected())
	}

	// 4. Import Requirements & Traceability links (skip duplicate requirement codes in project).
	for _, req := range parsed.Requirements {
		var reqID int64
		err := tx.QueryRow(ctx, `SELECT id FROM requirements WHERE project_id = $1 AND code = $2`, projectID, req.Code).Scan(&reqID)
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return ImportSummary{}, nil, err
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO requirements (project_id, code, title, description, priority, status, created_by)
				VALUES ($1, $2, $3, $4, 'Medium', 'Active', $5)
				RETURNING id
			`, projectID, req.Code, req.Code, req.Description, actor.ID).Scan(&reqID); err != nil {
				return ImportSummary{}, nil, err
			}
			summary.RequirementsCreated++
		} else {
			summary.RequirementsSkipped++
		}

		if req.TestCaseCode != "" {
			if tcID, ok := tcIDByCode[req.TestCaseCode]; ok {
				_, _ = tx.Exec(ctx,
					`INSERT INTO requirement_test_cases (requirement_id, test_case_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
					reqID, tcID,
				)
			}
		}
	}

	// 5. Import Defects (skip duplicates by code; link to test case & execution if present).
	for _, d := range parsed.Defects {
		var existingID int64
		err := tx.QueryRow(ctx, `SELECT id FROM defects WHERE code = $1`, d.Code).Scan(&existingID)
		if err == nil {
			summary.DefectsSkipped++
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return ImportSummary{}, nil, err
		}

		var tcPtr, execPtr *int64
		if id, ok := tcIDByCode[d.TestCaseCode]; ok {
			tcPtr = &id
		}
		if eid, ok := execIDByCode[d.ExecCode]; ok {
			execPtr = &eid
		}
		stepsJSON, _ := json.Marshal(splitLines(d.Steps))

		if _, err := tx.Exec(ctx, `
			INSERT INTO defects (code, project_id, test_execution_id, test_case_id, title, description, expected_behavior, actual_behavior,
			                     reproduction_steps, severity, priority, status, reported_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		`, d.Code, projectID, execPtr, tcPtr, d.Title, d.Description, d.Expected, d.Actual, stepsJSON, d.Severity, d.Priority, d.Status, actor.ID); err != nil {
			return ImportSummary{}, nil, err
		}
		summary.DefectsCreated++
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'workbook', $2, 'imported', $3)`,
		actor.ID, projectID,
		fmt.Sprintf("Imported workbook: %d test cases, %d instances, %d executions, %d defects, %d requirements",
			summary.TestCasesCreated, summary.InstancesCreated, summary.ExecutionsCreated, summary.DefectsCreated, summary.RequirementsCreated),
	); err != nil {
		return ImportSummary{}, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return ImportSummary{}, nil, err
	}
	return summary, nil, nil
}

func parseExcelDateTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Now().UTC()
}

func safeIdx(row []string, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	return row[idx]
}

func isRowEmpty(row []string) bool {
	for _, cell := range row {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func isSampleRow(row []string, flagCol int) bool {
	return strings.EqualFold(strings.TrimSpace(safeIdx(row, flagCol)), "SAMPLE / ILLUSTRATIVE")
}

func splitLines(raw string) []string {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if s := strings.TrimSpace(l); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeScenarioType(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Positive"
	}
	return s
}

func normVal(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

func diffTestCaseFields(tc ExportTestCase, exCat, exMod, exPri, exScen, exTitle, exDesc, exPre, exIn, exSteps, exExp string) []string {
	var changed []string
	if normVal(tc.Title) != normVal(exTitle) {
		changed = append(changed, "Title")
	}
	if normVal(tc.Description) != normVal(exDesc) {
		changed = append(changed, "Description")
	}
	if normVal(tc.Category) != normVal(exCat) {
		changed = append(changed, "Category")
	}
	if normVal(tc.Module) != normVal(exMod) {
		changed = append(changed, "Module")
	}
	if normVal(normalizeScenarioType(tc.ScenarioType)) != normVal(normalizeScenarioType(exScen)) {
		changed = append(changed, "Scenario Type")
	}
	if normVal(tc.Priority) != normVal(exPri) {
		changed = append(changed, "Priority")
	}
	if normVal(tc.Preconditions) != normVal(exPre) {
		changed = append(changed, "Preconditions")
	}
	if normVal(tc.Inputs) != normVal(exIn) {
		changed = append(changed, "Inputs")
	}
	if strings.Join(splitLines(tc.Steps), "\n") != strings.Join(splitLines(exSteps), "\n") {
		changed = append(changed, "Steps")
	}
	if normVal(tc.ExpectedResult) != normVal(exExp) {
		changed = append(changed, "Expected Result")
	}
	return changed
}
