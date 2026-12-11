import type { Page } from "@playwright/test";

/** The bound each of the three readings of a press of Details is held to, in milliseconds: the
 *  acknowledgment, each opening request's delay from the click, and each answer's rows. */
export const DETAILS_ACK_LIMIT_MS = 200;

/** One animation frame the watch sampled after it was armed: when its callback ran, on the
 *  page's clock, and what that frame drew. */
export interface DetailsFrame {
  readonly at: number;
  /** Details' drawer (`[data-testid="desktop-margin-shell"]`) is shown. */
  readonly open: boolean;
  /** The history in it (`[data-testid="issue-history"]`) reads busy: the place a press's opening
   *  draws until the history mounts. */
  readonly busy: boolean;
  /** The history has drawn an entry, in this frame or an earlier one. */
  readonly historyDrawn: boolean;
}

/** An Event Timing entry, as the page's observer took it. */
export interface DetailsEventEntry {
  readonly duration: number;
  readonly interactionId: number;
  readonly name: string;
  readonly startTime: number;
}

/** A request the page made after the watch was armed, as Resource Timing records it once its
 *  answer has ended: its path and query (the whole address where it is of another origin), what
 *  sent it, when it started and when its answer ended, on the page's clock. */
export interface DetailsResource {
  readonly initiator: string;
  readonly path: string;
  readonly responseEnd: number;
  readonly startTime: number;
}

/** One script a long animation frame ran, as the browser attributes it. */
export interface DetailsLongFrameScript {
  readonly [field: string]: unknown;
  readonly duration: number;
  readonly executionStart: number;
  readonly forcedStyleAndLayoutDuration: number;
  readonly invoker: string;
  readonly invokerType: string;
  readonly sourceCharPosition?: number;
  readonly sourceFunctionName: string;
  readonly sourceURL: string;
  readonly startTime: number;
}

/** A long animation frame (`long-animation-frame`, a frame over 50 ms), with the scripts it ran,
 *  so a task the press waited behind, or one of its own, is named by its source. */
export interface DetailsLongFrame {
  readonly [field: string]: unknown;
  readonly blockingDuration: number;
  readonly duration: number;
  readonly renderStart: number;
  readonly scripts: readonly DetailsLongFrameScript[];
  readonly startTime: number;
  readonly styleAndLayoutStart: number;
}

/** Everything the watch recorded, on the page's own clock (`performance.now()`). */
export interface DetailsRecord {
  readonly armedAt: number;
  /** The first trusted click after the arm: the press. */
  readonly click: { readonly timeStamp: number } | null;
  readonly events: readonly DetailsEventEntry[];
  readonly frames: readonly DetailsFrame[];
  readonly resources: readonly DetailsResource[];
  /** When the content of Details' drawer changed: an element drawn or taken away, or a text. */
  readonly changes: readonly number[];
  /** The long animation frames of the press's window - from the second before the click to the
   *  read - each one that ends after the window starts and starts before it ends; `null` where
   *  the browser records none, or no click came. */
  readonly longFrames: readonly DetailsLongFrame[] | null;
}

/**
 * Watches a press of Details on the new issue page from the moment it is armed: the first trusted
 * click, the Event Timing entries of its interaction, a sample of every animation frame (whether
 * Details is shown, whether its history reads busy, and whether the history has drawn), every
 * request the page makes with its answer's end (Resource Timing), each change of the content of
 * Details' drawer, and the browser's long animation frames with their scripts, buffered, so those
 * of the second before the click count too. `loading` is the history's loading line
 * (`ANSWER_LINES.loading_history`). Nothing is held, delayed or answered for the page: the watch
 * only reads.
 *
 * `acknowledged` waits for the press's Event Timing entries, and `drawn` for a frame in which the
 * history has drawn, each in one evaluation of the page's own, so the row polls nothing in the
 * page while the press is timed. `read` takes the record; `stop` ends every observer and the
 * frame sampling.
 */
