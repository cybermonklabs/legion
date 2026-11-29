---
title: Identity and credentials
parent: daemon
paths: [packages/daemon/internal/claim]
---
`internal/claim` holds the vocabulary of a role claim: the token that names a claim, the role that the claim is on, and the wire between the daemon and the agent that holds the claim. The package imports no other Legion package, so each package that speaks about claims can import it. Its importers include `cmd/legion`, `internal/api`, `internal/appauth`, `internal/credential`, `internal/daemon`, `internal/prompts`, `internal/store`, `internal/stream`, `internal/supervise`, `internal/workspace`, and `internal/runtime` with its `fake`, `sandbox`, and `tmux` runtimes.

`internal/appauth` mints GitHub installation tokens for the two GitHub Apps of Legion, `implement` and `review` (`appauth.Roles`). `appauth.AppRoleFor` selects the App of a role: the implementer and the merger use `implement`, and the architect, the planner, the tester, the reviewer, and the controller use `review`. `appauth.GitHubCredential` builds the gh files of a role from the installation leases of its App. `appauth.ControllerCredential` builds the bundle of the controller, which holds only read-only leases of the `review` App.

`internal/credential` holds the short-lived grants that the commands of a worker redeem. Only the daemon holds these grants, in its process memory, so a restart of the daemon invalidates all of them (`credential.Grants`). `Grants.Mint` records a grant for a claim that a route authenticated, and `Grants.MintController` records a grant for the controller's session, and `Grants.MintOperatorController` records a controller grant for the operator's bearer, which a route mints for a call that the operator authorized (`api/credentials.go`) and which `legion issue status` redeems. Each grant expires sixty seconds after the daemon mints it. A route refuses the grant of a claim when the claim no longer holds the capability that minted the grant (`Grants.StillMatches`).

Beside the six roles of `claim.Roles` and the controller's, the vocabulary holds `claim.RoleSubOwner`, the role `sub-owner` of the agent that writes the parts of a task. It is none of `claim.Roles`, so `IsRole` refuses it, `NewToken` builds no token of it, and no pod's role list holds it. `appauth.AppRoleFor` gives it the review App, because a sub-owner writes no issue branch. No claim is made on it yet.
