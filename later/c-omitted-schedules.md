# C table omissions resolved

`startup/waiting-mail` and `follows/access-changed-role-moved` are selected in both store lists because repair 3 changed their driver paths.
`handled/side-question` and `handled/shell-command` were already selected in both held lists.

The additional distinct behaviors are also selected, rather than silently excluded:

- `handled/outage-line`: outage notices neither create handled records nor start model requests, and messages still arrive after recovery.
- `follows/listener-only-topic`: the restarted host retains topics registered by an older listener-side path.
- `follows/access-changed`: changing access while retaining the same role does not lose the session's follows or owed mail.
- `event-restore/database-restore`: restored Dispatch events do not reuse the old source identity; the schedule contains its own deliberate sequence-reset control.

The aliases `conformance/store-unavailable` and `conformance/effect-before-record` are not additional rows: their same implementation paths already run as `outage/before-admission` and `handled/effect-before-record` on held products.
These selections are not evidence of a pass.

The implementer's 118-row proposal predates these additions and the new regression fixtures.
Its all-RUN proposal is not the tester's approved per-check run/carry decision.
That decision must use the actual final candidate diff, the qualifying prior pass and the current check words.
