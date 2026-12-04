---
title: Dispatch identity and GitHub App client
parent: dispatch-server
depends_on: [dispatch-api, dispatch-architecture, dispatch-text]
paths: [packages/envoy/internal/dispatch/auth, packages/envoy/internal/dispatch/githubapp, packages/envoy/internal/dispatch/githubreads, packages/envoy/internal/dispatch/githubapi]
---
Browser session cookies, the sign-in callback's parsing and the people store's interface (`auth`), the GitHub App installation client that posts reviews and comments as Legion's bot identities and mints the installation token the web app's GitHub reads use (`githubapp`), and the read-through GitHub proxy the web app calls, which forwards a pull request, an issue, a commit's check runs or its workflow runs as the App installation and keeps each answer briefly for every reader (`githubapi`).
The proxy reads a repository only for a person who sees it: its gate (the router's `repositoryGate`) asks `dispatch_repo_visible` under the person's viewer, and the proxy answers any other repository as one the App is not installed on, asking GitHub nothing; while a project is private, or for a limited member, a read is held to its repository (`githubapp.HoldToRepository`), follows no redirect off it, and shares kept answers only with other held reads.
People sign in with Google through the shared sign-in pool: the authorization code flow is `internal/oidc` (`envoy-listener`) and the membership check that names a person by email is `identity` (`dispatch-model`).
`githubapp` imports `auth` for the App's credentials, and `githubapi` imports `githubapp`, the API's JSON writer and code list (`api`, `api/apicode`) and the access log (`accesslog`), so the three travel together as one identity concern.
`githubapp` also calls the architecture notes package (`internal/dispatch/architecture/notes`, `dispatch-architecture`): its `Dir` lists only the entries of a notes directory that `notes.IsNote` keeps, and its `DirFiles` holds each note to the 1 MiB bound with `notes.CheckSize`.

Dispatch's ordinary installation token requests only the permissions in `readPermissions` that its installation grants, narrowed to read.
With `DISPATCH_CLOSE_PULL_REQUESTS=on`, only the delivery reconcile's close step mints a separate installation token to comment on and close a stale pull request.
It reads the installation's grant first and verifies that the minted token covers one repository and grants only `pull_requests: write` and GitHub's implicit `metadata: read`.
The close token stays out of the ordinary read-token cache.

The member API checks both OAuth scopes (`person` and `approve`) and the acting person's presence in `DISPATCH_ADMINS` (`api/members.go`).
An unset admin list admits nobody to those routes and does not affect the `member-kind` database command.
`GET /api/v1/whoami` reports admin status and member kind in the browser response only.

The broker-facing project and person access answers accept only verified service-account bearers whose subject appears in `DISPATCH_ACCESS_ACCOUNTS` (`api/access_answer.go`).
A broker-issued token naming that account is not the account's own bearer and does not qualify.
The setting grants access only to the two answers.
With no subjects configured, neither route serves any caller.

`githubreads` is the record of each GitHub read Dispatch makes under a lease, which `GET /healthz` names as `github`: the attempt one leased pass carries on its context, the failures noted on it, and each process's copy of the recorded attempts.
`githubapp` imports it, because its `send`, the one function that sends anything to GitHub, marks each request on the attempt the request's context carries and notes the answers no caller takes as data.
A pass's one `githubreads.Begin` names its read, which is both the read its attempt is recorded under and the caller kind its calls to GitHub are counted under (`githubrate.WithCaller`).
`githubreads` imports only the standard library, `text` (`dispatch-text`), which makes a cause storable, and `githubrate`, which holds the standard library only, so that `githubapp` can import it.

A `githubapp` client built with `WithRateCounter` counts its calls to GitHub on a `githubrate.Counter` (`packages/envoy/githubrate`, outside `internal/` so the daemon reads the same package): its requests go through the counter's transport, and each installation token it mints is registered with its installation, so the calls made with that token count under that installation and the caller kind their context carries.
Dispatch's two clients that call with installation tokens count on one Counter, which the rate reading in `cmd/dispatch` reports: the API's, which the architecture importer and the delivery intakes and reconcile share, and the CI reconcile's.
The webhook redelivery sweep's client calls with the App's JWT alone, which GitHub charges to no installation, and counts on none.

Every `githubapp` client's requests also go through the request observer's transport, outside the counter's.
A context that carries an observer (`WithRequestObserver`) is told of each HTTP attempt sent under it, redirects and retries included, by method, path template, installation and status, `0` for an attempt with no answer.
The merge window's reconcile counts its requests this way (`dispatch-delivery`).
A context with no observer sends as before.

A personal token's list of projects applies to what the token reads and writes.
`personalTokenActor` (`api/agent_tokens.go`) reads `agent_tokens.projects` with the token's row into `Credential.Projects`, and a read-only token's row reads as an empty list.
So the token's viewer (`access.Resolve`) holds its list as it holds a broker token's: a list names which private projects the token reaches, a limited member's token as a full member's, and the token reaches no project its person does not see.
`personalTokenActor`'s lookup of the token and its record of the token's use run on the system store, before the request's viewer is resolved.
A personal token can edit a token, including itself, only if it sees every project in the current list and every supplied project.
Before the edit, `updateAgentTokenScopesFrom` locks the row and refuses `400 TOKEN_PROJECTS_INPUT` if the current list includes an unseen project.
That refusal names no project from the current list.
The request check gives an unseen supplied key the same refusal as a nonexistent key and can name only a key from the request.
A browser skips the current-list check but can supply only keys its person sees.
