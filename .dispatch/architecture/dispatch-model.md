---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib]
paths: [packages/envoy/internal/dispatch/model]
---
`model.MemberKind` is the kind stored in `people`, `full` or `restricted`, whether or not the person has signed in.
The admin member API and the browser's `whoami` spell `restricted` as `limited`.
The service-account access answers use the stored spelling and report `none` when a login has no member row.
The admin `Member` also carries `signed_in`, so a pre-registered row does not read as a sign-in.
`model.AccessAnswer.ClosedToDeveloperBoxes` (`closed_to_developer_boxes`) is true while the project is in its closing state or private, and from at most the broker's `projectaccess.CacheTTL` (30 seconds) after the closing state is visible, the secrets broker mints and renews no developer-box token that lists it.
`model.ProjectAccess.ClosingSince` (`closing_since`) is when that closing state began, and is absent while the project is in none.

`model.Credential.Projects` carries the project keys a personal or broker token lists.
`model.AgentToken` and `model.ProjectAgentToken` report the visible part of a personal token's list, including for read-only tokens.
The token owner's browser receives `projects_hidden` in the personal token read when a key was omitted.

`model.Viewer` is what a caller sees, as `access.Resolve` answers it: the projects it sees, its person and session, whether it is open (no limited member's), and whether any project is private.
The API puts it on each request's context with `store.WithViewer`, and the request pool sends it as each transaction's settings, which row security reads (`dispatch-store`).
`Viewer.Credential` is the request's own caller as a `model.CallerCredential`, the four fields of `Actor` that `SameCredential` compares (`CallerCredentialOf`).
Only the API's viewer middleware sets it, and only the going rule reads it, so a question about every project is read back by the credential that asked it alone.
`Credential.Projects` carries a personal token's list as well as a broker token's.
