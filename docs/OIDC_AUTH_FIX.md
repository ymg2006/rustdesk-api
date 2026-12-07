# OIDC authentication fix and integrity review

Validated on 7 December 2026. The live integration test, its example/configuration and populated credential file, and the local Docker recipe/context file have been removed at the user's request. Automated tests use controlled local fixtures and require no real provider credentials.

## Confirmed cause and correction

The web callback previously redirected to `/_admin/#/` before the HttpOnly cookie existed. The router requested `/api/admin/user/current`, received 401, and called `clearLocal()`, which deleted the pending OIDC transaction. Consequently the login component never called auth-query. Separately, the browser transaction expired after 60 seconds while the server allowed an hour.

The corrected sequence is:

```text
login -> per-tab transaction and original destination -> provider authentication
      -> callback validates identity and resolves the local account
      -> public /auth/complete -> admin auth-query -> HttpOnly session cookie
      -> authorized destination; subsequent current-user lookup succeeds
```

The backend callback is in `http/controller/api/ouath.go`; cookie issuance and cancellation are in `http/controller/admin/login.go`. Frontend ordering is enforced by `src/permission.js`, `src/store/user.js`, and `src/views/login/complete.vue` in the sibling web repository.

## Lifecycle and server integrity

- Pending authentication is stored per tab in sessionStorage, independently of established session state. Ordinary session cleanup preserves it; completion, logout and cancellation clear it. A delayed response cannot replace a newer transaction. Shared legacy localStorage transactions are discarded, so attempts already in progress during upgrade must restart.
- Login retains the existing one-hour server deadline. The server supplies expires_in, and the frontend uses a bounded matching lifetime. Cache updates cannot extend or restore expired transactions. Explicit profile binding retains its shorter five-minute window.
- Callback, confirmation, consumption and cancellation are serialized. Callback replay cannot re-exchange a code; a transaction can mint only one session. Cache readers receive independent copies.
- A 60-second recovery receipt stores a session-token hash. A refresh retry can reuse the same session only with the cookie originally issued for that attempt. Missing, unrelated, expired and revoked sessions cannot resume it. An unrelated local login cannot hide a failed OIDC attempt.
- Cancellation abandons the pending transaction and can revoke a cookie issued by that same attempt. Completion errors are visible; returning to login suppresses automatic OIDC restart loops. Unmounted completion components do not redirect the user later.
- OIDC/Google require a validated ID token and a transaction nonce. Signature, issuer, audience, expiration and nonce validation remain enabled. When supplied, the signed at_hash must match the access token. UserInfo must return HTTP 200 and a nonempty subject identical to the validated ID-token subject. GitHub/Linux.do plain OAuth paths do not require ID tokens.
- PKCE S256 remains supported. Unsupported configured methods now fail closed rather than silently omitting the challenge. Empty methods in older records default to S256; the existing explicit plain option remains compatible.
- Provider requests have finite timeouts; TLS verification remains enabled. Cookies remain HttpOnly, SameSite=Lax, host-only, path `/`, and Secure under direct TLS or the existing HTTPS proxy-header path. Tokens are not put in browser storage.
- Diagnostics use hashed correlation identifiers and fixed event names. Request logs omit query strings and parameter values. Provider token/error bodies, nonce values and PKCE verifiers are not exposed by the added diagnostics or binding responses. Existing database logging is parameterized.

The Rust rendezvous server does not implement OIDC: it validates the internal API-issued JWT. Inspection of `rustdesk-server/src/jwt.rs` and `validate_connection_auth` confirms the expected HS256/shared-key, user_id and exp contract and fail-closed mandatory-login behavior. The native OIDC regression validates that exact JWT algorithm/claim format after a real fixture-backed OIDC callback. `RUSTDESK_API_JWT_KEY` on hbbs must match the API's `jwt.key`; it is not the OIDC client secret. With mandatory login enabled, UDP/TCP/WebSocket punch-hole and rendezvous relay requests use that verifier. Web administration cookies are handled by the API, not hbbs. The server validates JWTs statelessly and does not consult the API database for immediate session revocation.

