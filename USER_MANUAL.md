# Verity QA — User Manual

Welcome to **Verity QA**, an internal Quality Assurance Management System for organizing reusable test cases, running testing cycles, tracking defects, verifying requirements coverage, assessing release readiness, and importing/exporting QA workbooks.

---

## 1. Getting Started & Signing In

1. Open `http://localhost:8080/verity/` in your browser (or your Apache-hosted `/verity` URL).
2. Sign in with your administrator account (or the account created for you by your administrator).
   - On a fresh database with no users, Verity QA automatically creates a default admin account and a starter workspace (`PRJ-001 · Sample Web Application (Tour)`) so you can explore immediately.
3. **Interactive Web Tour:** Click **Start Tour** in the top navigation bar (or **Take a quick tour** on the overview dashboard) for a guided step-by-step walkthrough of every module.

### User Roles & Permissions

| Role | Capabilities |
| :--- | :--- |
| **Admin** | Full access across all projects, users, test case library, imports, and settings. |
| **QA Lead** | Manage assigned projects, project test suites, test case library, testing instances, defects, traceability, releases, and imports. |
| **QA Engineer** | View assigned projects and library test cases; execute assigned tests, upload evidence, and log/update defects. |
| **Developer** | Read-only access to test cases and execution results; view and update defects. |
| **Viewer** | Read-only access to assigned projects, executions, defects, traceability, releases, and reports. |

---

## 2. Workspace Navigation & Overview Dashboard (`/verity/`)

- **Sidebar Project Selector & Collapse:** Use the searchable project dropdown at the top of the sidebar to select a specific project (or **All Projects**). Your selection persists across pages and automatically scopes **Overview**, **Test executions**, **Defects**, **Traceability**, **Release readiness**, and **Reports & exports** to that project. Collapsing the sidebar also persists as you navigate.
- **Top Navigation Bar (Global Tools & Big Search):** Access global workspace sections—**Projects** directory, **Test case library**, **Bulk import**, and **Users & access**—from the topbar, or click the **Search** icon (or press `⌘K` / `Ctrl+K`) to open the global quick-jump search bar.

The Overview page provides a live snapshot of your QA operations (for the selected project, or across all accessible projects when **All Projects** is active):
- **Metrics:** Active projects, total reusable test cases, open defects, and active testing instances.
- **Execution Health:** Pass/fail/blocked/in-progress/not-run/not-applicable breakdown across active testing cycles.
- **Open Defects by Severity:** Distribution across Critical, High, Medium, and Low.
- **Projects Requiring Attention & Upcoming Release Assessments:** Quick links into active work and release readiness pulses.

---

## 3. Projects & Project Test Suites (`/verity/projects`)

1. **Create & Edit a Project:** Click **New project**, provide a project code (e.g., `PRJ-002`), name, description, and owner. New projects default to **Private** test case visibility (which can also be changed anytime in **Edit project**):
   - **Private (Default):** Project-originated and imported test cases remain isolated to this project (allowing independent `TC-XXXX` codes per project) and are hidden from the public Test Case Library. Switching a project from Public to Private automatically moves its project-originated test cases out of the public library.
   - **Public:** Test cases created on or imported into this project are added to the global Test Case Library and linked to the project.
2. **Manage Members:** Open a project (`/verity/projects/{id}`) and click **+ Add / update** under **Project members** to assign project-level roles.
3. **Archive, Restore & Delete:** Click **Archive** to retire a project, **Restore to Active** to reactivate it, or **Delete project** (with confirmation) to remove it.
4. **Select or Create Project Test Cases:**
   - Click **Select from library** to pick reusable test cases from the Test Case Library (with instant search and category filtering), or click **+ New project case** to create a test case directly for the project.
   - Use the **Filter project test cases** bar (search, category, priority) to filter the project's suite with live `filtered / total` counts.
   - **Automatic Plain-State Population:** Every time you create a new **Testing Instance** for this project, all non-archived test cases assigned to the project are automatically added to that instance in the plain **`Not run`** state.
5. **Export Complete Project:** Click **Export project (.xlsx)** on the project detail page to download a 12-sheet Excel workbook containing the project's test suite, all testing instances' execution results, evidence references, defects, and traceability.

---

## 4. Test Case Library (`/verity/library`)

The Test Case Library stores global, reusable, versioned test cases shared across projects (test cases added directly in `/verity/library` are always public):
- **Search & Filter:** Search by test case code (`TC-XXXX`), title, or module; filter by category (Unit, Integration, Functional, Regression, Security, Performance, UI/UX, etc.), priority, or status (`Approved`, `In review`, `Draft`, `Archived`).
- **Manage Categories (Create, Delete & Migrate):** Click **Manage categories** to add new categories, delete unused categories, or migrate existing test cases from one category to another before deletion.
- **Create & Edit:** Define preconditions, test inputs, **Scenario Type** (`Positive`, `Negative`, etc.), ordered test steps, and expected results.
- **Automatic Versioning & Active Sync:** Editing a test case creates a new immutable version (`v2`, `v3`, ...). Previous versions remain preserved for completed instances and already-executed tests, while any **`Not run`** assignments in active (non-completed) testing instances are automatically updated to the new revision.

