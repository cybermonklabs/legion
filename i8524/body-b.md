**Outcome:** the Legion daemon reads a session and stops one at Envoy's read service, over its own NATS connection, so neither call depends on the listener's routes.

**Why:** the listener's session routes are to be deleted. INFRA-8524 names both calls. 

**Waits for** #22472, which adds the two calls to the read service and gives the daemon's NATS login the right to ask them, and for #22269, whose record of a refused login it shares. Until both are on `main`, this branch holds their commits too, and it stays a draft. **Only its last commit is this change.**

**Change:**

- The daemon asks the read service whether a session is still registered, and sends it the clean stop of a role whose process is gone.
- It asks the listener only for a session that the read service does not serve: no service listens, the service does not hold the session, or the daemon's login may not ask it. The listener's answer then decides alone, so while no replica of the service listens, a session that only the service holds reads as one with no registration. It asks the service first each time. Only a refusal of the login is remembered, for that login and for at most 15 minutes.
- A session counts as gone only where the read service says that it knows of a missing one. Silence, or a service that cannot read its store, decides nothing.
- A stop names one process, the revision of the daemon's own read, and the time at which the process ended. A process that registered later stays. Where another write came in between, the daemon reads again and stops at the new revision.
- The read and the stop together have 5 seconds, as before. After that the daemon asks nobody again, and the session ends by itself once its heartbeats stop.

**Proven by:** the tests below, in build Jobs at `f2b58ad1d0ae`. `notify_test`, the Gazelle check and the changelog check passed (`builds/legion-rt-f2pdw`). Of the daemon's whole suite, 157 of 159 targets passed (`builds/legion-rt-cxjvk`). The two red tests, `TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect` and `TestNoDaemonHearsAReportOfAFailedRoleMessage`, come from #22269 and pass once #22220 is in.

- `TestTheDaemonAsksTheListenerOnlyForASessionThatTheReadServiceDoesNotServe`: both callers in the daemon, with the service and with the listener.
- `TestOnlyASessionThatTheReadServiceDoesNotServeGoesToTheListener`: each case that goes to the listener, and the cases that do not.
- `TestTheReadServiceIsAskedAnewOnceItCanAnswer`: a service that starts to listen while the daemon runs, and a login that gets the right, with its next login or after the 15 minutes.
- `TestASessionIsGoneOnlyWhereTheReadServiceKnowsIt`: what counts as gone.
- `TestAStopEndsTheProcessesThatTheReadNamed` and `TestAStopWithoutADecisionEndsWithItsTime`: the stop, and its end.

Four faults in `session_service.go` each turn their test red:

| Fault | Red test |
| --- | --- |
| Silence sends the daemon to the listener | `TestOnlyASessionThatTheReadServiceDoesNotServeGoesToTheListener`, `TestAStopWithoutADecisionEndsWithItsTime` |
| A missing session counts as gone although the service does not know it | `TestASessionIsGoneOnlyWhereTheReadServiceKnowsIt` |
| A process that registered after the end is stopped too | `TestAStopEndsTheProcessesThatTheReadNamed` |
| A refusal from before the request counts as a new one | `TestTheReadServiceIsAskedAnewOnceItCanAnswer` |

**Not proven:** the tests answer with the message forms of #22472 from a stand-in for the read service, on a real NATS server. No run joins this daemon with a running read service, and none was made against a production hub.

## Contract change census

The message forms are those of #22472 (`packages/envoy/listenerwire/native/daemon_session.go`), and this change adds none. What changes is whom the daemon asks.

| Producer or reader | What it needs |
| --- | --- |
| The clean stop (`cleanSessionStop` in `packages/daemon/internal/daemon/daemon_sessions.go`) | This change |
| The check of a notice's session (`readNoticeSession` in `packages/daemon/internal/daemon/outbox.go`) | This change |
| The read service (`packages/envoy/internal/catchup/daemon_session.go`) | Nothing here. #22472 adds it. |
| The listener's `GET` and `DELETE /v1/sessions/<id>` | Nothing. They stay as the fallback until they are deleted. A `404` from then on reads as "no registration", as today. |

Searches: `ReadSessionRegistration`, `readNoticeSession`, `SessionGone`, `cleanSessionStop` and `/v1/sessions` in `packages/daemon` and `scripts/e2e`.

**Order of the rollout:** any, once it is merged. Until the read service answers these calls and the login may ask them, the daemon uses the listener's routes as it does today. Only a login of named projects (`daemon/-/-`) gets that right. A daemon with another login keeps to the listener's routes.
