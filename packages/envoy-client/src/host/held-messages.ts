import { answeredByOlderBuild, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { messageFor } from "../errors";
import { retryPauseMs } from "./record-delivery";

export const HELD_REPORT_AFTER_MS = 10_000;
export const HELD_REPORT_GAP_MS = 3_000;
export const HELD_REPORT_DEADLINE_MS = 20_000;

export interface HeldMessagesOptions {
  readonly sessionID: string;
  readonly dispatch: (
    timeoutMs: number
  ) => Promise<Pick<DispatchClient, "reportHeldMessages"> | undefined>;
  readonly log: (message: string, detail: Readonly<Record<string, unknown>>) => void;
  readonly startTimer?: (run: () => void, delayMs: number) => Timer;
}

export interface HeldMessages {
  holds(message: object): () => void;
  queued(message: object): () => void;
  end(): Promise<void>;
  replaced(): Replaced;
}

interface Replaced {
  readonly mayShowMore: boolean;
  readonly isClearing: boolean;
  readonly settled: Promise<{ readonly mayShowMore: boolean }>;
}

const isRouteGone = (error: unknown): boolean =>
  error instanceof DispatchServiceError &&
  (error.status === 405 || (error.status === 410 && error.code === "API_ROUTE_ENDED"));

export function heldMessagesOfSessions(): (options: HeldMessagesOptions) => HeldMessages {
  const newest = new Map<string, HeldMessages>();
  return (options) => {
    const held = heldMessages(options, newest.get(options.sessionID)?.replaced());
    newest.set(options.sessionID, held);
    return held;
  };
}

export function heldMessages(
  { sessionID, dispatch, log, startTimer = setTimeout }: HeldMessagesOptions,
  earlier?: Replaced
): HeldMessages {
  const waits = new Map<object, { readonly since: number; holders: number }>();
  const queue = new Set<object>();
  let isShown = false;
  let dispatchHas: number | undefined;
  let mayShowMore = earlier?.mayShowMore ?? false;
  let sending: Promise<void> | undefined;
  let asked: number | undefined;
  let sentAt = Number.NEGATIVE_INFINITY;
  let retryAt = Number.NEGATIVE_INFINITY;
  let failures = 0;
  let isQuiet = false;
  let isReplaced = false;
  let ended: ReturnType<typeof Promise.withResolvers<void>> | undefined;
  let timer: Timer | undefined;
  let behind = earlier?.settled.then((last) => {
    behind = undefined;
    mayShowMore &&= last.mayShowMore;
    report();
  });

  const ask = async (count: number): Promise<boolean> => {
    const client = await dispatch(HELD_REPORT_DEADLINE_MS);
    if (client === undefined) return false;
    await client.reportHeldMessages(sessionID, count, "record_unsaved");
    return true;
  };
  const wakeAt = (at: number): void => {
    timer = startTimer(report, Math.max(0, at - Date.now()));
    timer.unref?.();
  };
  const answered = (count: number, isAsked: boolean): void => {
    sending = undefined;
    if (isAsked) {
      dispatchHas = count;
      if (count === 0) mayShowMore = false;
      failures = 0;
      retryAt = Number.NEGATIVE_INFINITY;
    } else isQuiet = true;
    report();
  };
  const refused = (error: unknown, isLastClear: boolean): void => {
    sending = undefined;
    const isForbidden = error instanceof DispatchServiceError && error.status === 403;
    isQuiet = isForbidden || answeredByOlderBuild(error) || isRouteGone(error);
    if (isForbidden && ended === undefined) {
      log("envoy: Dispatch refused this session's report of the messages it holds", {
        error: messageFor(error),
        sessionID,
      });
    }
    if (isLastClear) ended?.resolve();
    if (ended === undefined || isLastClear) {
      retryAt = Date.now() + retryPauseMs(failures, HELD_REPORT_GAP_MS);
      failures += 1;
    }
    dispatchHas = undefined;
    report();
  };
  function report(): void {
    clearTimeout(timer);
    timer = undefined;
    if (isReplaced || isQuiet || (ended !== undefined && !mayShowMore)) {
      ended?.resolve();
      return;
    }
    if (sending !== undefined) return;
    const now = Date.now();
    const since = waits.values().next().value?.since;
    isShown = since !== undefined && (isShown || now - since >= HELD_REPORT_AFTER_MS);
    const order = [...queue];
    const first = order.findIndex((message) => waits.has(message));
    const held = first === -1 ? waits : new Set([...waits.keys(), ...order.slice(first)]);
    const count = isShown && ended === undefined ? held.size : 0;
    if (count === dispatchHas) {
      if (since !== undefined && !isShown) wakeAt(since + HELD_REPORT_AFTER_MS);
      return;
    }
    if (behind !== undefined && (count > 0 || !earlier?.isClearing)) return;
    const at = Math.max(sentAt + HELD_REPORT_GAP_MS, retryAt);
    if (at > now) {
      wakeAt(at);
      return;
    }
    sentAt = now;
    asked = count;
    if (count > 0) mayShowMore = true;
    const isLastClear = ended !== undefined;
    sending = ask(count).then(
      (isAsked) => answered(count, isAsked),
      (error) => refused(error, isLastClear)
    );
  }

  report();
  return {
    holds(message) {
      const wait = waits.get(message) ?? { holders: 0, since: Date.now() };
      wait.holders += 1;
      if (wait.holders === 1) {
        waits.set(message, wait);
        report();
      }
      let isHolding = true;
      return () => {
        if (!isHolding || waits.get(message) !== wait) return;
        isHolding = false;
        wait.holders -= 1;
        if (wait.holders > 0) return;
        waits.delete(message);
        report();
      };
    },
    queued(message) {
      if (queue.has(message)) return () => undefined;
      queue.add(message);
      report();
      return () => {
        if (queue.delete(message)) report();
      };
    },
    end() {
      if (ended !== undefined) return ended.promise;
      ended = Promise.withResolvers<void>();
      waits.clear();
      queue.clear();
      sentAt = Number.NEGATIVE_INFINITY;
      retryAt = Number.NEGATIVE_INFINITY;
      failures = 0;
      report();
      return ended.promise;
    },
    replaced() {
      isReplaced = true;
      report();
      const isClearing =
        mayShowMore && (behind === undefined ? asked === 0 : earlier?.isClearing === true);
      return {
        mayShowMore,
        isClearing,
        settled: Promise.all([sending, behind]).then(() => ({ mayShowMore })),
      };
    },
  };
}
