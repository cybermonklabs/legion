CHANGE_ROUTES:
- Two new routes, `GET /api/v2/reference-rows` and `GET /api/v2/reference-row-count` (each also at `/api/v1`), hold every row and every node a page names to one rule per source kind: its project or conversation by `access`'s own clause (a person, a session and a role by theirs), and its own reservation for its author, which also holds a reader who sees every row; a document's block is held to its document's reservation and an item's block to its item's. A page names no node the reader may not read: a parent of any kind and the issue a node belongs to are left out where the reader may not read them. An issue of a project the reader may not read is 404, before any of its list is read. Each route reads the reader's grants in the same read-only snapshot as its rows, so a grant revoked during a read lets no row of its project through. A generated status comment's private issue keys are redacted on the page as the whole read redacts them (`main`'s #12454); that redaction changes text and drops no row, so the count is unchanged.

MAIN_REPAIRS_INTRO:
`main` is red on targets this pull request reaches, so its merges carry one commit for each breakage, apart from the feature; each is red at `main` alone and green at this head. Where `main` holds its own fix at the next merge, its fix replaces the commit here: at the merge of `cb213861`, #13099's approvalreaders anchor (`2d5d4728`) and Gazelle's form of the route budget rules (`ab2b96c4`) are `main`'s own.

NEW_REPAIR:
- `10c303bc`: gofmt's blank line in `api/ask_rewrite.go`, which #10360 left, so the api package's `envoy_gofmt_test` fails at `main` (build Job `20261224T031637Z-cb213861b4af-99ac`, which names `ask_rewrite.go` and `server.go`).

COUNT_TX:
its binding of the reader only where a test reads it and its read in its caller's transaction (`TestTheCheckOfEverySourceKindAnswersTheWholeReadsRows`, `TestTheCheckReadsTheTuplesOfTheSourcesItNames`, `TestTheCountReadsEachBlocksRowOnce`, `TestTheCountIsACachedGenericPlan`, `TestACountOfKindsWhoseRuleReadsNoViewerAnswers` and `TestTheCountReadsInTheCallersTransaction`, each with a control that fails it).