export function watchDetailsOpening(page: Page) {
  return page.evaluateHandle(() => {
    for (const type of ["event", "resource"]) {
      if (!PerformanceObserver.supportedEntryTypes.includes(type)) {
        throw new Error(`This reading needs the browser's ${type} timing.`);
      }
    }
    const drawer = document.querySelector<HTMLElement>('[data-testid="desktop-margin-shell"]');
    if (drawer === null) throw new Error("The page draws no Details drawer to watch.");
    const historySelector = '[data-testid="issue-history"]';
    const armedAt = performance.now();
    let click: { timeStamp: number } | undefined;
    const events: DetailsEventEntry[] = [];
    const frames: DetailsFrame[] = [];
    const resources: DetailsResource[] = [];
    const changes: number[] = [];
    // Each pending wait, asked again whenever an entry or a frame arrives.
    const waiters = new Set<() => boolean>();
    const answerWaiters = () => {
      for (const waiter of [...waiters]) if (waiter()) waiters.delete(waiter);
    };
    let stopped = false;
    let frame = 0;
    let historyDrawn = false;
    const listening = new AbortController();
    performance.setResourceTimingBufferSize(10_000);
    window.addEventListener(
      "click",
      (event) => {
        if (!event.isTrusted || click !== undefined) return;
        click = { timeStamp: event.timeStamp };
      },
      { capture: true, signal: listening.signal }
    );
    const takeEvents = (entries: PerformanceEntryList) => {
      for (const entry of entries) {
        const timing = entry as PerformanceEntry & { interactionId: number };
        if (timing.startTime < armedAt - 8) continue;
        events.push({
          duration: timing.duration,
          interactionId: timing.interactionId,
          name: timing.name,
          startTime: timing.startTime,
        });
      }
      answerWaiters();
    };
    const takeResources = (entries: PerformanceEntryList) => {
      for (const entry of entries) {
        const resource = entry as PerformanceResourceTiming;
        if (resource.startTime < armedAt) continue;
        const url = new URL(resource.name);
        resources.push({
          initiator: resource.initiatorType,
          path: url.origin === location.origin ? `${url.pathname}${url.search}` : url.href,
          responseEnd: resource.responseEnd,
          startTime: resource.startTime,
        });
      }
    };
    const eventObserver = new PerformanceObserver((list) => takeEvents(list.getEntries()));
    eventObserver.observe({
      buffered: true,
      durationThreshold: 16,
      type: "event",
    } as PerformanceObserverInit & { durationThreshold: number });
    const resourceObserver = new PerformanceObserver((list) => takeResources(list.getEntries()));
    resourceObserver.observe({ type: "resource" });
    const changed = new MutationObserver(() => changes.push(performance.now()));
    changed.observe(drawer, { characterData: true, childList: true, subtree: true });
    // The browser's long animation frames: the native entries alone, buffered, so a frame of the
    // second before the click is among them, and copied in `read` for the press's window only, so
    // the callback does next to no work on the page it measures.
    type NativeLongFrame = PerformanceEntry & {
      readonly scripts: readonly PerformanceEntry[];
    };
    const longFrames: NativeLongFrame[] = [];
    const longFrameObserver = PerformanceObserver.supportedEntryTypes.includes(
      "long-animation-frame"
    )
      ? new PerformanceObserver((list) => {
          longFrames.push(...(list.getEntries() as NativeLongFrame[]));
        })
      : undefined;
    longFrameObserver?.observe({ buffered: true, type: "long-animation-frame" });
    // One sample per frame reads whether Details is shown and whether its history reads busy.
    // This seeded issue is nonempty: a failure, an empty section or a loading line is no entry.
    const sample = () => {
      if (stopped) return;
      const open = !drawer.hidden;
      const history = drawer.querySelector<HTMLElement>(historySelector);
      const busy = history?.getAttribute("aria-busy") === "true";
      if (!historyDrawn && history !== null) {
        historyDrawn = history.querySelector("[data-history-entry]") !== null;
      }
      frames.push({ at: performance.now(), busy, historyDrawn, open });
      answerWaiters();
      frame = requestAnimationFrame(sample);
    };
    frame = requestAnimationFrame(sample);
    /** Waits until `done` answers true, asked as each entry or frame arrives, or for `timeoutMs`,
     *  and answers whether it did. */
    const waitFor = (done: () => boolean, timeoutMs: number): Promise<boolean> => {
      if (stopped || done()) return Promise.resolve(done());
      const { promise, resolve } = Promise.withResolvers<boolean>();
      let timer = 0;
      const waiter = () => {
        if (!stopped && !done()) return false;
        window.clearTimeout(timer);
        resolve(done());
        return true;
      };
      timer = window.setTimeout(() => {
        waiters.delete(waiter);
        resolve(false);
      }, timeoutMs);
      waiters.add(waiter);
      return promise;
    };
    /** Whether the observer holds an Event Timing entry of the press's click. */
    const clickTimed = () =>
      click !== undefined &&
      events.some(
        (entry) =>
          entry.name === "click" && Math.abs(entry.startTime - (click?.timeStamp ?? 0)) <= 8
      );
    return {
      /** Waits for the press's Event Timing entry, or `timeoutMs`; an interaction under 16 ms
       *  has none. */
      acknowledged(timeoutMs: number): Promise<boolean> {
        takeEvents(eventObserver.takeRecords());
        return waitFor(clickTimed, timeoutMs);
      },
      /** Waits for a frame in which the history has drawn after the press, or `timeoutMs`. */
      drawn(timeoutMs: number): Promise<boolean> {
        return waitFor(() => historyDrawn, timeoutMs);
      },
      read(): DetailsRecord {
        takeEvents(eventObserver.takeRecords());
        takeResources(resourceObserver.takeRecords());
        if (changed.takeRecords().length > 0) changes.push(performance.now());
        if (longFrameObserver !== undefined) {
          longFrames.push(...(longFrameObserver.takeRecords() as NativeLongFrame[]));
        }
        // The press's window: from the second before the click to this read.
        const windowStart = click === undefined ? undefined : click.timeStamp - 1000;
        const windowEnd = performance.now();
        return {
          armedAt,
          changes: [...changes],
          click: click ?? null,
          events: [...events],
          frames: [...frames],
          longFrames:
            longFrameObserver === undefined || windowStart === undefined
              ? null
              : longFrames
                  .filter(
                    (entry) =>
                      entry.startTime + entry.duration >= windowStart &&
                      entry.startTime <= windowEnd
                  )
                  .map((entry) => ({
                    ...entry.toJSON(),
                    scripts: entry.scripts.map((script) => script.toJSON()),
                  })),
          resources: [...resources],
        };
      },
      stop() {
        stopped = true;
        answerWaiters();
        listening.abort();
        eventObserver.disconnect();
        resourceObserver.disconnect();
        changed.disconnect();
        longFrameObserver?.disconnect();
        cancelAnimationFrame(frame);
      },
    };
  });
}

