# Fixtures captured from a running Dispatch

Each file here was captured from a deployment's Dispatch, on `/api/v2`, between 2026-12-01T05:20:53Z and 2026-12-01T05:26:38Z, then rewritten for this public repository.
They were first captured on 2026-11-26, on `/api/v1`; this capture replaces that one, and no `/api/v1` capture is kept.
Every text is replaced by neutral words, every issue key by `ACME-<n>`, and every id, session, agent, host and path by a neutral one.
Each shape is kept as captured: the keys and their order, the nesting, lists of strings, empty lists, lists of objects, and keys that hold spaces (each such key is now `Topic <n> of the round`).
A list is cut to its first three items; a time, a version and a number are as captured.
Each test reads a file through its route's schema (`capturedAnswer`, `web/src/__tests__/captured-answers.ts`), and a capture the head's document has outgrown is replaced by a typed builder that holds its values, as `step-with-report.json` below is.

Every read below sends one header, built from the deployment's own credential, which only reads:

```
auth() { printf 'Authorization: Bearer %s' "$(< "$DISPATCH_TOKEN_FILE")"; }
```

## `handoff-bodies.json`

Handoffs of two issues, one of each shape their bodies held, each as `GET /api/v2/handoffs/{id}` answers it: the list's fields (`id`, `issue_key`, `phase`, `version`, `author`, `created_at`) and `body`, the text as stored.
The shapes are `{head}`; `{head, note}`; a test handoff `{head, implementerProof: {verdict, how}, failures: [], failed}`; a review handoff whose `keyFindings` is a list of objects; an implement handoff with lists of strings, an empty list, lists of objects and keys that hold spaces; and a plan handoff with an object inside an object.
`HistoryHandoff.test.tsx` draws each of them (row H5), and `handoff-rows.test.ts` reads the same bodies.

The web client reads the bodies of an issue's handoffs on `GET /api/v2/issues/{key}/handoffs/bodies` (`api.getHandoffBodies`), whose entries are `{id, body, field_trees}` and no more.
The deployment's Dispatch answered that route `404 NO_ROUTE` when the files were captured, so no answer of it is kept.
The record `GET /api/v2/handoffs/{id}` answers (`api.getHandoff`) holds the two members every entry of the bodies read has, `id` and `body`, and the list's fields beside them, so these files hold that record.

The capture, for each issue:

```
curl -fsS -H @<(auth) "$DISPATCH_URL/api/v2/issues/<KEY>/handoffs?limit=200" | jq -r '.items[].id'
curl -fsS -H @<(auth) "$DISPATCH_URL/api/v2/handoffs/<id>"
```

## `step-with-report.json`

The first run of an issue's steps, which names the handoff it reported in `report`, with all members the `/api/v2` record holds: `id`, `issue`, `task`, `step`, `kind`, `role`, `type`, `agent`, `session`, `model`, `set_model`, `answers`, `generation`, `attempt`, `started_at`, `ended_at`, `result`, `returned_to`, `report`, `rating`, `rating_reason`, `experiment` and `variant`.
`history-model.test.ts` places it in the history with the handoff it reports (row M3).

The capture, from the route the client reads (`api.listSteps`), a page of tasks:

```
curl -fsS -H @<(auth) "$DISPATCH_URL/api/v2/issues/<KEY>/step-tasks?limit=200" | jq '.items[0].steps[0]'
```

`step-with-report.json` is no longer kept: it predates `start_commit`, `end_commit` and `fix_check`, which the head's document requires of every run.
It is replaced by `reportedStepRun` of `web/src/__tests__/fake-answers/steps.ts`, a typed builder of one run of `GET /api/v2/issues/{key}/step-tasks`, whose default value is the captured run with those three members added, each `null`, as a server answers a run that recorded no commit and fixed no check.
It is not captured again because production serves no `ACME-1` (the name is this file's rewrite of a deployment's issue, and the seeded issue `ACME-1` exists only in the harness), and a capture from the end-to-end harness builds the Go server, which the pod's rules send to a builds Job.
