import { performance } from "node:perf_hooks";

import {
  type Bounded,
  type BusySettle,
  field,
  HANG_PROBE_MS,
  judgeSettle,
  type RunStop,
  type SettleAtBound,
  type SettleProbe,
  withinBound,
  withinDeadline,
} from "./bounds";
import type { TabAnswer } from "./reads";
import type { SettleTime } from "./window";

/** The first line of a failure, for the judgment that names it. */
export function failureLine(error: unknown): string {
  return (error instanceof Error ? error.message : String(error)).split("\n", 1)[0] ?? "";
}

/** The full failure, including its stack where it has one, for diagnostics. */
export function failureText(error: unknown): string {
  return error instanceof Error ? (error.stack ?? error.message) : String(error);
}

/** An answer's status, and its body's `code` where it names one: `503 EVENT_HEAD_UNAVAILABLE`. */
function answerStatus(answer: TabAnswer): string {
  const code = field(answer.body, "code");
  return `${answer.status}${typeof code === "string" ? ` ${code}` : ""}`;
}

/** The wait between two reads answered 503 `EVENT_HEAD_UNAVAILABLE`: the app's own first wait
 *  before it asks again (`queryRetryDelay`, `web/src/api/query-client.ts`). The refusal comes back
 *  at once, and asking again at once would load the server the measure is timing. */
export const HEAD_UNAVAILABLE_PAUSE_MS = 500;

