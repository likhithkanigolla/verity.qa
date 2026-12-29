package excel

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func templatePathForTest(t *testing.T) string {
	t.Helper()
	return filepath.Clean(filepath.Join("..", "..", DefaultTemplatePath))
}

func TestBuildWorkbook_Preserves12SheetsFormulasAndSanitizes(t *testing.T) {
	bundle := ExportBundle{
		ProjectName:    "TaskHub",
		ReleaseVersion: "Sprint 24",
		BuildVersion:   "2.18.0-rc.3",
		OwnerName:      "Maya Chen",
		TestCases: []ExportTestCase{
			{
				Code:           "TC-2048",
				TestID:         "TST-TC-2048",
				Category:       "Core workflows",
				Module:         "Workspaces",
				Title:          "=CMD|'/C calc'!A0", // formula injection attempt
				Description:    "+1+1",
				Preconditions:  "Signed in",
				Environment:    "Staging",
				Inputs:         "Name: QA",
				Steps:          "1. Open menu\n2. Create",
				ExpectedResult: "Workspace created",
				Priority:       "High",
				Assignee:       "Ravi Patel",
			},
		},
		Executions: []ExportExecution{
			{
				ExecutionCode: "EXE-20261221-001",
				TestCaseCode:  "TC-2048",
				BuildVersion:  "2.18.0-rc.3",
				Environment:   "Staging",
				ExecutedAt:    time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC),
				ExecutedBy:    "Ravi Patel",
				ActualResult:  "Created successfully",
				Status:        "Passed",
			},
		},
		Defects: []ExportDefect{
			{
				Code:         "BUG-482",
				TestCaseCode: "TC-2048",
				ExecCode:     "EXE-20261221-001",
				Title:        "Board shift",
				Severity:     "Critical",
				Priority:     "P1",
				ReportedBy:   "Maya Chen",
				ReportedDate: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
				Status:       "Open",
			},
		},
		Requirements: []ExportRequirement{
			{
				Code:         "REQ-101",
				Description:  "Create workspace",
				Module:       "Workspaces",
				Mandatory:    "Yes",
				TestCaseCode: "TC-2048",
			},
		},
	}

	f, err := BuildWorkbook(templatePathForTest(t), bundle)
	if err != nil {
		t.Fatalf("BuildWorkbook failed: %v", err)
	}
	defer func() { _ = f.Close() }()

	// Verify all 12 sheets are preserved in exact order.
	sheets := f.GetSheetList()
	if len(sheets) != 12 {
		t.Fatalf("expected 12 sheets, got %d", len(sheets))
	}
	for i, want := range RequiredSheets {
		if sheets[i] != want {
			t.Errorf("sheet %d: expected %q, got %q", i, want, sheets[i])
		}
	}

	// Verify formula injection is neutralized in Sheet 05 D6.
	val, _ := f.GetCellValue("05 Detailed Test Cases", "D6")
	if val != "'=CMD|'/C calc'!A0" {
		t.Errorf("expected sanitized cell value, got %q", val)
	}

	// Verify formula columns on row 6 are preserved (e.g. Sheet 05 R6).
	formula, _ := f.GetCellFormula("05 Detailed Test Cases", "R6")
	if formula == "" {
		t.Error("expected formula in 05 Detailed Test Cases R6 to be preserved")
	}

	// Verify leftover sample rows (e.g. row 7) were cleared.
	row7, _ := f.GetCellValue("05 Detailed Test Cases", "A7")
	if row7 != "" {
		t.Errorf("expected sample row 7 to be cleared, got %q", row7)
	}

	// Verify ValidateWorkbook accepts the generated workbook cleanly.
	parsed, valErrs := ValidateWorkbook(f)
	if len(valErrs) > 0 {
		t.Fatalf("expected 0 validation errors on exported workbook, got %+v", valErrs)
	}
	if len(parsed.TestCases) != 1 || len(parsed.Defects) != 1 || len(parsed.Requirements) != 1 {
		t.Errorf("unexpected parsed counts: %+v", parsed)
	}
}

func TestBuildWorkbook_InstanceIsolation(t *testing.T) {
	b1 := ExportBundle{
		ProjectName:    "TaskHub",
		ReleaseVersion: "Instance 1",
		TestCases:      []ExportTestCase{{Code: "TC-101", TestID: "TST-101", Category: "Core workflows", Title: "Case One", Steps: "1. Step", ExpectedResult: "OK", Priority: "High"}},
	}
	b2 := ExportBundle{
		ProjectName:    "TaskHub",
		ReleaseVersion: "Instance 2",
		TestCases:      []ExportTestCase{{Code: "TC-202", TestID: "TST-202", Category: "Core workflows", Title: "Case Two", Steps: "1. Step", ExpectedResult: "OK", Priority: "Low"}},
	}

	f1, err := BuildWorkbook(templatePathForTest(t), b1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f1.Close() }()

	f2, err := BuildWorkbook(templatePathForTest(t), b2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f2.Close() }()

	v1, _ := f1.GetCellValue("05 Detailed Test Cases", "A6")
	v2, _ := f2.GetCellValue("05 Detailed Test Cases", "A6")
	if v1 != "TC-101" || v2 != "TC-202" {
		t.Errorf("instance isolation failed: f1=%q f2=%q", v1, v2)
	}
}

