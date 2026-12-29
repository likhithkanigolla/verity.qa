# Verity QA — Production Application

Verity QA is a modular monolith QA Management System built with **Go**, **Chi**, **Go `html/template`**, **HTMX**, **Bootstrap 5**, and **PostgreSQL**. It replaces spreadsheet-based QA workflows with centralized project management, reusable versioned test cases, project-level test suite selection (public or private), execution tracking with multi-file & video evidence previews, defect management, automatic traceability, release readiness assessments, and 12-sheet Excel workbook import/export.

## Tech Stack

- **Backend:** Go (`verity-qa`), [Chi](https://github.com/go-chi/chi) v5 router
- **Frontend:** Go `html/template`, HTMX 2.0.4 (local), Bootstrap 5.3.3 (local), `verity.css`, inline SVG icons (zero CDN dependencies)
- **Database:** PostgreSQL via `github.com/jackc/pgx/v5/pgxpool`
- **Migrations:** `github.com/golang-migrate/v4` (`db/migrations/`, versions `000001`–`000017`)
- **Spreadsheets:** `github.com/xuri/excelize/v2` (12-sheet QA workbook import/export with Scenario Type & re-import version confirmation + bulk CSV/XLSX import)
- **Security:** Argon2id password hashing, HTTP-only server-side session cookies, CSRF tokens on state-changing requests, server-side RBAC, formula-injection sanitization on spreadsheet exports, and path-traversal-safe local evidence storage (up to 50 MB per file, supporting images, videos, PDFs, and logs).

## Directory Structure

```text
application/
├── assets/templates/          # Clean 12-sheet QA Excel workbook template
├── cmd/
│   ├── create-admin/          # CLI utility to create an administrator account
│   ├── migrate/               # Database migration CLI (up / down / version)
│   └── server/                # HTTP server entry point, /verity base-path middleware & tests
├── db/migrations/             # Versioned SQL migrations (000001–000013)
├── internal/
│   ├── auth/                  # Sessions, Argon2id hashing, CSRF, auth middleware
│   ├── db/                    # PostgreSQL pool configuration & .env loader
│   ├── defects/               # Defect tracking (BUG-XXXX), multi-case links, evidence & audit logs
│   ├── excel/                 # 12-sheet QA workbook export/import, project export & bulk CSV/XLSX
│   ├── executions/            # Testing instances, execution history, multi-file & video evidence
│   ├── library/               # Reusable test cases, categories (create/delete/migrate) & versions
│   ├── overview/              # Live dashboard aggregations
│   ├── projects/              # Projects, public/private visibility, members & project test suites
│   ├── releases/              # Release readiness assessments
│   ├── reports/               # Project/instance/defect/workload reporting
│   ├── seed/                  # Default admin, starter workspace & sample test cases
│   ├── traceability/          # Requirements & automatic module/code coverage matrix
│   ├── users/                 # Admin user management
│   └── web/                   # Template renderer, shell helpers & formatting funcs
└── web/
    ├── static/                # Local Bootstrap, HTMX, verity.css, table-filter.js & tour.js
    └── templates/             # Layouts (with evidence preview modal), partials & page templates
```

## Prerequisites

- **Go** 1.25+
- **PostgreSQL** (local installation; create the `qa_management` database before migrating)

## Setup & Running Locally

1. **Create the PostgreSQL database:**

   ```bash
   createdb qa_management
   ```

2. **Configure environment variables:**

   Copy `.env.example` to `.env` inside `application/` and adjust values as needed:

   ```env
   PORT=8080
   BASE_PATH=/verity
   DB_HOST=localhost
   DB_PORT=5432
   DB_NAME=qa_management
   DB_USER=postgres
   DB_PASSWORD=postgres
   DB_SSLMODE=disable
   EVIDENCE_DIR=data/evidence
   ```

   - `BASE_PATH` defaults to `/verity` for Apache reverse-proxy deployments (`ProxyPass /verity http://localhost:8080/verity`). Set `BASE_PATH=` (empty) to serve at root `/`.

3. **Apply database migrations:**

   ```bash
   cd application
   go run ./cmd/migrate up
   ```

   Other migration commands:

   ```bash
   go run ./cmd/migrate version
   go run ./cmd/migrate down
   ```

4. **Create an administrator account (optional):**

   On startup, if the `users` table is empty, the server automatically seeds a default admin (`admin@verity.qa` / `DEFAULT_ADMIN_EMAIL`) and a starter tour workspace (`PRJ-001 · Sample Web Application (Tour)`).

   To create an admin user interactively from the CLI:

   ```bash
   cd application
   go run ./cmd/create-admin
   ```

5. **Start the server:**

   ```bash
   cd application
   go run ./cmd/server
   ```

   Open `http://localhost:8080/verity/` in your browser (visiting `http://localhost:8080/` redirects to `/verity/`).

## Operational Endpoints

- `GET /health` (and `/verity/health`) — Application liveness check (`200 OK`)
- `GET /ready` (and `/verity/ready`) — PostgreSQL readiness check (`200 OK` when reachable, `503 Service Unavailable` otherwise)

## Key Workflows

- **Project-First Sidebar & Global Topbar:** The sidebar includes a searchable project selector (`verity_active_project` cookie via `POST /context/project`) that scopes **Overview**, **Test executions**, **Defects**, **Traceability**, **Release readiness**, and **Reports & exports** to the selected project (or **All Projects**). Global tools (**Projects**, **Test case library**, **Bulk import**, **Users & access**) live in the top navigation bar.
- **Project Status Dashboard (`/projects/{id}`):** Displays live project KPIs (testing instances, pass rate, open defects, requirements coverage) and tabbed views for **Status & instances**, **Project test cases**, and **Team members**.
- **Public Library vs. Private Project Test Cases:** New projects default to **Private** test case visibility (`test_cases_visibility = 'private'`), keeping their imported/project-created test cases and codes isolated per project. Test cases added in `/library` are always public, and a project can be switched between `Private` and `Public` in **Edit project**.
- **Testing Instances & Version Sync:** Creating a testing instance auto-populates non-archived project test cases in the plain `Not run` state (optionally filtered by selected categories). Updating a test case globally (or from a `Not run` case inside an instance) creates a new version and automatically syncs active `Not run` instance assignments.
- **Complete Project & Instance Excel Exports:** Export an entire project (all instances, results, evidence, defects, and traceability) via `GET /projects/{id}/export`, or a single testing instance via `GET /executions/{id}/export`.

## Testing & Verification

Run the test suite, static analysis, and build checks from `application/` (unit and HTTP integration tests use in-memory repositories and do not require a live PostgreSQL instance):

```bash
cd application
go vet ./...
go test ./...
go build ./...
```

For end-to-end user instructions, see [USER_MANUAL.md](USER_MANUAL.md).
