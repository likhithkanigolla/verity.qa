DROP INDEX IF EXISTS uq_test_cases_private_code;
DROP INDEX IF EXISTS uq_test_cases_public_code;

ALTER TABLE test_cases
    ADD CONSTRAINT test_cases_code_key UNIQUE (code);