---

## 5. Testing Instances & Test Execution (`/verity/executions`)

A **Testing Instance** represents a concrete test run for a project (for example, *Sprint 1 · Smoke* or *v1.2.0-rc.1 Regression*):

1. **Create an Instance:** Click **New testing instance**, choose the project, enter the cycle name, build version, environment, owner, optional target date, and optionally select **Categories to test** (leave unchecked to include all project test cases, or pick specific categories).
   - Matching project test cases are automatically populated into the instance in the plain **`Not run`** state.
2. **Filter & Manage Instance Cases:** Inside `/verity/executions/{id}`, filter assigned cases by search text, category, priority, or status; assign cases to QA engineers; add extra library cases; or remove unexecuted cases.
3. **Lifecycle Transitions:** Move an instance through **Start**, **Pause**, **Complete**, or **Reopen**.
4. **Execute a Test Case (`/verity/executions/{id}/cases/{caseItemID}`):**
   - **Keyboard Navigation:** Use **`←` / `→`** (or **`K` / `J`**) or the **Prev / Next** buttons at the top to move through test cases without returning to the instance overview.
   - **Edit `Not run` Specification:** If a test case is still **`Not run`** with zero execution attempts, authorized leads/admins can click **Edit specification** directly on the execution page to update it (creating a new global version and syncing active `Not run` instances).
   - **Mandatory Execution Details:** Select the status (**Not run**, **In progress**, **Passed**, **Failed**, **Blocked**, or **Not applicable**) and enter both **Actual result** and **Execution notes** (required).
   - **Multi-File & Video Evidence with In-Platform Preview:** Attach one or multiple files (images, videos such as MP4/WebM/MOV/OGG up to 50 MB each, PDFs, logs). Click any evidence badge to preview images, play videos, or view PDFs/logs directly inside the platform without downloading first.
5. **Export Instance Workbook:** Click **Export Excel** on the testing instance page to download a populated 12-sheet `.xlsx` QA workbook for that instance.

---

## 6. Defect Management (`/verity/defects`)

- **Log a Defect:** Click **Report defect** on `/verity/defects`. Every defect must be linked to one or more existing test cases (using the live searchable multi-select list) **or** create a new test case in the Test Case Library right from the modal. Verity QA automatically generates a unique `BUG-XXXX` identifier.
- **Track & Update:** Filter by project, severity, status (`Open`, `In progress`, `Resolved`, `Ready to retest`, `Closed`, `Reopened`), or search text.
- **Multi-File & Video Evidence Preview:** Upload one or multiple images, videos, or documents on `/verity/defects/{id}` and click any attachment badge to preview it in-platform.

---

## 7. Traceability Matrix (`/verity/traceability`)

- **Requirements Management:** Create requirements (`REQ-XXX`) per project with title, description, priority, and status.
- **Automatic Traceability Linking:** Verity QA automatically links project test cases to requirements whenever their **Module** or **`REQ-XXX`** code matches on creation, update, or project assignment. You can also click **Auto-link** on `/verity/traceability` at any time.
- **Coverage Tracking:** View coverage percentage, uncovered requirements, and linked test cases' latest execution statuses.

---

## 8. Release Readiness (`/verity/releases`)

- **Create a Release Assessment:** Define a release name/version, project, target date, and description, and associate one or more testing instances.
- **Readiness Rules:** Verity QA computes testing completion (`Passed`, `Failed`, `Blocked`, `Not run`, `Not applicable`) and unresolved defects by severity to classify each release transparently (`Ready`, `At Risk`, or `Blocked`).

---

## 9. Reports (`/verity/reports`)

View live PostgreSQL-backed analytics across project-wise summaries, testing instance execution progress, defect statistics by severity and status, and QA engineer workloads—with instant table search/status filters and direct Excel export shortcuts.

---

## 10. Bulk & Workbook Import (`/verity/import`)

Administrators and QA Leads can onboard existing spreadsheets and teams in bulk at `/verity/import`:
- **12-Sheet QA Workbook (`.xlsx`):** Upload a 12-sheet workbook (preserving `Scenario Type` such as Positive/Negative). If existing test cases were edited in Excel, Verity QA detects the modified fields and asks you to confirm **"Create new versions (v+1) for modified existing test cases"** before committing.
- **Bulk CSV / XLSX Importers:** Upload CSV or Excel files for **Users**, **Projects**, **Members**, **Test Cases**, **Executions**, and **Defects** using downloadable sample templates.

---

## 11. User Management (`/verity/users`)

Administrators can create new users, update roles and display names, reset passwords, and activate/deactivate accounts. Deactivated users are immediately blocked from signing in while preserving their historical audit and execution records.
