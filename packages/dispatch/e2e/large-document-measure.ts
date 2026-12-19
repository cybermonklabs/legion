/** The cost row's in-page measurement (`large-document-cost.e2e.ts`): `installMeasurement` adds
 *  the init script that defines `window.__largeDocumentCost`, which the row calls to start a
 *  phase, watch Bob's block, arm and time each press, and finish with the phase's result
 *  (`PhaseResult`). */
import type { Page } from "@playwright/test";
import type {
  PlacementInterval,
  PlacementParts,
  PlacementToken,
} from "../web/src/features/doc/placement-time";

export const REMOTE_KEYS = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN";

export const APP_PHASES = ["typing", "remote burst", "scroll"] as const;
export type FloorPhase = "bare element" | "static page";
export type MeasuredPhase = (typeof APP_PHASES)[number] | FloorPhase;

export type Press = {
  key: string;
  down: number;
  handled: number;
  animation: number;
  paint: number;
  duration: number;
  eventDuration: number;
  hasText: boolean;
  scroll: number;
};

export type PhaseResult = {
  start: number;
  end: number;
  /** Null on a page with no placement collector. */
  placementIntervals: PlacementInterval[] | null;
  unfinishedPlacements: PlacementToken[];
  placementSinceLoad: PlacementParts | null;
  presses: Press[];
  longTasks: number[];
  arrivals: [string, number][];
  finalText: boolean;
};

declare global {
  interface Window {
    __largeDocumentCost: {
      start: (phase: MeasuredPhase) => void;
      watchRemote: (remoteBlock: number) => void;
      arm: (key: string, text: string, named: string) => void;
      painted: () => Promise<void>;
      arrivalCount: () => number;
      textOf: (root: Element | DocumentFragment | null) => string;
      finish: () => Promise<PhaseResult>;
    };
  }
}

