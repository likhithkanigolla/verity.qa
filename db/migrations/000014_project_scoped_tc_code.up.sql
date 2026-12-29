ALTER TABLE test_cases
    DROP CONSTRAINT IF EXISTS test_cases_code_key;

CREATE UNIQUE INDEX IF NOT EXISTS uq_test_cases_public_code
    ON test_cases (code)
    WHERE project_id IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_test_cases_private_code
    ON test_cases (project_id, code)
    WHERE project_id IS NOT NULL;