function pauseFor(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/** What `readUntilHeadAvailable` came to: an answer, or none, with the bound of the read that had
 *  none, or null where no time was left for a first read. */
type UntilHeadAvailable =
  | { readonly answered: true; readonly answer: TabAnswer }
  | { readonly answered: false; readonly boundMs: number | null };

/** Reads with `read` until an answer other than 503 `EVENT_HEAD_UNAVAILABLE`, which the server
 *  answers while no event id is proven final and which ends on its own
 *  (`packages/envoy/internal/dispatch/routes/router.go`), or until `deadline`. Each read waits at
 *  most `maxPerCallMs` and the time left, and `starting` hears each read start; between two
 *  unavailable answers it waits `HEAD_UNAVAILABLE_PAUSE_MS`, or the time left where less. A read
 *  with no answer, or no time left, ends the reads with the last unavailable answer where one
 *  came; a transport failure throws. */
async function readUntilHeadAvailable(
  read: (signal: AbortSignal) => Promise<TabAnswer>,
  deadline: number,
  maxPerCallMs: number,
  starting: () => void,
  now: () => number,
  pause: (ms: number) => Promise<void>
): Promise<UntilHeadAvailable> {
  let lastUnavailable: TabAnswer | null = null;
  for (;;) {
    const remaining = deadline - now();
    if (remaining <= 0) {
      return lastUnavailable === null
        ? { answered: false, boundMs: null }
        : { answer: lastUnavailable, answered: true };
    }
    starting();
    const boundMs = Math.min(maxPerCallMs, remaining);
    const answered = await withinDeadline(boundMs, read);
    if (!answered.settled) {
      return lastUnavailable === null
        ? { answered: false, boundMs }
        : { answer: lastUnavailable, answered: true };
    }
    const answer = answered.value;
    const unavailable =
      answer.status === 503 && field(answer.body, "code") === "EVENT_HEAD_UNAVAILABLE";
    if (!unavailable || now() >= deadline) return { answer, answered: true };
    lastUnavailable = answer;
    await pause(Math.max(0, Math.min(HEAD_UNAVAILABLE_PAUSE_MS, deadline - now())));
  }
}

/** Reads the event head before a window opens, retrying only an unavailable head until the
 *  deadline. An expired or unanswered read refuses the window; a transport failure still throws. */
export async function readEventHead(
  read: (signal: AbortSignal) => Promise<TabAnswer>,
  deadline: number,
  maxPerCallMs: number,
  waitBoundMs: number,
  doing: (what: string) => void,
  now: () => number = Date.now,
  pause: (ms: number) => Promise<void> = pauseFor
): Promise<bigint | string> {
  const headRead = await readUntilHeadAvailable(
    read,
    deadline,
    maxPerCallMs,
    () => doing("reading the event head before a window"),
    now,
    pause
  );
  if (!headRead.answered) {
    return headRead.boundMs === null
      ? `the head could not be read before the open: GET /auth/whoami had no time left in the open's ${waitBoundMs / 1000} s`
      : `the head could not be read before the open: GET /auth/whoami had no answer in ${headRead.boundMs / 1000} s`;
  }
  const { answer } = headRead;
  const head = field(answer.body, "event_head");
  if (answer.status === 200 && typeof head === "string" && /^\d+$/u.test(head)) {
    return BigInt(head);
  }
  return `the head could not be read before the open: GET /auth/whoami answered ${answerStatus(answer)}`;
}

/** The server's answer to the shown read `path`, which `read` asks as the tab asks it, within `ms`
 *  in all: asked again while it is 503 `EVENT_HEAD_UNAVAILABLE` (`readUntilHeadAvailable`). An
 *  answer of 500 or more, one still unavailable at the end among them, says nothing of what a
 *  window changed, so it throws, as no answer in `ms` does, and the window that reads it is
 *  UNKNOWN rather than changed. An answer below 500, a refusal such as 403 or 404 among them, is
 *  the read's answer. */
export async function readShownAnswer(
  path: string,
  read: (signal: AbortSignal) => Promise<TabAnswer>,
  ms: number,
  now: () => number = Date.now,
  pause: (ms: number) => Promise<void> = pauseFor
): Promise<TabAnswer> {
  const shown = await readUntilHeadAvailable(read, now() + ms, ms, () => undefined, now, pause);
  if (!shown.answered) {
    throw new Error(`${path}: the server read had no answer in ${ms / 1000} s`);
  }
  if (shown.answer.status >= 500) {
    throw new Error(`${path}: the server read answered ${answerStatus(shown.answer)}`);
  }
  return shown.answer;
}

/** One cleanup operation of the run, with no individual page attributed. */
export interface CleanupCall {
  readonly what: string;
  readonly close: () => Promise<unknown>;
}

/** The row's cleanup calls, in the order `completeMeasuredRun` attempts them. The wait for the
 *  sizes of the requests the tabs ended comes first, while their context is still open: a size
 *  that answers after a stop is still that request's (`requestRecorder`). A run that measured to
 *  the end then closes the list captures before the tabs' context; a run that stopped closes the
 *  context first. The observer closes last. */
export function cleanupCalls(
  stopped: boolean,
  calls: {
    readonly sizes: CleanupCall;
    readonly captures: CleanupCall;
    readonly context: CleanupCall;
    readonly observer: CleanupCall;
  }
): readonly CleanupCall[] {
  return stopped
    ? [calls.sizes, calls.context, calls.captures, calls.observer]
    : [calls.sizes, calls.captures, calls.context, calls.observer];
}

/** The row's measured calls and the finalization that must run even when one of them fails. */
interface MeasuredRun {
  readonly measure: () => Promise<void>;
  readonly at: () => Omit<RunStop, "error">;
  readonly stopped: (stop: RunStop) => void;
  readonly prepareCleanup: () => void;
  readonly cleanup: () => readonly CleanupCall[];
  readonly cleanupMs: number;
  readonly finalize: () => Promise<void>;
  readonly diagnose: (line: string) => void;
}

/** Stops at the first measurement or cleanup failure, then attempts each remaining close once on
 *  its own bound. Report writing is outside the catch: a filesystem failure must still throw. */
export async function completeMeasuredRun(run: MeasuredRun): Promise<void> {
  let stopped = false;
  const recordStop = (error: unknown, at: Omit<RunStop, "error">) => {
    stopped = true;
    const stop: RunStop = {
      ...at,
      ...(error instanceof BusySettleError ? { busy: error.busy } : {}),
      error: failureLine(error),
    };
    run.stopped(stop);
    run.diagnose(`the run stopped at ${stop.where} during ${stop.what}:\n${failureText(error)}`);
  };
  try {
    await run.measure();
  } catch (error) {
    recordStop(error, run.at());
  }
  try {
    run.prepareCleanup();
  } catch (error) {
    if (!stopped) recordStop(error, run.at());
    else run.diagnose(`preparing cleanup: ${failureText(error)}`);
  }
  for (const call of run.cleanup()) {
    try {
      if (!(await withinBound(call.close(), run.cleanupMs)).settled) {
        throw new Error(
          `${call.what}: the close had no answer in ${run.cleanupMs / 1000} s; it is not awaited again`
        );
      }
    } catch (error) {
      if (!stopped) recordStop(error, { ...run.at(), page: null, what: call.what });
      else {
        run.diagnose(`${call.what}: ${failureText(error)}`);
      }
    }
  }
  await run.finalize();
}

/** A settle's start readings and target, captured before its clock call. */
export type SettleCall = Pick<SettleAtBound, "where" | "targetMs" | "starts">;

/** The pages lost as hung and, for a settle, the open tabs' probe readings. */
export interface TabProbeResult {
  readonly closed: number;
  readonly probes: readonly SettleProbe[];
}

/** A busy settle is a measured breach, not an unattributed call failure. */
export class BusySettleError extends Error {
  readonly busy: BusySettle;

  constructor(busy: BusySettle, why: string) {
    super(why);
    this.name = "BusySettleError";
    this.busy = busy;
  }
}

/** Waits on the original call, never repeating it. Once the bound passes, only an unanswered
 *  page probe loses a tab. Responsive probes with no call answer stop the run. At a settle's
 *  bound, its probe readings alone decide that stop, whatever the call does during the probe: a
 *  busy settle is a breach and any other settle an UNKNOWN. Once a bound's probe has closed a tab,
 *  the settle is never busy at a later bound, whatever the open tabs read there: a tab did not
 *  answer its probe, so the settle stops as an UNKNOWN. Every other call that answers during the
 *  probe goes on.
 *
 *  `waited` hears once how the wait ended (`SettleTime`), timed on the clock and from the start
 *  that the bound's own `waitedMs` reads: to the call's answer where the wait ends on it, read as
 *  the answer comes, so a call that answers during a probe and goes on is timed to its answer and
 *  not to the probe's end; or, where the bound stops the wait, whatever the call did during the
 *  probe, to that bound, the time a settle's judgment reads. */
export async function boundedTabCall<T>(
  what: string,
  call: Promise<T>,
  ms: number,
  loseHung: (what: string, settle?: Omit<SettleAtBound, "probes">) => Promise<TabProbeResult>,
  settle?: SettleCall,
  waited?: (wait: SettleTime) => void
): Promise<T> {
  const startedAtMs = performance.now();
  let answeredAtMs: number | undefined;
  const answered = () => {
    answeredAtMs = performance.now();
  };
  // Registered before any wait on the call, so it reads the answer's time first.
  void call.then(answered, answered);
  const end = (ended: SettleTime["ended"], atMs: number) =>
    waited?.({ ended, waitedMs: atMs - startedAtMs, what });
  /** The call's answer within `bound`, or nothing where the bound passes first; an answer, its
   *  value or its failure, ends the wait. */
  const waitOn = async (bound: number): Promise<Bounded<T>> => {
    let waitedOn: Bounded<T>;
    try {
      waitedOn = await withinBound(call, bound);
    } catch (error) {
      end("failed", answeredAtMs ?? performance.now());
      throw error;
    }
    if (waitedOn.settled) end("returned", answeredAtMs ?? performance.now());
    return waitedOn;
  };
  let closedATab = false;
  for (;;) {
    const waitedOn = await waitOn(ms);
    if (waitedOn.settled) return waitedOn.value;
    const boundAtMs = performance.now();
    const atBound =
      settle === undefined
        ? undefined
        : { ...settle, boundMs: ms, waitedMs: boundAtMs - startedAtMs, what };
    const probed = await loseHung(what, atBound);
    if (probed.closed > 0) {
      closedATab = true;
      continue;
    }
    const never = `${what}: no answer in ${ms / 1000} s, and every tab the context holds open answered a probe in ${HANG_PROBE_MS / 1000} s`;
    if (atBound !== undefined) {
      end("unanswered", boundAtMs);
      if (closedATab) {
        const { readings } = judgeSettle({ ...atBound, probes: probed.probes });
        throw new Error(
          `${never}; not a busy settle: a tab did not answer the probe at an earlier bound; ${readings}`
        );
      }
      const judged = judgeSettle({ ...atBound, probes: probed.probes });
      if (judged.busy) throw new BusySettleError(judged.settle, judged.why);
      throw new Error(`${never}; ${judged.why}`);
    }
    const late = await waitOn(0);
    if (late.settled) return late.value;
    end("unanswered", boundAtMs);
    throw new Error(never);
  }
}

/** The bound each lifecycle call of the sign-in step waits on, one call at a time and never the
 *  whole step, and the step's own lines: `doing` names the operation whose failure would leave
 *  sign-in UNKNOWN, and `diagnose` prints a failure that decides nothing. */
export interface LifecycleBounds {
  readonly ms: number;
  readonly doing: (what: string) => void;
  readonly diagnose: (line: string) => void;
}

/** What a lifecycle call whose bound passed fails with. */
function unanswered(ms: number): Error {
  return new Error(`no answer in ${ms / 1000} s; it is not awaited again`);
}

/** Runs `call`, the step's operation `what`, waiting at most `bounds.ms` for it: its value, its
 *  error, or, where the bound passes first, an error that says so. The call is not repeated. */
export async function boundedStep<T>(
  bounds: LifecycleBounds,
  what: string,
  call: () => Promise<T>
): Promise<T> {
  bounds.doing(what);
  const answered = await withinBound(call(), bounds.ms);
  if (!answered.settled) throw unanswered(bounds.ms);
  return answered.value;
}

/** A resource of the sign-in step's own, such as a browser context, by the name its open and its
 *  close are given. */
export interface OwnedResource<R> {
  readonly what: string;
  readonly open: () => Promise<R>;
  readonly close: (resource: R) => Promise<unknown>;
}

/** Opens `resource`, runs `use` on it and closes it, the open and the close each on a bound of its
 *  own (`bounds.ms`). The first failure is the one thrown, and `doing` still names its operation:
 *  a close that fails after the use failed is diagnosed apart and names nothing. A close that fails
 *  after a use that succeeded fails the step as the close. A resource whose open answers only after
 *  its bound passed is held by no caller, so it is closed as it opens. */
export async function inOwnResource<R, T>(
  bounds: LifecycleBounds,
  resource: OwnedResource<R>,
  use: (held: R) => Promise<T>
): Promise<T> {
  bounds.doing(`opening ${resource.what}`);
  const opening = resource.open();
  const opened = await withinBound(opening, bounds.ms);
  if (!opened.settled) {
    void opening.then(
      async (late) => {
        try {
          const closed = await withinBound(resource.close(late), bounds.ms);
          if (!closed.settled) throw unanswered(bounds.ms);
        } catch (error) {
          bounds.diagnose(
            `closing ${resource.what}, which opened after its bound: ${failureText(error)}`
          );
        }
      },
      () => undefined
    );
    throw unanswered(bounds.ms);
  }
  const held = opened.value;
  let used: { readonly value: T } | { readonly failure: unknown };
  try {
    used = { value: await use(held) };
  } catch (failure) {
    used = { failure };
  }
  if ("value" in used) bounds.doing(`closing ${resource.what}`);
  try {
    const closed = await withinBound(resource.close(held), bounds.ms);
    if (!closed.settled) throw unanswered(bounds.ms);
  } catch (error) {
    if ("value" in used) throw error;
    bounds.diagnose(`closing ${resource.what} after the step failed: ${failureText(error)}`);
  }
  if ("failure" in used) throw used.failure;
  return used.value;
}
