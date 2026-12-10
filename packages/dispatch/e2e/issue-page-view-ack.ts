import type { Page } from "@playwright/test";

import { PRESET_NAMES, type Preset } from "../web/src/features/issue-page/page-words";
import { PRESET_CHOOSER } from "./issue-page";

/** The views a switch from Plan is timed to. */
export const TIMED_VIEWS = [
  "spec",
  "decisions",
  "verification",
] as const satisfies readonly Preset[];
export type TimedView = (typeof TIMED_VIEWS)[number];

/** Reads a view switch's acknowledgment as the largest Event Timing `startTime + duration` of the
 *  trusted click's interaction, minus the click's `timeStamp`, or "below 16 ms" where the browser
 *  exports no entry of it. Frame samples show what that frame drew; they supply no latency.
 *  `acknowledged` waits on the native records alone. No product callback, request or destination
 *  is held. */
export function watchViewAcknowledgment(page: Page, preset: TimedView) {
  return page.evaluateHandle(
    ({ chooser, preset: target, name }) => {
      if (!PerformanceObserver.supportedEntryTypes.includes("event")) {
        throw new Error("This reading needs native Event Timing.");
      }
      type InputReading = {
        type: string;
        timeStamp: number;
        isTrusted: boolean;
        button: number;
        buttons: number;
        detail: number;
        clientX: number;
        clientY: number;
        pageX: number;
        pageY: number;
        pointerType: string | null;
      };
      type NativeEventTiming = PerformanceEntry & {
        interactionId: number;
        processingStart: number;
        processingEnd: number;
      };
      type EventReading = {
        name: string;
        startTime: number;
        duration: number;
        processingStart: number;
        processingEnd: number;
        interactionId: number;
        raw: Record<string, unknown>;
      };
      type FrameReading = {
        at: number;
        current: string | null;
        loading: string | null;
        targetDrawn: boolean;
      };
      // A long animation frame (`long-animation-frame`, over 50 ms) with the scripts it ran: read
      // for the press's window and the second before the click, so a task the click waited
      // behind is named by its source - its file, function and character position, which the
      // build's source map turns into a line of source. Null where the browser records none of
      // them, or before the click.
      type LongFrameScript = {
        duration: number;
        executionStart: number;
        forcedStyleAndLayoutDuration: number;
        invoker: string;
        invokerType: string;
        sourceCharPosition: number;
        sourceFunctionName: string;
        sourceURL: string;
        startTime: number;
      };
      type LongFrame = {
        blockingDuration: number;
        duration: number;
        renderStart: number;
        scripts: LongFrameScript[];
        startTime: number;
        styleAndLayoutStart: number;
      };
      type NativeLongFrame = PerformanceEntry &
        Omit<LongFrame, "scripts" | "startTime"> & {
          scripts: (PerformanceEntry & Omit<LongFrameScript, "startTime">)[];
        };
      const loadingSelector = `[data-view-loading="${target}"]`;
      const targetSelector = `[data-${target}-body]`;
      const events: EventReading[] = [];
      const frames: FrameReading[] = [];
      const waiters = new Set<() => void>();
      let click: InputReading | undefined;
      let mounted: number | undefined;
      let stopped = false;
      let frame: number;
      const listening = new AbortController();
      const longFramesRecorded =
        PerformanceObserver.supportedEntryTypes.includes("long-animation-frame");
      // The native entries alone, copied in `read` for the press's window only, so the callback
      // does almost no work on the page it measures.
      const longFrames: NativeLongFrame[] = [];
      const copyLongFrame = (native: NativeLongFrame): LongFrame => ({
        blockingDuration: native.blockingDuration,
        duration: native.duration,
        renderStart: native.renderStart,
        scripts: native.scripts.map((script) => ({
          duration: script.duration,
          executionStart: script.executionStart,
          forcedStyleAndLayoutDuration: script.forcedStyleAndLayoutDuration,
          invoker: script.invoker,
          invokerType: script.invokerType,
          sourceCharPosition: script.sourceCharPosition,
          sourceFunctionName: script.sourceFunctionName,
          sourceURL: script.sourceURL,
          startTime: script.startTime,
        })),
        startTime: native.startTime,
        styleAndLayoutStart: native.styleAndLayoutStart,
      });
      const takeLongFrames = (entries: PerformanceEntry[]) => {
        longFrames.push(...(entries as NativeLongFrame[]));
      };
      const longFrameObserver = longFramesRecorded
        ? new PerformanceObserver((list) => takeLongFrames(list.getEntries()))
        : undefined;
      longFrameObserver?.observe({ type: "long-animation-frame", buffered: true });
      const matching = () => {
        const matched = events.filter(
          (entry) =>
            entry.name === "click" &&
            click !== undefined &&
            Math.abs(entry.startTime - click.timeStamp) <= 1
        );
        const ids = new Set(matched.map((entry) => entry.interactionId).filter((id) => id !== 0));
        const interaction = events.filter(
          (entry) => matched.includes(entry) || ids.has(entry.interactionId)
        );
        const at =
          interaction.length === 0
            ? undefined
            : Math.max(...interaction.map((entry) => entry.startTime + entry.duration));
        const acknowledgment =
          click === undefined ? null : at === undefined ? "below 16 ms" : at - click.timeStamp;
        return { acknowledgment, at, event: matched[0], interaction };
      };
      const answerWaiters = () => {
        if (waiters.size === 0 || matching().interaction.length === 0) return;
        for (const end of [...waiters]) end();
      };
      window.addEventListener(
        "click",
        (event) => {
          if (!event.isTrusted || click !== undefined) return;
          click = {
            button: event.button,
            buttons: event.buttons,
            clientX: event.clientX,
            clientY: event.clientY,
            detail: event.detail,
            isTrusted: event.isTrusted,
            pageX: event.pageX,
            pageY: event.pageY,
            pointerType: event instanceof PointerEvent ? event.pointerType : null,
            timeStamp: event.timeStamp,
            type: event.type,
          };
        },
        { capture: true, signal: listening.signal }
      );
      const takeEvents = (entries: PerformanceEntry[]) => {
        for (const entry of entries) {
          const native = entry as NativeEventTiming;
          events.push({
            duration: native.duration,
            interactionId: native.interactionId,
            name: native.name,
            processingEnd: native.processingEnd,
            processingStart: native.processingStart,
            startTime: native.startTime,
            raw: native.toJSON() as Record<string, unknown>,
          });
        }
        answerWaiters();
      };
      const eventObserver = new PerformanceObserver((list) => takeEvents(list.getEntries()));
      eventObserver.observe({
        type: "event",
        buffered: true,
        durationThreshold: 16,
      } as PerformanceObserverInit & {
        durationThreshold: number;
      });
      const targetDrawn = () =>
        [...document.querySelectorAll(targetSelector)].some(
          (element) => element.closest("[hidden], [inert]") === null
        );
      const changed = new MutationObserver(() => {
        if (click !== undefined && mounted === undefined && targetDrawn()) {
          mounted = performance.now();
        }
      });
      changed.observe(document.body, { attributes: true, childList: true, subtree: true });
      const sample = () => {
        if (stopped) return;
        const row = document.querySelector('[data-testid="issue-presets"]');
        const current =
          row?.querySelector('button[aria-pressed="true"] [data-preset-name]') ??
          row?.querySelector(`${chooser} [data-preset-name]`);
        frames.push({
          at: performance.now(),
          current: current?.textContent?.trim() ?? null,
          loading: document.querySelector(loadingSelector)?.textContent?.trim() ?? null,
          targetDrawn: targetDrawn(),
        });
        if (mounted === undefined) frame = requestAnimationFrame(sample);
        else changed.disconnect();
      };
      frame = requestAnimationFrame(sample);
      return {
        /** One browser evaluation, ended by the interaction's native records or by the
         *  missing-entry guard, which supplies no end timestamp: with no exported entry the
         *  reading is "below 16 ms". */
        acknowledged(timeoutMs: number): Promise<void> {
          if (stopped) return Promise.resolve();
          takeEvents(eventObserver.takeRecords());
          if (matching().interaction.length > 0) return Promise.resolve();
          const { promise, resolve } = Promise.withResolvers<void>();
          const end = () => {
            waiters.delete(end);
            window.clearTimeout(timer);
            resolve();
          };
          const timer = window.setTimeout(end, timeoutMs);
          waiters.add(end);
          return promise;
        },
        read() {
          takeEvents(eventObserver.takeRecords());
          const { acknowledgment, at, event, interaction } = matching();
          const afterClick = frames.filter(
            (entry) => click !== undefined && entry.at >= click.timeStamp
          );
          // Event Timing rounds duration to 8 ms. This tolerance associates state with its
          // presentation, never extends the 200 ms bound or supplies a replacement clock.
          const acknowledgmentFrame =
            at === undefined
              ? afterClick[0]
              : afterClick.filter((entry) => entry.at <= at + 8).at(-1);
          if (longFrameObserver !== undefined) takeLongFrames(longFrameObserver.takeRecords());
          // The press's window, from the second before the click to the destination's mount, or
          // to this read where it has not mounted.
          const windowStart = click === undefined ? undefined : click.timeStamp - 1000;
          const windowEnd = mounted ?? performance.now();
          return {
            acknowledgment,
            acknowledgmentAt: at ?? null,
            acknowledgmentFrame: acknowledgmentFrame ?? null,
            click: click ?? null,
            event: event ?? null,
            events,
            frames,
            interaction,
            longFrames:
              longFrameObserver === undefined || windowStart === undefined
                ? null
                : longFrames
                    .filter(
                      (entry) =>
                        entry.startTime + entry.duration >= windowStart &&
                        entry.startTime <= windowEnd
                    )
                    .map(copyLongFrame),
            mounted: mounted ?? null,
            name,
          };
        },
        stop() {
          stopped = true;
          for (const end of [...waiters]) end();
          listening.abort();
          changed.disconnect();
          eventObserver.disconnect();
          longFrameObserver?.disconnect();
          cancelAnimationFrame(frame);
        },
      };
    },
    { chooser: PRESET_CHOOSER, name: PRESET_NAMES[preset], preset }
  );
}

/** The exact final rows and their visible text, in order, with their one keyboard stop. */
export function viewRows(page: Page, preset: TimedView) {
  return page.locator(`[data-${preset}-body]`).evaluate((body) =>
    [...body.querySelectorAll<HTMLElement>("[data-node-row]")].map((row) => ({
      id: row.getAttribute("data-node-id"),
      stop: row.tabIndex,
      text: row.innerText,
    }))
  );
}
