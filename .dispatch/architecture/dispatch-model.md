---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, dispatch-auth, dispatch-store, envoy-listener]
paths: [packages/envoy/internal/dispatch/model, packages/envoy/internal/dispatch/asks, packages/envoy/internal/dispatch/rank, packages/envoy/internal/dispatch/deliveryrank, packages/envoy/internal/dispatch/identity]
---
The row and read shapes the API and the document service share (`model`, a search hit and the answer state of an ask hit among them), plus four small packages that travel with them: ask-follower bookkeeping (`asks`, whose `PlanFollowAuthor` and `PlanFollowNewAsk` plan an author's follow in a writer's read phase and whose `PlannedFollow.Queue` puts it on that writer's write-phase batch, `store.WriteBatch`), fractional rank allocation (`rank`), delivery rank (`deliveryrank`), and actor identity resolution with the sign-in pool's membership check, which names every person by lowercase email (`identity`, which imports `auth` and the listener's `oidc`). None is large enough to be its own component, and the bugs they produce — a rank collision, a missed follower, an ask read through the wrong columns — surface across every caller at once.

`deliveryrank` compares issue ranks under each source project's setting.
`Load` reads the exact line and slot holders, their resolved priorities and their unfinished reverse dependencies in one snapshot.
A private input outside the caller's scope still affects rank but does not enter the read set.
`BuildAnswer` keeps the caller's returned order within each band, orders the starting keys in that band, names the first waiting key of that line as `First`, and says for each holder whether `First` ranks above it.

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

`model.CheckStateChangedEventPayload` (`model.go`) is the payload of `check.state_changed` (`model.CheckStateChangedEventType`), the event of the system actor `model.CheckStatesActor` (`dispatch-check-states`).
`events.Broker.Notify` is true only for a `user` actor (except the child events), so the event reaches no inbox; no Dispatch writer appends it yet.
The payload holds the state of one `before_merge` check at one head, an open head or one an open pull request has left: `Issue`, `CheckArtifactID`, `Repo`, `Head`, `PullRequests`, `Checks` (the head's set of checks), `Check`, `CheckVersion`, `State`, `Reason`, `Roles`, `Results`, `CICase` and `Serial`.
In the set form `Check`, `CheckVersion` and `State` are nil and the payload tells a head's set of checks alone; `CheckArtifactID` is nil where the issue has no Verification document.
`State` and `Reason` carry `enum` tags (`yes`, `no`, `unknown`; empty, `fail`, `no_result`, `pass_and_fail`, `read_failed`), and the `enum` tag of `CICase` lists `""`, then the cases of `contracts.CheckCICasesEnded`, then those of `contracts.CheckCICasesNotEnded`, which `TestTheCICaseTagIsContractsList` holds to the generated lists.
`CheckStateChangedEventPayload.MarshalJSON` writes each list a writer left nil (`PullRequests`, `Checks`, `Roles`, `Results`) as `[]`, never `null` (`TestCheckStateChangedEventPayloadWritesEachListAsAList`).
`TestCheckStateChangedEventPayloadGolden` (`check_state_payload_test.go`) writes both forms to `packages/contracts/fixtures/dispatch-events/check-state-changed.json` under `UPDATE_GOLDEN=1` and otherwise compares the bytes.
`model.HandoffSummary` carries `CheckStatesSerial *int64` (`check_states_serial`, omitted when nil), which no route or column sets, so every handoff omits it.

`model.MessageDelivery.WithdrawnAt` records when a stop removed a message from that attempt's session queue.
The database column `message_deliveries.withdrawn_at` is nullable. SQL `NULL` means no withdrawal.
HTTP responses omit `withdrawn_at` when the model pointer is nil and include the timestamp otherwise.
The withdrawal does not overwrite the delivery state or acceptance fields.
`model.MessageWithdrawnEventPayload` carries the message ID, attempt, session ID, original target and stopped turn ID, but no message text.
