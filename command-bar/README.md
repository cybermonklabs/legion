# Our lines for the command bar, for INFRA-10019's part 12c

**15 files, one patch each,** against INFRA-10019's text `b7545a05`. Each patch fits there. `git apply` or `patch -p1` from the root.

## Fill first, then keep

Once part 6 is in, nothing is refused while everything is public. `withGoingSources` fills only after a refusal, so it would never fill, and each copy of a source without keys would keep `*` for good.
- **What to do:** call `Store.FillSources` once, outside the save's transaction, and only then `keepGoingRunProtection`, `keepGoingRequestProtection` or `keepGoingPlanProtection`, as part 6's `fillGoingSources` does. An error with a nil answer ends the save.
- **Where:** `api/going_agent.go`, `going_agent_call.go`, `going_link_words.go`, `going_plan_adapter.go`, `going_routes.go`.
- **The test that changes with it:** `TestARunKeepsNoCopyOfASourceThatCannotBeFilled` expects the old refusal.

These patches don't contain that change.

## These need our parts 7a and 7b on `main` first

| Patch | What it does | What it needs |
| --- | --- | --- |
| `going_items.go.patch` | A hit on an issue names only the pull requests that the reader may see. One whose words are unread is left out once something is hidden. | `beginItemRead`, `readPullRequestItemUses` (7a), `hidesUnreadWords` (7b) |
| `going_routes.go.patch` | Calls that read. | `going_items.go.patch` |
| `route_api_v2_going-requests+post.go.patch` | Gives the route the rule `OwnerReadsRepositoryReferences`. Without it the route answers 500. | `going_items.go.patch` |

`going_plain_reads_test.go.patch` belongs to them: it calls the changed function.

## These need nothing of ours

| Patch | What it does |
| --- | --- |
| `going.go.patch` | One function for the locks of a run's sources before its request. |
| `going_card_coordination.go.patch` | Takes the hold of a short card on the server's own pool instead of the request's. |
| `going_grant.go.patch` | Reads the token of a run as the tables' owner (`OwnerReadsGoingRunGrant`), since `agent_tokens` is closed to requests. |
| `going_plan_lookups.go.patch` | A plan's look at an issue shows a limited member no revision of its priorities. |

## Tests

Two of them can need more than the text above. Nobody has compiled the tests without our other parts.
- `going_agent_test.go.patch` uses `firstRow`, a helper of our part 5b.
- `going_command_review_controls_test.go.patch` sets `EveryProject` in a viewer, a field that our parts bring.
- The others: `going_card_window_test.go`, `going_copy_privacy_test.go` (new), `going_grant_privacy_test.go`, `going_privacy_test.go`, `going_source_lock_order_test.go`.

## A sixteenth patch: `going_historical_priority_test.go.patch` (from 9b)

- It holds `TestGoingIssueLookupRetainsPriorityAtTheHistoricalCut`, which sets `planBackend.inherits`, a field that only INFRA-10019's tree has.
- In our joined tree the same test still stands in `api/issue_priority_consumers_test.go`. Whoever joins 12c deletes one of the two.
