import type { Page } from "@playwright/test";

import {
  type ActGetAttribution,
  attributeActGets,
  type ScheduledReadSnapshot,
} from "./act-read-attribution";
import { type ActArm, type ActSnapshot, type ActVerdict, judgeActTiming } from "./act-timing";

export interface DetailsDeclaration {
  readonly arm: ActArm;
  readonly stepsPath: string;
}

export interface DetailsTargetFacts {
  readonly id: string;
  readonly selector: string;
  readonly text: string;
  readonly matches: readonly {
    readonly text: string;
    readonly textContent: string;
    readonly holdsWords: boolean;
    readonly visible: boolean;
    readonly intersectsViewport: boolean;
    readonly rect: {
      readonly x: number;
      readonly y: number;
      readonly width: number;
      readonly height: number;
    };
  }[];
}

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
  readonly raw?: Readonly<Record<string, unknown>>;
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
  readonly timing: ActSnapshot;
  readonly scheduled: ScheduledReadSnapshot;
  readonly declaration: DetailsDeclaration;
  readonly targets: readonly DetailsTargetFacts[];
}

/**
 * Watches a press of Details on the new issue page from the moment it is armed: the first trusted
 * click, the Event Timing entries of its interaction, a sample of every animation frame (whether
 * Details is shown, whether its history reads busy, and whether the history has drawn), every
 * request the page makes with its answer's end (Resource Timing), each change of the content of
 * Details' drawer, and the browser's long animation frames with their scripts, buffered, so those
 * of the second before the click count too. `loading` is the history's loading line
 * (`ANSWER_LINES.loading_history`). Requests are not held or answered for the page.
 * The canonical instrument writes `elementtiming` attributes; the init instruments wrap fetch
 * and timers to record sends and scheduling provenance.
 *
 * `acknowledged` waits for the press's Event Timing entries, and `drawn` for a frame in which the
 * history has drawn, each in one evaluation of the page's own, so the row polls nothing in the
 * page while the press is timed. `read` takes the record; `stop` ends every observer and the
 * frame sampling.
 */
export function watchDetailsOpening(page: Page, declaration: DetailsDeclaration) {
  return page.evaluateHandle((declaration) => {
    const timing = window.__dispatchActTiming;
    const scheduled = window.__dispatchScheduledReads;
    if (timing === undefined || scheduled === undefined)
      throw new Error("Details requires the canonical timing and scheduled-read instruments");
    timing.arm(declaration.arm);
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
        if (
          !event.isTrusted ||
          click !== undefined ||
          !(event.target instanceof Element) ||
          event.target.closest(declaration.arm.input) === null
        )
          return;
        // Window capture precedes React's handler. Mark exactly once, never at a parent answer.
        scheduled.markActStart();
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
          raw: resource.toJSON(),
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
          timing: timing.read(),
          scheduled: scheduled.read(),
          declaration,
          targets: declaration.arm.paints.map((paint, index) => ({
            id: paint.id ?? `target:${index}`,
            selector: paint.selector,
            text: paint.text,
            matches: [...drawer.querySelectorAll<HTMLElement>(paint.selector)].map((element) => {
              const rect = element.getBoundingClientRect();
              return {
                text: element.innerText,
                textContent: element.textContent ?? "",
                holdsWords: (element.textContent ?? "").includes(paint.text),
                visible: element.checkVisibility({
                  contentVisibilityAuto: true,
                  opacityProperty: true,
                  visibilityProperty: true,
                }),
                intersectsViewport:
                  rect.width > 0 &&
                  rect.height > 0 &&
                  rect.bottom > 0 &&
                  rect.right > 0 &&
                  rect.top < innerHeight &&
                  rect.left < innerWidth,
                rect: { x: rect.x, y: rect.y, width: rect.width, height: rect.height },
              };
            }),
          })),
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
  }, declaration);
}

const PASSED_OVER_INDEPENDENT = {
  judged: false,
  passedOver: "independently scheduled history catch-up",
} as const;

/** One request the press's opening sent, as `judgeDetailsOpening` reads it. */
export interface DetailsRequest {
  readonly path: string;
  readonly sentAt: number;
  readonly answeredAt: number | null;
  /** No completed native Resource Timing answer was recorded. */
  readonly pending: boolean;
  /** Every caused or unknown occurrence is judged; only a proved independent producer is exempt. */
  readonly judged: boolean;
  readonly passedOver?: typeof PASSED_OVER_INDEPENDENT.passedOver;
  readonly provenance?: unknown;
  /** Diagnostic only: the latest answered request of the opening before this send, or `click`
   *  if none had answered. Chronological proximity does not establish a dependency. */
  readonly after?: string;
  /** Diagnostic only: the gap from `after` to this send, never the request's grading clock. */
  readonly afterDelay?: number;
  /** Its send from the original click, in milliseconds, including dependent requests. */
  readonly delay?: number;
}

