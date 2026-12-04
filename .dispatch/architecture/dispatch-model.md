---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib]
paths: [packages/envoy/internal/dispatch/model]
---
The legacy model module holds the database row and response shapes that Dispatch's API and document service share.
Its layer in the module order is `legacy`: it may import `lib`, and only `api` and `app` may import it.
The `asks` package for follower bookkeeping belongs to `dispatch-asks`, fractional rank allocation (`rank`) belongs to `dispatch-lib`, and actor resolution and the sign-in membership check (`identity`) belong to `dispatch-identity`.

`model` carries the related-item check's result (`Suggestions`: its outcome, how it searched, the search words, the related items with each ask's answer state as `SearchAsk`, the near copies a `--force` create went past, and the likely duplicate an unforced one is told) and the records route's report (`RelatedChecksReport`). `Suggestions` also carries `OtherProjects`, which rides beside `Related`: for a write that asks a person a question, the answered questions of other projects that stand nearest to it in meaning. Each such item names its project in `Owner.Project`, which the one-project items fill for a document owner alone. `Suggestions` has no `Decision` field, and `WriteSuggestion` no `AnsweredBy` and no `AnsweredAt`. `RelatedChecksReport` carries `OtherProjectOffers`, the writes of the window that offered such a question, which the records route reads from `write_suggestions` and not from `related_checks`.

`model.Credential` carries `ReadOnly`, which is true for every credential that holds the OAuth scope `read`: a broker token from a read entry or from a trade that asked for `read`, and a personal token minted with `read`. It also carries `Cut`, the past time a read-only credential reads at, the zero time for none. `read` is not among `Credential.Scopes`, which are the scopes a route can require. `model.ScopeRead` is the word that marks a read-only credential: `GET /api/v1/whoami` lists it after the scopes, and a read-only personal token's set holds it, which the token mint takes, `agent_read_tokens.scopes` keeps, the token list names and the token's scope change refuses. Dispatch's read-only gate reads the mark and the cut, and serves such a credential on the reads of its read class alone. It also carries a broker token's `ProjectScope` as the broker answered it, read as its base word, which is how the sign-in check tells an account entry's token naming no person (`named`, whose writes are recorded under its account) from a machine's nobody signed in on (`person`, which writes nothing); a read-only credential is neither, since it writes nothing.

`identity.Refusal` in `dispatch-identity` names an identity error's code from the platform's API code list (`api/apicode`).
A `/api/v2` route, served from the first `legion-envoy` release that carries pull request #4274, answers it.
`WriteError` answers it outside the API's routes under the name and status `/api/v1` gives it, and `/api/v1` is deprecated from that release.

`model.Issue` and `model.IssueSummary` each carry `DueDate *string` (`due_date`, after `ResolvedRepo`), never omitted, holding a calendar day as `YYYY-MM-DD` or `null` when none is set.
`model.IssueEventPayload` embeds `model.Issue` and carries `due_date` on `issue.created`, `issue.updated` and `issue.closed` events.