func TestValidateWorkbook_InvalidWorkbooks(t *testing.T) {
	// Missing sheets -> validation errors.
	empty := excelize.NewFile()
	defer func() { _ = empty.Close() }()
	_, errs := ValidateWorkbook(empty)
	if len(errs) == 0 {
		t.Fatal("expected validation errors for empty workbook missing 12 sheets")
	}

	// Valid template with a broken row in Sheet 09 (missing Severity).
	f, err := excelize.OpenFile(templatePathForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	_ = f.SetCellValue("09 Defect Register", "A6", "BUG-999")
	_ = f.SetCellValue("09 Defect Register", "F6", "Broken row")
	_ = f.SetCellValue("09 Defect Register", "K6", "InvalidSeverity")
	_ = f.SetCellValue("09 Defect Register", "Y6", "PROJECT RECORD")

	_, errs = ValidateWorkbook(f)
	if len(errs) == 0 {
		t.Fatal("expected validation error for invalid defect severity")
	}
}

func TestReadTabularRows_CSV(t *testing.T) {
	csvData := "code,title,category,module,priority,status,preconditions,inputs,steps,expected_result\nTC-3001,Login,Account security,Auth,Critical,Approved,User exists,valid@test,1. Open;2. Submit,Logged in\n"
	rows, err := ReadTabularRows("test-cases.csv", strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("ReadTabularRows failed: %v", err)
	}
	if len(rows) != 2 || rows[1][0] != "TC-3001" {
		t.Fatalf("unexpected CSV rows: %+v", rows)
	}
}

func TestExecutionStatusMappingSupportsNotApplicable(t *testing.T) {
	if got := MapExecStatusToExcel("Not applicable"); got != "Not Applicable" {
		t.Fatalf("expected Not Applicable workbook status, got %q", got)
	}
	if got := MapExcelExecStatusToDB("Not Applicable"); got != "Not applicable" {
		t.Fatalf("expected Not applicable database status, got %q", got)
	}
}

func TestValidateWorkbook_ctOP(t *testing.T) {
	ctopPath := filepath.Clean(filepath.Join("..", "..", "..", "ctOP_testing_workbook.xlsx"))
	f, err := excelize.OpenFile(ctopPath)
	if err != nil {
		t.Skipf("ctOP_testing_workbook.xlsx not present: %v", err)
		return
	}
	defer func() { _ = f.Close() }()

	parsed, errs := ValidateWorkbook(f)
	if len(errs) > 0 {
		t.Fatalf("unexpected validation errors on ctOP_testing_workbook.xlsx (first 5): %+v", errs[:min(5, len(errs))])
	}
	if len(parsed.TestCases) == 0 || len(parsed.Executions) == 0 || len(parsed.Defects) == 0 {
		t.Fatalf("expected non-empty parsed counts from ctOP, got tc=%d exec=%d def=%d",
			len(parsed.TestCases), len(parsed.Executions), len(parsed.Defects))
	}
	t.Logf("ctOP parsed: test_cases=%d executions=%d evidence=%d defects=%d requirements=%d sample_ignored=%d",
		len(parsed.TestCases), len(parsed.Executions), len(parsed.Evidence), len(parsed.Defects), len(parsed.Requirements), parsed.SampleRowsFound)
}

func TestValidateWorkbook_SmartCity(t *testing.T) {
	scPath := filepath.Clean(filepath.Join("..", "..", "..", "SmartCity_Digital_Twin_QA_Release_Workbook.xlsx"))
	f, err := excelize.OpenFile(scPath)
	if err != nil {
		t.Skipf("SmartCity_Digital_Twin_QA_Release_Workbook.xlsx not present: %v", err)
		return
	}
	defer func() { _ = f.Close() }()

	parsed, errs := ValidateWorkbook(f)
	if len(errs) > 0 {
		t.Fatalf("unexpected validation errors on SmartCity (first 5): %+v", errs[:min(5, len(errs))])
	}
	uniq := make(map[string]int)
	for _, tc := range parsed.TestCases {
		uniq[tc.Code]++
	}
	t.Logf("SmartCity parsed: test_cases=%d unique_codes=%d executions=%d evidence=%d defects=%d requirements=%d sample_ignored=%d",
		len(parsed.TestCases), len(uniq), len(parsed.Executions), len(parsed.Evidence), len(parsed.Defects), len(parsed.Requirements), parsed.SampleRowsFound)
}
