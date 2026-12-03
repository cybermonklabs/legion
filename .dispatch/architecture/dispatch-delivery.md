---
title: Delivery timeline intake and reconcile
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-auth, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow]
---
The Delivery page's record of pull requests, workflow runs and deploys, kept from GitHub two ways. The intakes consume GitHub notifications from NATS on durable consumers (one binder per durable, the other process standing by): `Intake` checks each message's subject before decoding anything, and runs pull requests and workflow runs at once up to the consumer's `MaxAckPending`, in delivery order per pull request or run; `StopDelivering` hands its queued messages back to NATS for the next holder. `Intake` also hands each push of a branch to the architecture importer, while delivery settings are saved (it runs only then) and as no delivery fact, so a component source is imported when its branch moves; it reaches the importer through `PushImports`, an interface this package declares, so the package imports no `architecture` package (`cmd/dispatch` passes the importer to `StartIntakes`). Both intakes route by one `SettingsCache`, read at start and again when `delivery_settings_changed` notifies `dispatch_delivery_settings` (migration 0156). The reconcile (`Reconcile.Run`) is a five-minute timer loop (`duty.RunJittered`, lease `delivery-reconcile`) that catches up what no webhook delivered, since GitHub has no feed of what was missed; `measures` computes the DORA and pipeline figures from the stored rows. The unowned P0 measure and the open P0 set (`ListUnownedP0`, `CountUnownedP0`, `OpenP0Keys`) count an issue that inherits P0 beside one whose own priority is 0, live at each read: each statement starts with `openP0Descent` (`unowned.go`), which takes the issues whose own priority is 0 through `issues_open_p0` and `issues_done_p0` and descends through `issues_parent_key` to each issue under them that takes that P0. It reaches NATS through the listener's bus client (`envoy-listener`), GitHub through the App client (`dispatch-auth`), and decodes envelopes with the generated Go contracts (`contracts`).

The views in `model.go` are what the Delivery page's reads answer: `GET /api/v1/delivery/timeline` and `GET /api/v2/delivery/timeline`, one row of the INFRA-979 tree that keeps its v1 shape in both versions (`OfINFRA979`, `api/routes_versions.go`), and one run with its jobs at `GET /api/v1/delivery/runs/{id}` and `GET /api/v2/deploy-runs/{id}` (`api/route_api_v2_deploy-runs_{id}+get.go`). The first `legion-envoy` release that carries pull request #4274 serves the `/api/v2` paths; the `/api/v1` paths are deprecated from that release and answer the same until a deployment ends `/api/v1`.

The delivery tables are rows of repositories, and their policies read the repository rule (`dispatch_repo_visible`).
A viewer reads a repository that an issue of a project it sees resolves to, along that issue's parent chain within its project, or that project's default repository, and an open viewer also reads a repository no issue resolves to; a row that names an issue is read through that issue.
The texts of a pull request and the read of GitHub it is owed (`pull_request_texts`, `pull_request_reads_owed`) hold no issue, so each is read as that pull request's stored head row is (`dispatch_pull_request_visible`): through the issue the head names, else by its repository.
A queued move of a pull request's issue (`pull_request_attribution_moves`) is read through each issue it names, and a commit's claim on its read of GitHub (`commit_pull_reads`) by the repository rule.
The rule compares repositories without case, as GitHub does: it reads the lower case form an issue and a project store, and the delivery tables keep GitHub's own spelling.
With no private project every open viewer reads every row.
The intakes, the reconcile and attribution write on the system store, as the owner.
The results path's reads on the request store compare a repository without case (`lower(repo)`), which is not leakproof, so each finds its keys through a function that runs as its owner, given a row the caller read, and applies the table's policy (`dispatch_pull_request_head_of`, `dispatch_pull_request_heads_at_commit`, `dispatch_pull_request_heads_merged_from`, `dispatch_issue_links_at_url`).
Each then reads every stored row by its primary key under row security, and a head a read-only caller's request learned from GitHub alone stays in its answer (`answeredHeadsRelation`).
A session group belongs to no project, but its memberships are rows of its sessions, so a rename, an edit or a delete of a group that holds a session its writer may not see is refused, `409 SESSION_GROUP_HOLDS_UNSEEN`, and writes nothing (`ErrSessionGroupHoldsUnseen`, `refuseUnseenMembers` in `groups.go`); the members are read as the owner and compared with those the request role reads.

`Intake` records merge window facts for the repositories `DISPATCH_MERGE_WINDOW_REPOS` names (`window_facts.go`, `RecordWindowEnvelope`): reviews, check settlements, queue moves, draft flags, stack membership and merge groups.
It stores them in `pull_request_reviews`, `pull_request_window_facts`, `pull_request_window_checks`, `merge_window_repositories` and `merge_window_merge_groups`.
Each table notifies `dispatch_merge_window` only when a statement changes a row.
`Intake` does not decode these events for other repositories.
The listener's CI record (`cistore.Reader`) and check settlements use the same rule for each head (`window_checks.go`), without GitHub's check rollup.
An approval counts only once a writers-only GitHub read returns it. A review event is not proof of write access.

A queue move does not establish queue membership.
A queue move, a submitted approval or a review read interrupted by a newer event wakes `WindowReconcile` on `dispatch_merge_window_refresh`.
The refresh reads repositories with a queue move due and pull requests with reviews that need confirmation.
The same loop attempts a complete read every five minutes to recover missed events.
A sibling's refresh does not satisfy a due complete read under the shared `merge-window-reconcile` lease.
A failed queue read marks queue membership unread.
A failed direct or paginated writers-only read marks the affected reviews unread until the next complete read reads those pull requests again, approved or not.
A failed or absent read of the CI record marks the head's checks unread.
A failed search or rules read does not advance the repository's last complete read time.
`ReadWindow` returns facts for each selected current head and the layer on each head branch.
It reads `pull_request_heads` without writing to it. `mergewindow` holds the readiness rule `Ready` and imports no Dispatch package.