/** One request the press's opening sent, as `judgeDetailsOpening` reads it. */
export interface DetailsRequest {
  readonly path: string;
  readonly sentAt: number;
  readonly answeredAt: number | null;
  /** Whether it is held to the bound: the first request of its path since the press, to a path
   *  the page did not read before the press. */
  readonly judged: boolean;
  /** Why it is not held to the bound, where it is not. */
  readonly passedOver?: "sent before the press" | "sent again since the press";
  /** Diagnostic only: the latest answered request of the opening before this send, or `click`
   *  if none had answered. Chronological proximity does not establish a dependency. */
  readonly after?: string;
  /** Diagnostic only: the gap from `after` to this send, never the request's grading clock. */
  readonly afterDelay?: number;
  /** Its send from the original click, in milliseconds, including dependent requests. */
  readonly delay?: number;
}

/** The rows an answer drew in Details, as `judgeDetailsOpening` reads them. */
export interface DetailsRows {
  readonly path: string;
  readonly answeredAt: number;
  /** The frame that drew them, or `null` where Details drew nothing between the answer and the
   *  next one, so the answer drew nothing of its own. */
  readonly drawnAt: number | null;
  /** From the answer to that frame, in milliseconds. */
  readonly delay: number | null;
}

/** What one press of Details reads: the three readings, and each limit it passed. */
export interface DetailsReading {
  /** From the click's `timeStamp` to the end of the latest Event Timing entry of its interaction,
   *  the next frame painted after the press was handled; "below 16 ms" where the browser records
   *  no entry, which it does for none under 16 ms. */
  readonly acknowledgment: number | "below 16 ms" | null;
  /** The first frame after the click that shows Details open. */
  readonly acknowledgmentFrame: DetailsFrame | null;
  readonly requests: readonly DetailsRequest[];
  /** The rows of each request of the opening that answered. */
  readonly rows: readonly DetailsRows[];
  /** The history's entries, drawn from the latest answer of the history's own reads before them. */
  readonly history: DetailsRows | null;
  readonly errors: readonly string[];
}

