---
title: Identity and credentials
parent: daemon
paths: [packages/daemon/internal/claim]
---
Stage 2 on `main` provides the `internal/claim` role, token, and registration vocabulary, which nine of the coordinator's fifteen packages import: `cmd/legion`, `internal/api`, `internal/daemon`, `internal/runtime` with its `fake` and `tmux` implementations, `internal/store`, `internal/stream` and `internal/supervise`. Stage 3 plans daemon-held GitHub App credentials and role-bound per-command grants; Stage 5 plans the Legion service identity workers use to authenticate to Dispatch and Envoy. `internal/appauth` and `internal/credential` are those two stages' planned packages and do not exist yet.

Beside the six roles of `claim.Roles` and the controller's, the vocabulary holds `claim.RoleSubOwner`, the role `sub-owner` of the agent that writes the parts of a task. It is none of `claim.Roles`, so `IsRole` refuses it, `NewToken` builds no token of it, and no pod's role list holds it. `appauth.AppRoleFor` gives it the review App, because a sub-owner writes no issue branch. No claim is made on it yet.