export function installMeasurement(page: Page, selector: string) {
  return page.addInitScript(
    ({ selector, remoteKeys }) => {
      window.__dispatchPlacementTimingEnabled = true;
      let phase: MeasuredPhase | undefined;
      let editor: Element;
      let start = 0;
      let presses: Press[] = [];
      let textByBlock = new Map<Element, string>();
      let arrivals = new Map<string, number>();
      let remoteObserver: MutationObserver | undefined;
      let eventObserver: PerformanceObserver;
      let taskObserver: PerformanceObserver;
      let eventDurations = new Map<number, number>();
      let tasks: PerformanceEntry[] = [];
      let expected: { key: string; block: Element; text: string } | undefined;
      let frame: Promise<void> | undefined;

      const channel = new MessageChannel();
      const afterFrame: ((animation: number) => void)[] = [];
      channel.port1.onmessage = ({ data }) => afterFrame.shift()?.(data);
      function afterPaint(): Promise<number> {
        const { promise, resolve } = Promise.withResolvers<number>();
        requestAnimationFrame(() => {
          afterFrame.push(resolve);
          channel.port2.postMessage(performance.now());
        });
        return promise;
      }

      function textOf(root: Element | DocumentFragment | null): string {
        if (!root) return "";
        // A remote caret draws a name and invisible separators, neither of which is document text.
        if (!root.querySelector(".proof-collab-cursor")) return root.textContent ?? "";
        const copy = root.cloneNode(true) as Element | DocumentFragment;
        for (const cursor of copy.querySelectorAll(".proof-collab-cursor")) cursor.remove();
        return copy.textContent ?? "";
      }

      function caretBlock(): Element | null {
        const selection = getSelection();
        const node = selection?.focusNode;
        if (!selection?.isCollapsed || !node || !editor.contains(document.activeElement))
          return null;
        let element = node instanceof Element ? node : node.parentElement;
        if (phase !== "bare element" && phase !== "static page") {
          const paragraph = element?.closest("p");
          return paragraph?.parentElement === editor ? paragraph : null;
        }
        while (element && element !== editor && element.parentElement !== editor) {
          element = element.parentElement;
        }
        return element?.parentElement === editor ? element : null;
      }

      function readEvents(entries: PerformanceEntry[]) {
        for (const entry of entries) {
          if (entry.name === "keydown") eventDurations.set(entry.startTime, entry.duration);
        }
      }

      document.addEventListener(
        "keydown",
        (event) => {
          if (
            !phase ||
            !event.isTrusted ||
            !(event.target instanceof Node) ||
            !editor.contains(event.target)
          )
            return;
          const scheduled = expected;
          expected = undefined;
          const down = event.timeStamp;
          const handled = performance.now();
          const before = caretBlock();
          const scroll = phase === "scroll" ? (document.scrollingElement?.scrollTop ?? 0) : 0;
          frame = afterPaint().then((animation) => {
            const paint = performance.now();
            const block = caretBlock();
            presses.push({
              key: event.key,
              down,
              handled,
              animation,
              paint,
              duration: paint - down,
              eventDuration: 0,
              hasText:
                !!scheduled &&
                event.key === scheduled.key &&
                before === scheduled.block &&
                block === scheduled.block &&
                textOf(block) === scheduled.text,
              scroll,
            });
          });
        },
        { capture: true }
      );

      window.__largeDocumentCost = {
        start(next) {
          const live = document.querySelector(selector);
          if (!live) throw new Error("the live editor is not drawn");
          editor = live;
          phase = next;
          presses = [];
          textByBlock = new Map();
          arrivals = new Map();
          eventDurations = new Map();
          tasks = [];
          start = performance.now();
          const placements = window.__dispatchPlacementTiming;
          if (placements !== undefined) {
            placements.intervals = [];
            placements.unfinished.clear();
            placements.enabled = true;
          }
          eventObserver = new PerformanceObserver((list) => readEvents(list.getEntries()));
          eventObserver.observe({
            type: "event",
            durationThreshold: 16,
          } as PerformanceObserverInit);
          taskObserver = new PerformanceObserver((list) => tasks.push(...list.getEntries()));
          taskObserver.observe({ type: "longtask" });
        },
        watchRemote(remoteBlock) {
          let block = editor.children.item(remoteBlock);
          const original = textOf(block);
          if (!original) throw new Error("the remote paragraph is missing");
          remoteObserver = new MutationObserver(() => {
            if (block?.parentElement !== editor) block = editor.children.item(remoteBlock);
            const text = textOf(block);
            if (!text?.startsWith(original)) return;
            const observed = performance.now();
            for (const character of text.slice(original.length)) {
              if (remoteKeys.includes(character) && !arrivals.has(character))
                arrivals.set(character, observed);
            }
          });
          remoteObserver.observe(editor, { childList: true, characterData: true, subtree: true });
        },
        arm(key, text, named) {
          const block = caretBlock();
          if (!block || textOf(block) !== text)
            throw new Error(`before ${key}: caret is not in ${named}`);
          const selection = getSelection();
          if (!selection?.focusNode) throw new Error("the caret has no focus node");
          const before = document.createRange();
          before.setStart(block, 0);
          before.setEnd(selection.focusNode, selection.focusOffset);
          const offset = textOf(before.cloneContents()).length;
          const typed = text.slice(0, offset) + key + text.slice(offset);
          expected = { key, block, text: typed };
          textByBlock.set(block, typed);
          frame = undefined;
        },
        painted() {
          if (!frame) throw new Error(`no trusted editor keydown for ${expected?.key}`);
          return frame;
        },
        arrivalCount: () => arrivals.size,
        textOf,
        async finish() {
          // Event Timing dispatch follows presentation; let the last press's entry reach its observer.
          await afterPaint();
          await afterPaint();
          readEvents(eventObserver.takeRecords());
          tasks.push(...taskObserver.takeRecords());
          eventObserver.disconnect();
          taskObserver.disconnect();
          remoteObserver?.disconnect();
          phase = undefined;
          const placements = window.__dispatchPlacementTiming;
          if (placements !== undefined) {
            // The last press's window ends once a frame and an idle period pass with no new
            // placement work.
            let count = -1;
            while (count !== placements.intervals.length) {
              count = placements.intervals.length;
              await afterPaint();
              const { promise, resolve } = Promise.withResolvers<void>();
              requestIdleCallback(() => resolve());
              await promise;
            }
            placements.enabled = false;
          }
          const end = performance.now();
          for (const press of presses) {
            press.eventDuration = eventDurations.get(press.down) ?? 0;
            press.duration = Math.max(press.duration, press.eventDuration);
          }
          return {
            start,
            end,
            placementIntervals: placements === undefined ? null : placements.intervals,
            unfinishedPlacements: [...(placements?.unfinished ?? [])],
            placementSinceLoad: placements === undefined ? null : { ...placements.sinceLoad },
            presses,
            longTasks: tasks.filter((task) => task.startTime >= start).map((task) => task.duration),
            arrivals: [...arrivals],
            finalText: [...textByBlock].every(
              ([block, text]) => block.parentElement === editor && textOf(block) === text
            ),
          };
        },
      };
    },
    { selector, remoteKeys: REMOTE_KEYS }
  );
}