/** The reads the history's first entries wait on: the issue's log, its runs and its handoffs, and
 *  its comments, messages and asks where the view had not read them whole. */
const HISTORY_READS = ["events", "steps", "handoffs", "comments", "messages", "asks"];

/** A path of one of `HISTORY_READS`, with or without a query. */
const HISTORY_READ = new RegExp(`^/api/v1/issues/[^/?]+/(${HISTORY_READS.join("|")})(\\?|$)`);

/**
 * Reads `record` against the three limits of a press of Details, `DETAILS_ACK_LIMIT_MS` each:
 *
 * 1. The acknowledgment: from the click to the end of its interaction (`acknowledgment`). The
 *    first frame after the click that shows Details open must show its history busy, and must be
 *    the frame that acknowledged the press or an earlier one.
 * 2. Every request of the opening is sent within the limit of the original click, including
 *    requests that need an earlier answer. A request of the opening is the first since the
 *    click to a path the page did not read before the press (`before`). A request to a path
 *    read before the press, or a second one to a path since the click, is a refetch or a timer's
 *    (the runs' catch-up): it is listed, and not timed. The latest earlier answer and the gap
 *    after it are recorded for diagnosis only; neither resets the click's deadline.
 * 3. Each answered request's rows are drawn within the limit of its answer: at the first frame
 *    after the first change of Details' content that follows the answer and comes before the
 *    next answer. With no such change the answer drew nothing of its own, and its rows, if any,
 *    wait on the next answer, which is timed in its turn. The history's entries are timed from
 *    the latest answer of the history's own reads (`HISTORY_READS`) before the frame that drew
 *    them.
 */
