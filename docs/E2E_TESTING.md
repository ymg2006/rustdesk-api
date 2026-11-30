# Backend and frontend E2E

Run from the backend repository on Windows with Go, Node 22 or newer, Microsoft Edge (or `CHROME_PATH`), and the sibling `../rustdesk-api-web` checkout with its npm dependencies installed:

```powershell
node scripts/e2e.cjs
```

The runner builds both applications, starts the actual backend on loopback, and opens its production frontend in a fresh headless browser profile. It creates a separate SQLite database, YAML configuration, signing key, file cache and generated administrator inside `.extra/e2e/run-*`. It removes inherited `RUSTDESK_API_*` variables from the backend environment. Deployment configuration, accounts and databases are not used. Only processes started by the runner are stopped.

The browser checks the main menu pages at desktop and mobile widths, actual login/logout and permissions, user creation and promotion, account status, address books, RustDesk HTTP client login/device reporting, release publish/edit/delete and public update caching, retention, scheduling weights, authorized configuration editing, MFA enrollment/login, and persistence across a real backend restart. API responses and browser exceptions are checked without mocking or intercepting application requests.

```powershell
# Also require checked-in resources/admin to match the fresh frontend build exactly.
node scripts/e2e.cjs --packaged-web

# Faster diagnosis of the mutation/login/restart workflows; skips menu-page sweeps.
node scripts/e2e.cjs --workflows-only
```

The process exits nonzero on failure. `.extra/e2e/latest.json` identifies the latest run; each run contains `report.json`, build logs, a redacted backend console log, and screenshots. Test configuration, database and browser profiles contain disposable test credentials; keep this ignored directory local.

These checks use SQLite and the file cache. They do not prove PostgreSQL/Redis behavior, a physical remote-desktop connection, hbbs/hbbr command delivery, or external payment, SMTP and OIDC integrations. The command page is checked for its unavailable state when the isolated command servers are absent.
