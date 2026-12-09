# Fixtures of the admission-pass load rig

The readers of the admission-pass load rig (`scripts/e2e/admission-pass-load.sh`, `scripts/e2e/docs/admission-pass-load.md`) are tested against these files, each captured from a real system before its reader was written.

Every file names the placeholder project `ACME` in place of the project it was captured from.
The key rule: each distinct issue key of the captured text, in the order of its first appearance in the file, became `ACME-1`, `ACME-2` and so on, and each lower-case form of a key inside a longer name (a claim such as `legion-<project>-<key>-<role>`, a consumer such as `legion-go-<PROJECT>-<kind>`) took the same number.
Every field name, every value's shape and every value that names no issue or project is as captured.
The mapping from a placeholder to its real key is kept nowhere.

## production-lines.jsonl

One line of each of these, from a production daemon's JSON log, at 2026-12-09T15:35:42Z: `intake: a durable consumer is behind its stream`, `idle release: the Envoy listener's newest report is too old…`, `api: handoff completion answered`, and `admission waits for what this issue waits on`.
The log held no `intake: fact stage timing` line, since that daemon's release predates the stage sample.

```sh
kubectl -n legion logs <the pod of app=legion-<project>-daemon> -c legion --since=15m
```

The first line of each kind in that output was taken.

## state-consumers.json

The `consumers` member of the daemon's state route, at 2026-12-09T15:36:02Z:

```sh
curl -s "$LEGION_DAEMON_URL/legion/v1/state" | jq '.consumers'
```

No consumer of that reading carried `unavailable`: the daemon sets it only where JetStream's consumer info or the oldest waiting message could not be read.
`packages/daemon/internal/api/server_test.go` holds that member's shape with `unavailable` set.

## event-mix.json

The mix of one hour of the project's Dispatch issue events, 2026-12-09T14:36:02Z (included) to 15:36:02Z (excluded), by `created_at`, classed by the state route read at 15:36:02Z.
It holds the class shares, the event-type shares, the hour's rate and the event types left out, and no key.

The events were read from the global event log, 1,000 a page, starting from an event id about 7 minutes before the hour (read off a recent issue's `GET /api/v1/issues/<KEY>/events`), until the log's end:

```sh
dispatch api --path '/api/v1/events/log?after=<id>&limit=1000'
```

Each page is a JSON array, oldest first by id, and the next page starts after the last event's `id`.
An event was kept where its `issue_key` names an issue of the project.
Its issue was classed by the state route's reading: `line-root` for a key in `.admission.waiting`, `slot-holder` for one in `.admission.active`, `recorded-other` for any other key of `.issues`; for a key the daemon records not, the issue's own status and labels at the reading's time (`dispatch api --path '/api/v1/issues/<KEY>?as_of=<time>'`) gave `unrecorded-out-of-todo` (any status but `todo`), `unrecorded-todo-unlabelled` (`todo` without the `legion` label) or `new-labelled-root` (`todo` with the label and no parent).
The hour held no `new-labelled-root` event, so that class has no share.