/** What one press reads. Frames and mutations are diagnostic, never content-paint evidence. */
export interface DetailsReading {
  readonly acknowledgment: number | "below 16 ms" | null;
  readonly acknowledgmentFrame: DetailsFrame | null;
  readonly requests: readonly DetailsRequest[];
  readonly rows: ActVerdict["rows"];
  readonly history: ActVerdict["rows"] | null;
  readonly content?: ActVerdict;
  readonly attribution?: ActGetAttribution;
  readonly errors: readonly string[];
}

/** Keeps the original click-relative acknowledgment and per-occurrence send bounds.
 *  Only canonical target-specific Element Timing or predeclared FRAME evidence grades content. */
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
  const attribution = attributeActGets(
    sent.filter((entry) => entry.path.startsWith("/api/") && entry.initiator === "fetch"),
    [...before],
    record.scheduled,
    record.declaration.stepsPath,
    { allowActOpenedCatchUpGroup: true }
  );
  const provenanceByResource = new Map(
    attribution.matchedGets.map(({ recorded, fetch }) => [recorded, fetch])
  );
  const independentOrders = new Set(attribution.independentlyScheduled.map(({ order }) => order));
  const opening: DetailsResource[] = [];
  const independentAnswers: DetailsResource[] = [];
  const requests = sent.map((resource): DetailsRequest => {
    const answeredAt = resource.responseEnd > 0 ? resource.responseEnd : null;
    const provenance = provenanceByResource.get(resource);
    const independent = provenance !== undefined && independentOrders.has(provenance.order);
    const base = {
      answeredAt,
      pending: answeredAt === null,
      path: resource.path,
      sentAt: resource.startTime,
      provenance,
    };
    if (independent) {
      independentAnswers.push(resource);
      return { ...base, ...PASSED_OVER_INDEPENDENT };
    }
    if (!resource.path.startsWith("/api/") || resource.initiator !== "fetch")
      errors.push(`unknown resource producer: ${resource.initiator} ${resource.path}`);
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
    if (delay > DETAILS_ACK_LIMIT_MS)
      errors.push(`${resource.path} was sent ${delay} ms after click`);
    if (answeredAt === null) errors.push(`${resource.path} has no completed answer`);
    return { ...base, after, afterDelay, delay, judged: true };
  });
  for (const fetch of attribution.unmatched) {
    const independent = independentOrders.has(fetch.order);
    const base = {
      path: fetch.path,
      sentAt: fetch.at,
      answeredAt: null,
      pending: true,
      provenance: fetch,
    };
    if (independent) {
      requests.push({ ...base, ...PASSED_OVER_INDEPENDENT });
      continue;
    }
    const delay = fetch.at - pressed;
    requests.push({ ...base, judged: true, delay });
    if (delay > DETAILS_ACK_LIMIT_MS) errors.push(`${fetch.path} was sent ${delay} ms after click`);
    errors.push(`${fetch.path} has no completed Resource Timing answer`);
  }
  errors.push(
    ...attribution.unknown.map(({ path, reason }) => `unknown GET producer: ${path}: ${reason}`)
  );
  if (attribution.actCausedRestarts.length > 0)
    errors.push("Details restarted its history catch-up producer");

  // The shared judge answers a target with the first same-path entry, and entries arrive in
  // completion order, so a proved independent catch-up answer that ends first would stand in for
  // the act's own read. Content is judged without each such answer, withheld only as its own
  // native entry, which both observers record alike; a missing or repeated entry fails instead.
  const withheld = new Set<ActSnapshot["resources"][number]>();
  for (const answer of independentAnswers) {
    const same = (entry: ActSnapshot["resources"][number]) =>
      entry.path === answer.path &&
      entry.startTime === answer.startTime &&
      entry.responseEnd === answer.responseEnd;
    const entries = record.timing.resources.filter(same);
    const recorded = record.resources.filter(same).length;
    const native = entries[0];
    if (entries.length === 1 && recorded === 1 && native !== undefined) withheld.add(native);
    else
      errors.push(
        `content cannot withhold the independent ${answer.path} answer: ` +
          `${entries.length} timing entries and ${recorded} resources match it`
      );
  }
  const actOwned: ActSnapshot = {
    ...record.timing,
    resources: record.timing.resources.filter((entry) => !withheld.has(entry)),
  };
  // Mutation/rAF samples cannot establish the paint of a newly inserted row.
  const content = judgeActTiming(actOwned, DETAILS_ACK_LIMIT_MS, { contentOnly: true });
  errors.push(...content.errors);
  const historyDrawn = record.frames.some((frame) => frame.at >= pressed && frame.historyDrawn);
  if (!historyDrawn) errors.push("Details never drew its history's entries");
  const historyWords = new Set(
    record.timing.required.paints
      .filter((paint) => paint.id?.startsWith("history:"))
      .map(({ text }) => text)
  );
  const history = historyDrawn ? content.rows.filter((row) => historyWords.has(row.text)) : null;
  return {
    acknowledgment,
    acknowledgmentFrame,
    errors,
    history,
    requests,
    rows: content.rows,
    content,
    attribution,
  };
}
