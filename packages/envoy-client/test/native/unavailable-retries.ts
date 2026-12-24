import {
  type CatchupCatchupAnswer,
  type CatchupInheritedAnswer,
  type CatchupTailAnswer,
  decodeCatchup,
} from "@legion/contracts/envoy-native";
import type { CatchupService } from "./catchup-service";
import type { NativeSessionUser } from "./cluster";
import type { DrivenClock } from "./driven-clock";

/**
 * The catch-up service answers a context's tail check, catch-up read or inherited read
 * `unavailable` with a one-second retry whenever it cannot serve it yet: a read meets the
 * context's subject of the work queue still held by the read before it, which the replica that ran
 * it acknowledges only once its answer is published, and a tail check meets a context whose state
 * the service cannot yet tell. A session waits out that retry on its driven clock, which only its
 * row moves, so any wait of the row on that session would stall until the row's guard. Each
 * session a row starts on the service is registered here (`sessionOptions`), and while it runs its
 * clock is moved past each such retry, once a timer of the retry's interval is on it. The service
 * records a context's requests, not a session's, so one session's refused request moves the clock
 * of each session of that context, and the move fires every timer due within it, a host retry of
 * the same interval among them. A row that tests a retry's own timing, or whose clock must stay
 * put while another session of its context runs, makes the retries of its clock its own
 * (`rowDrivesRetries`) and moves the clock itself.
 */

/** The verbs of a context's requests the service answers `unavailable` with an interval. */
const RETRIED_VERBS = ["tail", "catchup", "inherited"] as const;

/** How often the registered sessions are looked at, in real time. */
const PACE_MS = 25;

/** A session on the service: its context, its clock, how many requests of each verb its context
 *  had sent before it started, the requests whose retry it was moved past, and whether its clock
 *  has held a timer yet. */
interface Served {
  readonly service: CatchupService;
  readonly user: NativeSessionUser;
  readonly clock: DrivenClock;
  readonly before: ReadonlyMap<string, number>;
  readonly moved: Set<string>;
  timed: boolean;
}

const served: Served[] = [];
const rowDriven = new WeakSet<DrivenClock>();
let pacer: ReturnType<typeof setInterval> | undefined;

/** The `unavailable` refusal that `answer`, the answer to a request of `verb`, is: the request id
 *  it names and its interval; undefined for any other answer, a Services error's empty body
 *  included. An inherited read's body names its id in a member of its own, so the answer is where
 *  every verb names it alike. */
export function unavailableRefusal(
  verb: (typeof RETRIED_VERBS)[number],
  answer: string
): { readonly requestId: string; readonly retryMs: number } | undefined {
  let decoded: CatchupTailAnswer | CatchupCatchupAnswer | CatchupInheritedAnswer;
  try {
    decoded =
      verb === "tail"
        ? decodeCatchup("CatchupTailAnswer", answer)
        : verb === "catchup"
          ? decodeCatchup("CatchupCatchupAnswer", answer)
          : decodeCatchup("CatchupInheritedAnswer", answer);
  } catch {
    return undefined;
  }
  if (!("refusal" in decoded) || decoded.refusal.code !== "unavailable") return undefined;
  const retryMs = decoded.refusal.retry_after_ms;
  return retryMs === undefined ? undefined : { requestId: decoded.request_id, retryMs };
}

/** Moves `session`'s clock past the retry of each verb whose latest request the service answered
 *  `unavailable`, where a timer of that interval is on the clock: no later request of the verb has
 *  gone, so that timer is the retry. */
function moveRetries(session: Served): void {
  for (const verb of RETRIED_VERBS) {
    const requests = session.service.requestsOf(verb, session.user);
    const latest = requests.slice(session.before.get(verb) ?? 0).at(-1);
    const refusal =
      latest?.answer === undefined ? undefined : unavailableRefusal(verb, latest.answer);
    if (refusal === undefined || session.moved.has(refusal.requestId)) continue;
    if (!session.clock.pending().some((timer) => timer.ms === refusal.retryMs)) continue;
    session.moved.add(refusal.requestId);
    session.clock.advance(refusal.retryMs);
  }
}

/** Moves each running session's clock past its retries; a session whose clock held timers and
 *  holds none now has stopped, and is dropped. */
function pace(): void {
  for (const session of [...served]) {
    const timed = session.clock.pending().length > 0;
    if (session.timed && !timed) {
      served.splice(served.indexOf(session), 1);
      continue;
    }
    session.timed ||= timed;
    if (timed && !rowDriven.has(session.clock)) moveRetries(session);
  }
  if (served.length === 0 && pacer !== undefined) {
    clearInterval(pacer);
    pacer = undefined;
  }
}

/** Registers `user`'s session on `service`, about to start on `clock`. */
export function serveRetries(
  service: CatchupService,
  user: NativeSessionUser,
  clock: DrivenClock
): void {
  served.push({
    service,
    user,
    clock,
    before: new Map(RETRIED_VERBS.map((verb) => [verb, service.requestsOf(verb, user).length])),
    moved: new Set(),
    timed: false,
  });
  if (pacer === undefined) {
    pacer = setInterval(pace, PACE_MS);
    pacer.unref();
  }
}

/** Leaves the retries of the sessions on `clock` to the row, which moves the clock itself, until
 *  the row calls the function this returns. */
export function rowDrivesRetries(clock: DrivenClock): () => void {
  rowDriven.add(clock);
  return () => {
    rowDriven.delete(clock);
  };
}