export function judgeDetailsOpening(
  record: DetailsRecord,
  before: ReadonlySet<string>
): DetailsReading {
  const errors: string[] = [];
  const click = record.click;
  if (click === null) {
    return {
      acknowledgment: null,
      acknowledgmentFrame: null,
      errors: ["no trusted click reached the page after the watch was armed"],
      history: null,
      requests: [],
      rows: [],
    };
  }
  const pressed = click.timeStamp;

  const matched = record.events.filter(
    (entry) => entry.name === "click" && Math.abs(entry.startTime - pressed) <= 8
  );
  const ids = new Set(matched.map((entry) => entry.interactionId).filter((id) => id !== 0));
  const interaction = record.events.filter(
    (entry) => matched.includes(entry) || ids.has(entry.interactionId)
  );
  const painted =
    interaction.length === 0
      ? undefined
      : Math.max(...interaction.map((entry) => entry.startTime + entry.duration));
  const acknowledgment = painted === undefined ? "below 16 ms" : painted - pressed;
  if (typeof acknowledgment === "number" && acknowledgment > DETAILS_ACK_LIMIT_MS) {
    errors.push(`the press was acknowledged ${acknowledgment} ms after the click`);
  }
  const acknowledgmentFrame =
    record.frames.find((frame) => frame.at >= pressed && frame.open) ?? null;
  if (acknowledgmentFrame === null) {
    errors.push("no frame after the click shows Details open");
  } else {
    const openingDelay = acknowledgmentFrame.at - pressed;
    if (openingDelay > DETAILS_ACK_LIMIT_MS) {
      errors.push(
        `the first frame that shows Details open began ${openingDelay} ms after the click`
      );
    }
    if (!acknowledgmentFrame.busy) {
      errors.push("the first frame that shows Details open shows no busy mark on its history");
    }
    // Event Timing rounds a duration to 8 ms.
    if (painted !== undefined && acknowledgmentFrame.at > painted + 8) {
      errors.push(
        `the first frame that shows Details open began ${acknowledgmentFrame.at - pressed} ms ` +
          `after the click, after the frame that acknowledged the press (${acknowledgment} ms)`
      );
    }
  }

  const sent = record.resources
    .filter((resource) => resource.startTime >= pressed)
    .sort((left, right) => left.startTime - right.startTime);
  const seen = new Set(before);
  const opening: DetailsResource[] = [];
  const requests = sent.map((resource): DetailsRequest => {
    const answeredAt = resource.responseEnd > 0 ? resource.responseEnd : null;
    const base = { answeredAt, path: resource.path, sentAt: resource.startTime };
    if (seen.has(resource.path)) {
      const passedOver = before.has(resource.path)
        ? "sent before the press"
        : "sent again since the press";
      return { ...base, judged: false, passedOver };
    }
    seen.add(resource.path);
    const answer = opening
      .filter((earlier) => earlier.responseEnd > 0 && earlier.responseEnd <= resource.startTime)
      .reduce<DetailsResource | undefined>(
        (latest, earlier) =>
          latest === undefined || earlier.responseEnd > latest.responseEnd ? earlier : latest,
        undefined
      );
    opening.push(resource);
    const after = answer?.path ?? "click";
    const afterDelay = resource.startTime - (answer?.responseEnd ?? pressed);
    const delay = resource.startTime - pressed;
    if (delay > DETAILS_ACK_LIMIT_MS) {
      errors.push(`${resource.path} was sent ${delay} ms after click`);
    }
    return { ...base, after, afterDelay, delay, judged: true };
  });

  const answered = opening
    .filter((resource) => resource.responseEnd > 0)
    .sort((left, right) => left.responseEnd - right.responseEnd);
  const frameAfter = (at: number) => record.frames.find((frame) => frame.at >= at)?.at;
  const rows = answered.map((resource, index): DetailsRows => {
    const next = answered[index + 1]?.responseEnd ?? Number.POSITIVE_INFINITY;
    const change = record.changes.find((at) => at >= resource.responseEnd && at < next);
    const base = { answeredAt: resource.responseEnd, path: resource.path };
    if (change === undefined) return { ...base, delay: null, drawnAt: null };
    const drawnAt = frameAfter(change);
    if (drawnAt === undefined) {
      errors.push(`Details changed after the answer of ${resource.path}, and no frame drew it`);
      return { ...base, delay: null, drawnAt: null };
    }
    const delay = drawnAt - resource.responseEnd;
    if (delay > DETAILS_ACK_LIMIT_MS) {
      errors.push(`the rows of ${resource.path} were drawn ${delay} ms after it`);
    }
    return { ...base, delay, drawnAt };
  });

  const historyFrame = record.frames.find((frame) => frame.at >= pressed && frame.historyDrawn);
  let history: DetailsRows | null = null;
  if (historyFrame === undefined) {
    errors.push("Details never drew its history's entries");
  } else {
    const reads = answered.filter((resource) => HISTORY_READ.test(resource.path));
    const read = reads.filter((resource) => resource.responseEnd <= historyFrame.at).at(-1);
    if (read !== undefined) {
      const delay = historyFrame.at - read.responseEnd;
      history = {
        answeredAt: read.responseEnd,
        delay,
        drawnAt: historyFrame.at,
        path: read.path,
      };
      if (delay > DETAILS_ACK_LIMIT_MS) {
        errors.push(`the history's entries were drawn ${delay} ms after ${read.path}`);
      }
    }
  }

  return { acknowledgment, acknowledgmentFrame, errors, history, requests, rows };
}