A follow-up server integrity review found that local MFA challenges previously had the same signing key and claims as completed-login tokens. This allowed an unfinished challenge to satisfy the server's JWT policy. MFA challenges now use a purpose-derived HMAC key; completed-login signing and existing sessions are unchanged. MFA parsing requires HS256 and an expiration. Regression tests enforce both token domains and the existing server access-token contract. Pending MFA challenges must restart after upgrading the API; already-issued challenges remain cryptographically usable by hbbs until their existing five-minute expiration.

Official server upstream commit `691a45e` was merged separately in `99f7744`. The merge keeps the fork's vendored OpenSSL features and uses the updated reqwest/TLS dependencies. Cargo.lock was removed from tracking at the user's request; CI/test commands and source snapshots were adapted to an absent committed lockfile. A generated resolution selected reqwest 0.12.28 and rustls 0.23.48; it was validated and then removed. Rust 1.99.1 was installed temporarily to match Windows CI, and the pinned hbb_common submodule was initialized. Actual executable Rust tests remain blocked by the incomplete Windows linker/SDK setup. Cargo metadata, source snapshot and shell syntax checks passed; this is not a claim of full Rust runtime verification.

Existing CORS, role checks, group memberships, token expiry, password/MFA login, and proxy configuration remain in place. This work is focused on the OIDC lifecycle, not a general application security audit.

## Account ownership

Existing bindings resolve by provider plus subject and preserve local roles and groups. A matching external username does not establish account ownership or grant administrator permissions.

With Auto Register disabled, an unbound identity reaches the existing binding page. The user must authenticate locally and explicitly confirm binding. Replays, an identity bound elsewhere, and duplicate bindings for one provider are rejected. Unbinding remains scoped to the current account and provider.

With Auto Register enabled, a new identity creates an ordinary account in the existing default group. Duplicate usernames get distinct generated names. Account/binding creation rolls back on database errors.

Intentional security correction: matching email addresses no longer silently link local or LDAP accounts, including when a provider marks its email verified. Local records contain no ownership-verification evidence. The user is instructed to log in and explicitly bind instead. Existing bindings remain intact; no accounts are merged, overwritten or deleted. LDAP/password authentication retains its existing authenticated login path. Disabled and expired users cannot complete OIDC login.

## Verification

Local toolchain: Go 1.23.10 (existing pin), Node 26.13.1, npm 11.21.2. No application dependencies or database migrations were introduced.

| Check | Result before origin integration |
| --- | --- |
| go test ./... -count=1 -timeout=120s | 195 passing test cases/subtests, 0 skipped, 14 tested packages |
| go vet ./... and formatting of modified Go files | Passed |
| Windows amd64 Go build | Passed; release/apimain.exe |
| CGO_ENABLED=0 Linux amd64 Go build | Passed; release/apimain-linux-amd64 |
| npm test | 18 passed, including 7 added OIDC tests |
| npm run type-check | Passed |
| npm run build | Passed; existing bundle-size/mixed-import advisories remain |
| npm run test:browser | 28 page/viewport checks plus OIDC completion/cookie/current-user/protected-navigation/refresh; no browser exceptions |
| git diff --check | Passed in both modified repositories |

No frontend lint script is defined; the configured tests, type check and build were run.

After the follow-up MFA isolation fix, all 198 Go test cases/subtests passed with no skips; go vet and Windows/Linux amd64 builds also passed. A temporary Go test overlay restored the old shared signing-key behavior and reproduced acceptance of an incomplete MFA challenge under the hbbs JWT policy. The same regression passes with the corrected signing separation. The overlay was removed; repository source was not reverted during this check.

The backend fixtures use isolated SQLite databases and a loopback provider with real discovery, RS256/JWKS, PKCE, token exchange and UserInfo. They cover bound administrators and ordinary users, both registration policies, explicit binding/unbinding, provider isolation, duplicate usernames/emails, Google adapter behavior, password recovery, waiting/expired/cancelled/consumed transactions, invalid state and provider responses, nonce/issuer/audience/signature/subject/access-token-hash rejection, failed exchange/UserInfo, disabled/expired accounts, refresh receipts, concurrent consumption, cookie attributes, authorization boundaries, logout and native JWT compatibility. Frontend fixtures cover delayed MFA/consent timing beyond 60 seconds, refresh, tab isolation, superseded attempts, completion errors and router ordering.

