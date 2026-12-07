---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, dispatch-api, dispatch-auth, dispatch-pmdoc, dispatch-refs, dispatch-store, dispatch-text, envoy-listener]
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

`model.Credential` carries `ReadOnly`, which is true for every credential that holds the OAuth scope `read`: a broker token from a read entry or from a trade that asked for `read`, and a personal token minted with `read`. It also carries `Cut`, the past time a read-only credential reads at, the zero time for none, and `TokenExpiresAt`, a personal token's `expires_at` in UTC (zero for every other credential), which `model.AgentToken.ExpiresAt` also carries in token lists and mint answers. `read` is not among `Credential.Scopes`, which are the scopes a route can require. `model.ScopeRead` is the word that marks a read-only credential: `GET /api/v1/whoami` lists it after the scopes, and a read-only personal token's set holds it, which the token mint takes, `agent_read_tokens.scopes` keeps, the token list names and the token's scope change refuses. Dispatch's read-only gate reads the mark and the cut, and serves such a credential on the reads of its read class alone. It also carries a broker token's `ProjectScope` as the broker answered it, read as its base word, which is how the sign-in check tells an account entry's token naming no person (`named`, whose writes are recorded under its account) from a machine's nobody signed in on (`person`, which writes nothing); a read-only credential is neither, since it writes nothing.

`identity.Cache` (`identity/cache.go`) is a server process's in-memory identity cache, shared by `CookieIdentity`, `Membership`, `IAPIdentity`, `HeaderIdentity` and the API's personal-token lookup (`api.Deps.IdentityCache`). It keeps at most 65,536 entries (`identityCacheEntries`, least recently used dropped first), each standing at most 5 seconds (`identity.IdentityCacheTTL`) from when the read began (`Cache.startRead`), cut to the time left on a membership confirmation (`Membership.Confirm`, `MembershipMaxAge` less `ConfirmedAge`) or to a live personal token's `expires_at` so a kept answer never outlives either. It holds three kinds of entry: a sign-in cookie's session generation by login (a cookie of an older generation is refused from the cache, and one of a newer generation reads through and replaces it), that IAP or header identity recorded a person in `people` by login (IAP still verifies each request's assertion), and a personal token's row by SHA-256 (`KeptToken`, indexed by token id for drops; unknown tokens are never kept, and revoked or expired ones are kept for `IdentityCacheTTL`). The process that ends a credential or changes a token's scopes drops its own entries at once (`ForgetLogin`, `ForgetToken`), and a read that began before a drop is not kept; another process reads the change when its entry ends. Concurrent misses on one credential share one read (`Cache.join`, `Cache.JoinToken`, a `singleflight` on the context of none of the requests, bounded by `identityReadTimeout`), so a burst of first requests runs each identity statement once and writes a token's use once; only the callers that joined a read take its answer. A nil `*Cache` keeps nothing (`api.DepsInput.IdentityCacheOff`).

`identity.Refusal` names an identity error's code from the API's code list (`api/apicode`). A `/api/v2` route, served from the first `legion-envoy` release that carries pull request #4274, answers it. `WriteError` answers it outside the API's routes under the name and status `/api/v1` gives it, and `/api/v1` is deprecated from that release.

`model.Issue` and `model.IssueSummary` each carry `DueDate *string` (`due_date`, after `ResolvedRepo`), never omitted, holding a calendar day as `YYYY-MM-DD` or `null` when none is set.
`model.IssueEventPayload` embeds `model.Issue` and carries `due_date` on `issue.created`, `issue.updated` and `issue.closed` events.

`model.MessageDelivery.WithdrawnAt` records when a stop removed a message from that attempt's session queue.
The database column `message_deliveries.withdrawn_at` is nullable. SQL `NULL` means no withdrawal.
HTTP responses omit `withdrawn_at` when the model pointer is nil and include the timestamp otherwise.
The withdrawal does not overwrite the delivery state or acceptance fields.
`model.MessageWithdrawnEventPayload` carries the message ID, attempt, session ID, original target and stopped turn ID, but no message text.
