---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, dispatch-auth, dispatch-store, envoy-listener]
paths: [packages/envoy/internal/dispatch/model, packages/envoy/internal/dispatch/asks, packages/envoy/internal/dispatch/rank, packages/envoy/internal/dispatch/deliveryrank, packages/envoy/internal/dispatch/identity]
---
The row and read shapes the API and the document service share (`model`, a search hit and the answer state of an ask hit among them), plus four small packages that travel with them: ask-follower bookkeeping (`asks`, whose `PlanFollowAuthor` and `PlanFollowNewAsk` plan an author's follow in a writer's read phase and whose `PlannedFollow.Queue` puts it on that writer's write-phase batch, `store.WriteBatch`), fractional rank allocation (`rank`), delivery rank (`deliveryrank`), and actor identity resolution with the sign-in pool's membership check, which names every person by lowercase email (`identity`, which imports `auth` and the listener's `oidc`). None is large enough to be its own component, and the bugs they produce — a rank collision, a missed follower, an ask read through the wrong columns — surface across every caller at once.

`deliveryrank` holds the one delivery order of the issues of every project, with no priority term and no project term.
An issue's own rank (`Base`) is its board rank compared as bytes, then its creation time, then its key (`Compare`), which answers `Same` only for one key, so the order is total.
Its effective rank (`Ranked.Effective`) is the highest (`Highest`) of its own rank and the effective rank of each unfinished issue that an unfinished `blocked_by` link says it blocks, in any project, and `CompareRanked` orders two issues by effective rank, then own rank.
`Setting` keeps only `BoardRankAlone`, which the per-project answer names in its `rank_order` field because the deployed Legion daemons require that field.
`Load` reads the exact line and slot holders of one project, and `LoadAcross` exact keys of any projects, each with its keys' unfinished dependency closure, in one snapshot.
`LoadAcross` reads only the issues of the projects its `Readable` covers, in each of its queries (`readableProjects`), so an issue of any other project is no input of its rank at all: it lends no rank, through no link of a chain, and its row never leaves the database. `Load` and `LoadEach` read every project.
Each answers unread `RANK_BOUND` for a closure past `MaxClosure` (5,000 issues) or one that holds a cycle, and `RANK_INPUT_MISSING` for a key no issue holds, in `Load` a key no issue of its project holds, and in `LoadAcross` an issue of a project its `Readable` does not cover.
`LoadEach` answers an unread rank for each key apart, so a key whose rank cannot be read leaves every other key ranked; the merge window reads its pull requests' issues through it.
In `Load`, a private input outside the caller's scope still affects rank but does not enter the read set.
`BuildAnswer` answers one band, `All`, for a line that holds a key: the caller's returned keys in their order, then the starting keys by `CompareRanked`.
It names the first waiting key of that line as `First`, and says for each holder whether `First` ranks above it.
`BuildAcross` orders exact keys by `CompareRanked`, highest first, and names the issue each inherited rank comes from, which the caller can read, since `LoadAcross` read it.
`CutoverActor` and `CutoverSummary` are the system actor and the published summary of the `project.updated` events the delivery-rank cutover appends (`api.DeliveryRankCutover`, `dispatch-api.md`).
`model.Project` carries no delivery-rank setting, so neither a project route nor a `project.created` or `project.updated` event carries `rank_order`.

`Suggestions` holds the search outcome, mode, words and related items.
It also names the near copies a `--force` create went past and the likely duplicate an unforced create can report.
Its `OtherProjects` lists the nearest answered questions from other projects.
Those items name their project in `Owner.Project`; same-project items fill that field for document owners only.
`WriteSuggestion` uses `RelatedAsk` for the ask state, not the answer.
`Suggestions` has no `Decision` field; `WriteSuggestion` has no `AnsweredBy` or `AnsweredAt`.
`RelatedChecksReport.OtherProjectOffers` counts writes that offered an answered question from another project.
It reads `write_suggestions`, not `related_checks`.

`model.Credential` carries `ReadOnly`, which is true for every credential that holds the OAuth scope `read`: a broker token from a read entry or from a trade that asked for `read`, and a personal token minted with `read`. It also carries `Cut`, the past time a read-only credential reads at, the zero time for none. `read` is not among `Credential.Scopes`, which are the scopes a route can require. `model.ScopeRead` is the word that marks a read-only credential: `GET /api/v1/whoami` lists it after the scopes, and a read-only personal token's set holds it, which the token mint takes, `agent_read_tokens.scopes` keeps, the token list names and the token's scope change refuses. Dispatch's read-only gate reads the mark and the cut, and serves such a credential on the reads of its read class alone. It also carries a broker token's `ProjectScope` as the broker answered it, read as its base word, which is how the sign-in check tells an account entry's token naming no person (`named`, whose writes are recorded under its account) from a machine's nobody signed in on (`person`, which writes nothing); a read-only credential is neither, since it writes nothing.

`identity.Refusal` names an identity error's code from the API's code list (`api/apicode`). A `/api/v2` route, served from the first `legion-envoy` release that carries pull request #4274, answers it. `WriteError` answers it outside the API's routes under the name and status `/api/v1` gives it, and `/api/v1` is deprecated from that release.

`model.Issue` and `model.IssueSummary` each carry `DueDate *string` (`due_date`, after `ResolvedRepo`), never omitted, holding a calendar day as `YYYY-MM-DD` or `null` when none is set.
`model.IssueEventPayload` embeds `model.Issue` and carries `due_date` on `issue.created`, `issue.updated` and `issue.closed` events.

`model.MessageDelivery.WithdrawnAt` records when a stop removed a message from that attempt's session queue.
The database column `message_deliveries.withdrawn_at` is nullable. SQL `NULL` means no withdrawal.
HTTP responses omit `withdrawn_at` when the model pointer is nil and include the timestamp otherwise.
The withdrawal does not overwrite the delivery state or acceptance fields.
`model.MessageWithdrawnEventPayload` carries the message ID, attempt, session ID, original target and stopped turn ID, but no message text.