Remaining manual checks: interactive provider login and actual client-secret/code exchange, real MFA/consent UI flows, full desktop/mobile/web remote control, actual IIS ARR/direct TLS staging, container execution and other CPU architectures. The Go race detector was not run because no C compiler is available. The existing single-process memory transaction store still loses pending attempts on restart and needs request affinity/shared infrastructure for multi-instance deployments. Cookies are shared across browser tabs, while pending attempts are per tab.

## Existing packaging and manual staging

The existing Dockerfile and Dockerfile_full_s6 consume an architecture release directory; they do not compile source. Dockerfile.dev clones the frontend from its configured upstream source. CI similarly checks out a configurable frontend repository/ref. Build/stage the patched frontend and backend together so stale assets are not substituted. No extra local Docker recipe is retained.

Using the existing release packaging layout on a Linux build host, from the parent rustdesk directory (amd64 example):

```sh
(cd rustdesk-api-web && npm install && npm run build)
cd rustdesk-api
mkdir -p amd64/release/resources/admin amd64/release/data amd64/release/runtime
cp -a resources/. amd64/release/resources/
# Replace the staged admin directory with the matching web build; retain other resources.
rm -rf amd64/release/resources/admin
mkdir -p amd64/release/resources/admin
cp -a ../rustdesk-api-web/dist/. amd64/release/resources/admin/
cp -a conf docs amd64/release/
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o amd64/release/apimain ./cmd/apimain.go
docker build --build-arg BUILDARCH=amd64 -t rustdesk-api:oidc-fixed .
```

The deletion above is only the generated staging directory, not source resources or persistent data. For an s6 all-in-one image, use the matching existing packaging workflow and its required relay/rendezvous artifacts. Existing API Docker recipes do not install CA certificates themselves; use a trusted CA bundle in your established image/runtime configuration for HTTPS providers. Do not disable TLS validation.

Docker is unavailable here, so no image was built or run. Image creation, publishing and deployment remain the operator's work. Publishing commands after staging validation:

```sh
docker tag rustdesk-api:oidc-fixed YOUR_REGISTRY/rustdesk-api:oidc-fixed
docker push YOUR_REGISTRY/rustdesk-api:oidc-fixed
```

For manual OIDC verification, start a dedicated local/staging instance with isolated data and the matching web build. Keep password recovery enabled. Configure a dedicated provider application and its exact callback without changing production. Bind an existing local administrator through its profile, log out, and authenticate through OIDC. Verify callback -> /auth/complete -> auth-query, an HttpOnly cookie, and code 0 from /api/admin/user/current on refresh. Repeat with an ordinary user, registration enabled/disabled, delayed MFA/consent, cancellation, logout and independent tabs. Check Secure cookies behind the existing HTTPS proxy and administrator-only API rejection for ordinary users. No live-test credential file or external-test runner is retained.

## Upgrade and rollback

Upgrade the matching backend/frontend together and preserve existing configuration/data mounts. Back up the current image, configuration and database using the established procedure. This patch changes no schema or persistent data format. Restarting abandons pending attempts; established session format remains compatible. Rollback uses the previous matched image with the same configuration/data and requires no migration reversal for this patch. Keep the local administrator recovery path available. Accounts intentionally created later through Auto Register remain ordinary database records after rollback.

## Source changes

API: http/controller/admin/login.go; http/controller/admin/oauth.go; http/controller/api/login.go; http/controller/api/ouath.go; http/middleware/admin.go; http/middleware/logger.go; http/router/admin.go; http/router/oidc_test.go; lib/jwt/jwt.go; lib/jwt/mfa_isolation_test.go; model/oauth.go; model/oauth_test.go; resources/i18n/en.toml; service/oauth.go; service/oauth_test.go; service/user.go; docs/OIDC_AUTH_FIX.md.

Web: scripts/browser-smoke.cjs; src/api/login.js; src/permission.js; src/router/index.js; src/store/user.js; src/utils/auth.js; src/utils/request.js; src/views/login/login.vue; src/views/login/complete.vue; tests/oidc.test.cjs.
