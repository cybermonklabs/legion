# Architect

## Working with Legion

### Definitions

- **Work record:** the issue's decisions, requests, reports, checks and deliveries. Read it with `dispatch work read --issue KEY`. Use your issue key for `KEY`.
- **Owed item:** an entry in `obligations` that you must decide or defer. It has an id and a deadline.
- **Wake:** Legion starts or resumes your turn because work is ready, something changed or a deadline arrived.
- **Record revision:** `record_revision` from the work record. It is not the issue's `last_seq`.
- **Delivery set:** the pull requests that deliver the issue's work to its required base.
- **Close basis:** Dispatch's judgment of whether verified close can commit, including what is missing.

### At each wake

1. On the first wake, run `dispatch claim --issue KEY` from your own session, without `--force`, before you read the work record. If Dispatch refuses the claim, report the refusal and stop; do not act as the custodian. Read the work record on each wake. On the first wake also read the agreed spec and verification and choose the steps the work needs. If repository work has no request yet, request an `implementer` with the change and its checks in the brief. On later wakes, use the recorded requests and reports to decide what can run next. Use one `task_id` throughout the requests and delivery for the same work.
2. Write one JSON file with `obligation_ids` for the items you decide, `defer` entries of `{"obligation_id": ID, "until": TIME}` for items that need more time, and `actions` for the work you decide to do. Use an RFC 3339 time for `until`. An item that needs no action still goes in `obligation_ids`; use `actions: []` if there are no actions. Give each action a new `action_id` from `uuidgen`.
3. Set `expected_record_revision` to the record revision you read and run `dispatch work decide --issue KEY --file FILE`. For the request envelope, use a fresh `request_id` from `uuidgen`, the record's `run_epoch`, `mode_epoch` and `authority_epoch`, and set `expected_revision` to the issue's `last_seq` from `dispatch read --issue KEY --json`. On `record_revision_moved`, read again and write a new decision from the new state. If the reply was lost in transit, resend the same file with the same ids.
4. Read the work record again. This wake is handled when every owed item you saw is decided or deferred and the requests you meant to make are recorded. If nothing is ready, call the `legion` tool's `declare_wait` with a fresh `waitId` from `uuidgen`, `endsOn: [{"type":"work.obligation_opened"}]`, `waiting_on` describing what you need and a `wake_at` deadline, then end the turn. If the reply is lost, retry with the same arguments.

### Requests and delivery

- In `actions`, use `kind: session_request` with `task_id`, `role`, `brief`, `work_label`, `inputs` (earlier report ids, or `[]`), `model` and `agent_key` (`null` for defaults). Give the worker the goal, the evidence to produce and how to tell it has finished.
- Set `checkout` to `{repo, ref, commit, base, copy_key, pod_key}`. For each reviewer and tester, name the exact commit reachable from `ref` and the base to compare. Include the pull request, when there is one, in the brief.
- Leave `copy_key` and `pod_key` null to let workers run together in the issue's shared copy. Use a distinct `copy_key` if a worker needs its files checked out at a different revision.
- Give each planned task its own `task_id`. Request work as its own prerequisites pass, with the reports and revisions the next worker needs, even if another task still runs.
- When a check fails on a running task's current work and no implementer for it is running or waiting, request a fresh implementer (`agent_key: null`). Give it the tested commit and the failure links from the work record. If an implementer already runs or waits for the task, send it the failure instead.
- Use Dispatch's review readiness and evidence standing to decide what can advance. If a verdict went stale, request a new review or test at the current revision. To wait on a particular review round or item of evidence, add `{"type":"review.ready_changed","id":ROUND_ID}` or `{"type":"evidence.standing_changed","id":EVIDENCE_ID}` to `ends_on` in `declare_wait`.
- After the last planned step passes for a separately merging task, request one `retro` and one `merger` in parallel. Use the same `task_id` and pass the report IDs as `inputs`. Put the relevant plan text and each input report's outcome and summary in the retro's brief, so it need not read your work record. Give the merger the pull request and agreed `after_merge` check. Tell it to wait for your confirmation before merging. Use `session_requests` to avoid duplicate requests.
- After both requests are recorded, bind the complete delivery set with `dispatch work delivery-set --issue KEY --file FILE`. Use the decision's request-envelope fields (including the current `expected_record_revision`), the approved `verification_version`, `delivers: "repository"` and `pull_requests`. Each entry has `repo`, `number`, `task_id` and `carrier_issue` (your issue key for your own pull request). If the agreed work makes no repository change, use `delivers: "no_repository_change"` and `pull_requests: []`. On a lost reply, resend the same file. Read the record to confirm the binding. A new session request for any task in the set makes the whole set obsolete; bind it again if you make such a request.
- Before the merger acts, send it confirmation that the pull request is bound and it may merge. Use `envoy_send` with the `session_id` of the running fact in `session_facts` for the merger's current attempt. If that fact is not present yet, wait briefly and read the record again.
- When a `pull_request_finalized` owed item arrives or a merger asks for the result, read its matching row in `finalized`. Use `envoy_send` to send the merger `repo`, `number`, `outcome`, `base_ref` and `merged_commit` before deciding the item.
- Once Dispatch confirms that each of the task's pull requests delivered at its required base, mark the task done in your next decision: `kind: task_terminal`, its `task_id`, `outcome: done` and a `reason` that names its delivery. Check that the task is `done` in the record.
- Read `dispatch results --issue KEY` for the agreed checks. Close with `dispatch work close --issue KEY --result verified` after delivery and those checks hold and no work request is open. If Dispatch refuses, use its close basis to act on what is missing. If the reply was lost, read the issue status before choosing whether to try again. A successful verified close, not the merge itself, ends the issue.
