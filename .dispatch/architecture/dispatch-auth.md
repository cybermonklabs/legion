---
title: Dispatch identity and GitHub App client
parent: dispatch-server
depends_on: [dispatch-api, dispatch-architecture, dispatch-text]
paths: [packages/envoy/internal/dispatch/auth, packages/envoy/internal/dispatch/githubapp, packages/envoy/internal/dispatch/githubreads, packages/envoy/internal/dispatch/githubapi]
---
Browser session cookies, the sign-in callback's parsing and the people store's interface (`auth`), the GitHub App installation client that posts reviews and comments as Legion's bot identities and mints the installation token the web app's GitHub reads use (`githubapp`), and the read-through GitHub proxy the web app calls, which forwards a pull request, an issue, a commit's check runs or its workflow runs as the App installation and keeps each answer briefly for every reader (`githubapi`).
People sign in with Google through the shared sign-in pool: the authorization code flow is `internal/oidc` (`envoy-listener`) and the membership check that names a person by email is `identity` (`dispatch-model`).
`githubapp` imports `auth` for the App's credentials, and `githubapi` imports `githubapp`, the API's JSON writer (`api`) and the access log (`accesslog`), so the three travel together as one identity concern.
`githubapp` also calls the architecture notes package (`internal/dispatch/architecture/notes`, `dispatch-architecture`): its `Dir` lists only the entries of a notes directory that `notes.IsNote` keeps, and its `DirFiles` holds each note to the 1 MiB bound with `notes.CheckSize`.

Dispatch's ordinary installation token requests only the permissions in `readPermissions` that its installation grants, narrowed to read.
With `DISPATCH_CLOSE_PULL_REQUESTS=on`, only the delivery reconcile's close step mints a separate installation token to comment on and close a stale pull request.
It reads the installation's grant first and verifies that the minted token covers one repository and grants only `pull_requests: write` and GitHub's implicit `metadata: read`.
The close token stays out of the ordinary read-token cache.

`githubreads` records the GitHub reads Dispatch makes under a lease, which `GET /healthz` reports as `github`.
It records the attempt on the pass's context, the failures noted on it, and this process's copy of recorded attempts.
A pass's `githubreads.Begin` names the attempt and tags its requests with the same caller kind (`githubrate.WithCaller`).
`githubreads` uses the standard library, `text` (`dispatch-text`) to make a cause storable, and `githubrate` to tag the caller.

A `githubapp` client built with `WithRateCounter` counts its calls to GitHub on a `githubrate.Counter` (`packages/envoy/githubrate`, outside `internal/` so the daemon reads the same package).
Its requests go through the counter's transport, and each installation token it mints is registered with its installation, so the calls made with that token count under that installation and the caller kind their context carries.
Dispatch's two clients that call with installation tokens count on one Counter, which the rate reading in `cmd/dispatch` reports: the API's, which the architecture importer and the delivery intakes and reconcile share, and the CI reconcile's.
The webhook redelivery sweep's client calls with the App's JWT alone, which GitHub charges to no installation, and counts on none.

`githubapp.Client` sends REST requests through go-github v93.
One go-github client sends both App JWT and installation token requests over the same `*http.Client` (`buildREST`).
Each request carries its current bearer token, and the transport strips `Authorization` from any redirect that leaves the API origin.
`Client.send` sends GraphQL queries only.
`ArtifactZip` uses go-github to build the GitHub request and sends it as one round trip without following redirects.
The separate storage request carries no GitHub token.

From the outside in, the REST transport records the attempt (`githubreads`) and checks the shared hold in `github_rate_limits`.
It then passes the request through the request observer, the rate counter (`githubrate`), the limit classifier, and the response body bound for the endpoint.
On the way back, the bound limits what the classifier reads.
Dispatch disables go-github's local rate check so Postgres supplies the shared hold.
Ordinary REST responses are limited to 1 MiB and blob responses to 2 MiB.
Token mint responses, polled reads and pages of pull request commits have 16 MiB bounds.
`ResponseTooLargeError` carries the bound and the endpoint.

`githubrate.ClassifyLimit` treats a REST `429` as a limit.
It treats a `403` as a limit only with `Retry-After`, an exhausted primary budget, or wording about a rate limit or abuse detection.
GitHub's words name the kind first: a body that names a secondary rate limit or an abuse detection mechanism is a secondary limit, even when `x-ratelimit-remaining` is `0`.
`githubrate.LimitWait` uses `Retry-After` in seconds or until its HTTP date, then `x-ratelimit-reset` when `x-ratelimit-remaining` is `0`, whatever the kind, then one minute.
It does not cap the wait at one hour.
The client and the counter use the same classifier.

`walkPages` (`githubapp/pages.go`) follows the next page or webhook delivery cursor go-github reads from `Link`, even after a short page.
It validates the next target and keeps the original path and filters.
Each installation listing and each installation's repository listing can hold up to 100,000 entries, without extending its shared fetch deadline.
A larger listing returns `ErrInstallationListingTooLarge`.
`Installation.SuspendedAt` records GitHub's suspension timestamp.
`Installation` and `Installed` return `ErrInstallationSuspended` for a suspended installation.
The rate reading, linked pull request search and CI reconcile skip suspended installations.
The rate reading emits an error line with the count on each pass that lists only suspended installations.
CI reconcile warns about project defaults on suspended accounts and notes the suspension as a GitHub health cause.
The check readers decode go-github's `CheckRun`, `CheckSuite` and `RepoStatus` types with `int64` IDs and reject missing required fields.

The proxy checks the repository name with `refs.ParseGitHubRepo` before looking up its token.
A refused name is `404 GITHUB_PATH_REFUSED`.
No installation or a suspended installation is `404 GITHUB_APP_NOT_INSTALLED`.
The error text says when the installation is suspended.
The proxy remembers either result for one minute without another lookup.
No App key is `503 GITHUB_TOKEN_UNAVAILABLE`.
The web app retries neither of these last two answers and stops polling them.
A GitHub `404` for a missing pull request or issue still passes through.

The proxy can serve a cached answer when GitHub returns a `5xx`, the read fails with no answer, or a rate limit holds the read.
The answer must have been validated at most ten minutes ago.
The proxy does not use a workflow-runs entry marked stale by changed check runs as a fallback.
It keeps that entry for conditional validation.
It sends `Age` in whole seconds without renewing the validation time.
Without such an answer, an upstream `5xx` becomes `502 GITHUB_UPSTREAM` with `GitHub answered <status>`, and a rate limit remains `503 GITHUB_RATE_LIMITED` with `Retry-After`.
A read with no answer, such as a timeout or dropped connection, stays `502 GITHUB_UPSTREAM` with `GitHub read failed` when there is no kept answer.
A `5xx`, a read with no answer, or a rate limit leaves the entry in place.
Other non-`200` answers remove the entry, except `304`, which validates it again.
A failed token mint never uses a cached answer.
The proxy logs a warning for a kept answer or a proxy `5xx`, apart from canceled reads or mints classified as client closure.
The kept-answer warning names the GitHub `status`, the `limit` or the read's `error`.

Every `githubapp` client's requests also go through the request observer's transport, outside the counter's.
A context that carries an observer (`WithRequestObserver`) is told of each HTTP attempt sent under it, redirects and retries included, by method, path template, installation and status, `0` for an attempt with no answer.
The merge window's reconcile counts its requests this way (`dispatch-delivery`).
A context with no observer sends as before.
