// The timings of Envoy session registration, declared here once and read by every language that
// holds one of them: the pi-envoy plugin that refreshes a pane's listener registration, the
// envoy-client transport that makes the call, the Go listener that judges a session live by its
// last registration, and the daemon that times the copies of a notice that listener could not
// forward.
//
// The refresh numbers are one arrangement, not independent settings: three refresh intervals plus
// one whole listener call (`THIRD_REFRESH_DONE_MS`, below, computed from them) must fall strictly
// short of SESSION_LIVE_WINDOW_MS, which `src/envoy-session.test.ts` holds. A session that stops
// reading live unless it is refreshed is refreshed at under a third of its live window, so two
// whole refreshes may fail and the third still saves it; and that third refresh must COMPLETE, not
// merely be posted, before the window closes. At equality it has not yet paid for its round trip,
// and `setInterval` only ever fires late, so equality really buys one failed refresh, not two.
//
// SESSION_GONE_HORIZON_MS is outside that arrangement: no refresh number is derived from it, and
// ENVOY_SESSION_GONE_HORIZON overrides it. It is the listener's default gone horizon, which
// Dispatch also reads as its write-receipt deadline when its boot names no horizon.
//
// The file also holds the words that open the listener's answer to a request its message bus did
// not answer, which the listener writes and envoy-client reads.

/**
 * The interval at which an Oh My Pi pane's pi-envoy plugin refreshes its Envoy listener
 * registration. The Envoy listener reads a session as unresponsive `SESSION_LIVE_WINDOW_MS` after
 * its last registration, so this interval is set for three of them plus one whole call's budget to
 * fall strictly short of that window: two whole refreshes may fail and the third still completes
 * before the session stops reading live. Generated into Go as `contracts.SessionHeartbeat` so the
 * pane's refresh and the listener's live window are one arrangement rather than two numbers that
 * drift apart.
 */
export const SESSION_HEARTBEAT_MS = 90_000;

/**
 * How long a session's last registration keeps it live to the Envoy listener: `session.LiveWindow`
 * (`packages/envoy/internal/session/state.go`), the window every reader of the session registry
 * judges a record's age against. Past it the session reads unresponsive to every list, lookup and
 * send that asks for live sessions alone. Generated into Go as `contracts.SessionLiveWindow` so
 * the window the listener judges a registration by and the window the heartbeat interval is
 * derived from are one number.
 */
export const SESSION_LIVE_WINDOW_MS = 300_000;

/**
 * How long past its last registration a session's record still stands for a session that is
 * unresponsive, not dead: `session.GoneHorizon` (`packages/envoy/internal/session/state.go`), the
 * default of `ENVOY_SESSION_GONE_HORIZON`. Only past it is the session gone. Generated into Go as
 * `contracts.SessionGoneHorizon` so the listener's default and the write-receipt deadline Dispatch
 * falls back to when its boot names no horizon are one number.
 */
export const SESSION_GONE_HORIZON_MS = 3_600_000;

/**
 * The claim-staleness duration the Legion daemon reads through `sessiontiming.ClaimStale` for
 * `noticeReholdDelays` (`packages/daemon/internal/daemon`), which times the last copy of a notice
 * the listener could not forward. It allows three missed heartbeats at `SESSION_HEARTBEAT_MS`.
 * No role resolution weighs it: a holder is judged by how long ago its registration was written,
 * using the registry's live/gone windows. A session route's own write weighs no claim's freshness,
 * since the route follows whichever process heartbeated last. Generated into Go as
 * `contracts.SessionClaimStale`.
 */
export const SESSION_CLAIM_STALE_MS = 300_000;

/**
 * How long one attempt of an envoy-client call waits for the listener's answer before it is
 * abandoned and, if attempts remain, retried. Generated into Go as `contracts.ListenerCallTimeout`
 * so the budget a whole call is allowed and the live window a refresh must complete inside are
 * weighed against the same attempt cost.
 */
export const LISTENER_CALL_TIMEOUT_MS = 5_000;

/**
 * The longest wait between one envoy-client attempt and the next: the client draws each wait
 * uniformly from half of it to all of it, so sessions whose calls fail together spread their next
 * attempts over that window. The wait gives a listener restarting under the same address time to
 * be listening again, and the longest one still leaves the whole call inside its caller's budget.
 * Generated into Go as `contracts.ListenerCallRetryDelay` so the most a whole call costs is
 * computed from one number on both sides.
 */
export const LISTENER_CALL_RETRY_DELAY_MS = 250;

/**
 * How many attempts one envoy-client call makes, unless the caller turns retrying off, in which
 * case it makes one. Generated into Go as `contracts.ListenerCallAttempts` so a whole call's cost
 * - attempts * `LISTENER_CALL_TIMEOUT_MS` plus the delays between them - is the same number
 * wherever it is checked against `SESSION_LIVE_WINDOW_MS`.
 */
export const LISTENER_CALL_ATTEMPTS = 2;

/**
 * The most one whole envoy-client call to the listener takes: each attempt's
 * `LISTENER_CALL_TIMEOUT_MS` and the `LISTENER_CALL_RETRY_DELAY_MS` between two of them.
 */
export const LISTENER_CALL_BUDGET_MS =
  LISTENER_CALL_ATTEMPTS * LISTENER_CALL_TIMEOUT_MS +
  (LISTENER_CALL_ATTEMPTS - 1) * LISTENER_CALL_RETRY_DELAY_MS;

/**
 * The latest a session's third refresh completes after its last registration: three
 * `SESSION_HEARTBEAT_MS` and one whole call. It falls strictly short of `SESSION_LIVE_WINDOW_MS`,
 * so two whole refreshes may fail and the third still keeps the session live.
 */
export const THIRD_REFRESH_DONE_MS = 3 * SESSION_HEARTBEAT_MS + LISTENER_CALL_BUDGET_MS;

/**
 * The words that open the error of every 503 the Envoy listener answers when its message bus did
 * not answer a request: `{"error":"envoy: the message bus did not answer: <reason>"}` with
 * `Retry-After: 1` (`writeBusUnavailable`, `packages/envoy/cmd/listener/api.go`). The reason names
 * the call the bus did not answer. envoy-client's `isBusUnanswered` reads this prefix to tell that
 * answer from the starting gate's 503 and from every other failure, and the pi-envoy and
 * claude-envoy warnings for that outage are given only where it reads true. Generated into Go as
 * `contracts.BusUnansweredPrefix`, which is the listener's `busUnansweredPrefix`, so the listener
 * writes and a client reads one literal.
 */
export const BUS_UNANSWERED_PREFIX = "envoy: the message bus did not answer";
