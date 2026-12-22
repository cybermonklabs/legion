# Fixtures of the admission-pass load rig

The admission-pass load rig (`scripts/e2e/admission-pass-load.sh`, `scripts/e2e/docs/admission-pass-load.md`) reads `event-mix.json`, captured from a real system.

The rig runs as project `ACME`.
The rig's board stand-in stores each Dispatch event its driver publishes under the next global id, and the event's envelope names it `dispatch-<id>`, the id the daemon reads the event back by before it applies it.
The board answers that read-back inside the driver's process, so no run of the rig measures Dispatch's API time for it; the daemon takes that read before the fact's transaction, outside the fact lock.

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
