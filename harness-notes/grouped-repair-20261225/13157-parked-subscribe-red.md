# Parked-subscribe cancellation red run (parent, stage-one control for #13157)

Command (shared build lock, worktree /legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy):

    bun test --timeout 50000 extensions/registration-retry.test.ts \
      --test-name-pattern 'a role-topic claim cancelled while its registration waits'

Result: 1 pass, 2 fail, 111 filtered out, 6 expect() calls, 1182 ms (bun test v1.4.4).

| Row | cancel | expected | received |
|---|---|---|---|
| named unsubscribe | topics: [notifications.slack.*.C0ALERTS.message] | carried false, followed false, shown 0 | carried true, followed true, shown 1 |
| omitted-topic unsubscribe | {} | carried false, followed false, shown 0 | carried true, followed true, shown 1 |
| no cancellation (control) | undefined | carried true, followed true, shown 1 | pass |

Failure site: extensions/registration-retry.test.ts:2999 (`toEqual`).

The two cancelled rows resurrect the role topic when the parked registration is later accepted:
its registration is carried on reconnect, the topic is followed again, and a frame of it is shown.
The uncancelled control keeps all three true, so the row pair isolates cancellation, not registration replay.
