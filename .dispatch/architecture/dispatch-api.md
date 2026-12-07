---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---
`check.branches` is a whitespace-separated list of Git branch names or `<owner>/<repo>:<branch>` entries (`docs.refuseCheckBranches`).
The results and checks routes serve the entries as written and compare `before_merge` checks only with matching pull request heads (`comparisonReader.headBases`).
A plain branch name matches that branch in every repository of the issue; a qualified entry matches only in that repository, ignoring case in the repository name and matching the branch name exactly.
A pull request matching any check's entries is a part. While a part is open, a `before_merge` check without branches compares with no head and reads `not_yet_due`.
A check CI proves that names `ci_repo` is compared with that repository's pull request heads alone: without branches it is not yet due only while a part is open in that repository, and its branches, where it names any, narrow those heads.
