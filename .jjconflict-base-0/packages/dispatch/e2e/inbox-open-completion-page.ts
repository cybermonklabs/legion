/** What `inbox-open-completion.e2e.ts` puts on a page and reads back from it: a record, kept from
 *  the page's first script on, of every Element Timing entry, every insertion into the page,
 *  every write of an `elementtiming` value to an element in the page, the reader's inputs and
 *  every Inbox open mark, with the open's result read in the call that makes its mark, and, for
 *  each open, the frames and entering transitions of the elements Chromium painted out of view
 *  (`watchMoves`); the judge that reads that record with the shared end rule
 *  (`web/src/lib/inbox-open-end.ts`), every input of the rule taken from the record and none from
 *  the application's watch, and that checks each element the mark credits from the record alone
 *  (`creditProblem`); and the seeds, holds and samplers its rows share. */
import { writeFile } from "node:fs/promises";
import { deflateSync } from "node:zlib";
import { DISPATCH_TIMING_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { Page, WebSocketRoute } from "@playwright/test";

import {
  INBOX_OPEN_HOLDER_KINDS,
  type InboxOpenEnd,
  type InboxOpenEntry,
  inboxOpenDemanded,
  inboxOpenEnd,
  inboxOpenInView,
  inboxOpenLatestInsertion,
} from "../web/src/lib/inbox-open-end";
import { PRESS_LIMIT_MS, TIMING_MARK } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  listMyReplies,
  putProjectDefaultRepository,
  uploadIssueFile,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { goFile, linesOf } from "./github-snippet-sources";
import {
  MARK_PRESSED_SINCE_SCRIPT,
  type MovesSeen,
  type MoveWatch,
  movesInputs,
  SCROLL_KEYS,
  watchMoves,
} from "./inbox-open-press-record";
import { inboxList, selectedRow, selectRow } from "./inbox-pane";
import { agentRowId, asSession, OTHER_SESSION, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { isLiveSocketUrl } from "./live-socket-watch";
import { settledState } from "./settled";
import { expect, test } from "./test";

/** How far apart the mark's end and the end rule's may be. Both are `renderTime`s of one entry;
 *  the mark takes its press from the event's own time, and the record reads the same event. */
const END_TOLERANCE_MS = 1;
/** How far a credited element's entering record may stand from where its mark's times put it:
 *  the mark gives ms from the press, and the press is read back from the credited paint. */
const CREDIT_TOLERANCE_MS = 1;
/** How long past the press's bound the row waits for the page's own mark. */
const MARK_GRACE_MS = 3_000;
/** How many frames after a mark the record is read, so a slice attached after the mark would be
 *  in it. */
const FRAMES_AFTER_MARK = 10;

/** A rectangle in the window's coordinates, as Chromium measured it. */
interface Rect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

/** Where an element painted with no area stood when its entry arrived (`SeenEntry.clip`). */
interface Clip {
  readonly element: Rect;
  readonly scroller: (Rect & { readonly top: number }) | null;
  readonly window: { readonly width: number; readonly height: number };
  /** The first box around the element whose scrollport it stood wholly outside, and that box's
   *  own scroll; null where none did. */
  readonly by: {
    readonly name: string;
    readonly box: Rect;
    readonly scrollLeft: number;
    readonly scrollTop: number;
  } | null;
}

/** A scroll of the pane's scroller: when, to where, and how tall its scrollport stood. */
interface Scroll {
  readonly at: number;
  readonly top: number;
  readonly height: number;
}

/** One Element Timing entry as the page's own observer received it. */
interface SeenEntry {
  readonly identifier: string;
  /** The record's number for the entry's element (`CompletionState.elements`), null where
   *  Chromium named none. */
  readonly element: number | null;
  readonly tag: string | null;
  readonly renderTime: number;
  readonly paintTime: number | null;
  readonly rect: Rect | null;
  /** For an Inbox open's entry painted with no area, where its element stood when the entry
   *  arrived: its box, the pane's scroller, and the first box around it that cut it off. */
  readonly clip?: Clip;
  /** When the page received it. */
  readonly arrival: number;
}

/** An element of the open's result that the record found in view and demanded at the mark. */
export interface ShownElement {
  readonly element: number;
  readonly identifier: string;
  readonly tag: string;
  readonly textBox: boolean;
  readonly words: string;
  /** The latest time it, or an element around it, was put into the page, by the record's own
   *  mutation records (`inboxOpenLatestInsertion`). */
  readonly inserted: number | null;
  /** The names of the row's `OpenTarget.kinds` whose selector matches it or an element around it. */
  readonly kinds: readonly string[];
  /** Whether it held, when it last went into the page, the words it holds at the mark: a holder
   *  attached whole, whose one entry shows all its words. */
  readonly whole: boolean;
  /** The part of the application's holder kinds (`INBOX_OPEN_HOLDER_KINDS`) whose candidate
   *  selector it matches, the list that says what the application times; null for an element no
   *  kind names, such as a thread's or the pane's header. */
  readonly holder: string | null;
}

/** The open's result as the record read it inside the call that made the open's mark. */
export interface Decision {
  readonly moment: number;
  /** `inbox-open:<newest generation>:<thread>:`, or null where no element carried the thread's
   *  identifier at all. */
  readonly prefix: string | null;
  readonly shown: readonly ShownElement[];
  /** Whether the result still held a body that formats later, or a byline still naming. */
  readonly pending: boolean;
  readonly naming: boolean;
  readonly active: number | null;
  readonly scrollTop: number | null;
  /** The table cells of the result, and the elements inside them, that stood wholly outside their
   *  table's scrollport on its sideways axis, by the record's own box arithmetic rather than the
   *  end rule's in-view test. */
  readonly sidewaysOut: readonly number[];
}

interface SeenMark {
  readonly at: number;
  readonly item: string | null;
  readonly context: Record<string, unknown>;
  readonly decision: Decision | null;
}

interface SeenInput {
  readonly type: string;
  readonly at: number;
  /** A key's name, for a `keydown`. */
  readonly key?: string;
}

/** A write of an `elementtiming` value to an element that was in the page. */
interface TagWrite {
  readonly at: number;
  readonly element: number;
  readonly old: string | null;
  readonly value: string | null;
}

/** An element of `OpenTarget.firstWords` as it stood when the record saw it put into the page,
 *  before the paint that showed it, and as it stands when the record is read. */
interface Words {
  readonly element: number;
  readonly first: string;
  readonly now: string;
  readonly connected: boolean;
}

interface CompletionState {
  target: OpenTarget | null;
  readonly inputs: SeenInput[];
  readonly entries: SeenEntry[];
  readonly marks: SeenMark[];
  readonly tagWrites: TagWrite[];
  readonly scrolls: Scroll[];
  readonly words: Map<number, string>;
  readonly elements: Element[];
  /** The watch of the aimed open's elements painted out of view (`watchMoves`). */
  moves: MoveWatch | null;
  /** Starts a watch for the next open, stopping the last one's. */
  watchMoves: () => void;
  idOf: (element: Element) => number;
  insertedAt: (node: Node) => number | undefined;
  /** The latest time `node` or a node around it was put into the page. */
  latestOf: (node: Node) => number | undefined;
  inView: (element: Element) => boolean;
  flush: () => void;
  decide: () => Decision | null;
  /** The mark of the open a row aimed the record at (`from`) on `row`: the first since the aim
   *  whose own press stands at or after the aim (`markPressedSince`). */
  aimedMark: (marks: readonly SeenMark[], from: Aim, row: string) => SeenMark | undefined;
}

declare global {
  interface Window {
    __completion?: CompletionState;
  }
}

/** What the record reads an open by: the row the press opens, the thread or ask its identifiers
 *  name, and the result's own elements. `kinds` names selectors a row asks about each shown
 *  element; `firstWords` selects elements whose words the record keeps as they were put in. */
export interface OpenTarget {
  readonly row: string;
  readonly threadId: string;
  readonly scope: string;
  readonly kinds?: Readonly<Record<string, string>>;
  readonly firstWords?: string;
  /** The body whose slices the record counts (`OpenEvidence.insertionMoments`); the whole result
   *  where not given. */
  readonly slices?: string;
}

/** Everything the record holds of one open, read some frames after its mark. */
export interface OpenEvidence {
  readonly target: OpenTarget;
  readonly mark: SeenMark | null;
  readonly inputs: readonly SeenInput[];
  readonly entries: readonly SeenEntry[];
  readonly tagWrites: readonly TagWrite[];
  /** Tagged elements of `OpenTarget.slices` put into the page after the mark, read
   *  `FRAMES_AFTER_MARK` frames later: a slice that attached after the open was marked. */
  readonly insertedAfterMark: number;
  /** How many distinct moments put the tagged elements of `OpenTarget.slices` into the page. */
  readonly insertionMoments: number;
  readonly words: readonly Words[];
  readonly scrolls: readonly Scroll[];
  /** What the open's watch saw of its elements painted out of view; null where none ran, and
   *  absent from a record made before the record kept it. */
  readonly moves?: MovesSeen | null;
}

/** Where the record stood when a row aimed it at an open. */
export interface Aim {
  readonly marks: number;
  readonly inputs: number;
  readonly tagWrites: number;
  readonly at: number;
}

export function threadTarget(
  root: string,
  extra: Pick<OpenTarget, "firstWords" | "kinds" | "slices"> = {}
): OpenTarget {
  return {
    row: replyRowId(root),
    scope: `[data-inbox-thread="${root}"]`,
    threadId: root,
    ...extra,
  };
}

/** The conversation of an Agent row, which the one-off message `root` alice sent starts. */
export function agentTarget(root: string, extra: Pick<OpenTarget, "kinds"> = {}): OpenTarget {
  return {
    row: agentRowId(root),
    scope: `[data-inbox-thread="${root}"]`,
    threadId: root,
    ...extra,
  };
}

/** An ask's result, opened from its question row, the bare ask id, unless `extra` names another
 *  row: a decision's Reply row (`replyRowId`). */
export function askTarget(
  ask: string,
  extra: Pick<OpenTarget, "kinds"> & { readonly row?: string } = {}
): OpenTarget {
  return {
    row: ask,
    scope: `:is([data-ask-card="${ask}"], [data-ask-record="${ask}"], [data-inbox-decision="${ask}"], [data-inbox-decision-footer="${ask}"], [data-testid="thread-${ask}"])`,
    threadId: ask,
    ...extra,
  };
}

/**
 * Before the page's first navigation, puts the record on it. It reads the shared end rule's
 * in-view and demanded tests, its insertion walk and the read-only move watch (`watchMoves`) from
 * their source text, so the page judges with the shared module rather than a copy, and names
 * each shown element's holder kind by the shared list's own candidate selectors. It takes the
 * aimed open's mark by the harnesses' shared rule (`MARK_PRESSED_SINCE_SCRIPT`).
 */
export async function instrument(page: Page): Promise<void> {
  await page.addInitScript({ content: MARK_PRESSED_SINCE_SCRIPT });
  await page.addInitScript(
    ({ demandedSource, holders, inViewSource, latestSource, mark, movesSource }) => {
      const load = <T>(source: string): T => new Function(`return (${source});`)() as T;
      const inView = load<(element: Element) => boolean>(inViewSource);
      const demanded = load<(element: Element) => boolean>(demandedSource);
      const latest =
        load<
          (node: Node, at: (node: Node) => number | undefined, moment: number) => number | undefined
        >(latestSource);
      const watch =
        load<(page: Window & typeof globalThis, shown: (element: Element) => boolean) => MoveWatch>(
          movesSource
        );
      const elements: Element[] = [];
      const numbers = new WeakMap<Element, number>();
      const idOf = (element: Element): number => {
        const known = numbers.get(element);
        if (known !== undefined) return known;
        numbers.set(element, elements.length);
        elements.push(element);
        return elements.length - 1;
      };
      const insertions = new WeakMap<Node, number>();
      /** Each tagged element's words as they stood when it, or an element around it, last went
       *  into the page, read before the paint that follows. */
      const insertedWords = new WeakMap<Element, string>();
      const allWordsOf = (element: Element) => (element.textContent ?? "").replace(/\s+/g, " ");
      const timingOf = (element: Element) =>
        element.getAttributeNode("elementtiming")?.value ?? null;
      const wordsOf = (element: Element) => allWordsOf(element).trim();
      const state: CompletionState = {
        aimedMark: (marks, from, row) =>
          marks
            .slice(from.marks)
            .find(
              (seen) =>
                seen.item === row && window.__markPressedSince(seen.at, seen.context, from.at)
            ),
        decide: () => null,
        elements,
        entries: [],
        flush: () => {},
        idOf,
        inputs: [],
        inView,
        insertedAt: (node) => insertions.get(node),
        latestOf: (node) => latest(node, (inner) => insertions.get(inner), performance.now()),
        marks: [],
        moves: null,
        tagWrites: [],
        target: null,
        scrolls: [],
        watchMoves: () => {
          state.moves?.stop();
          state.moves = watch(window, inView);
        },
        words: new Map(),
      };
      window.__completion = state;
      addEventListener(
        "scroll",
        (event) => {
          const scroller = event.target;
          if (!(scroller instanceof Element) || !scroller.matches("[data-inbox-pane-scroller]")) {
            return;
          }
          state.scrolls.push({
            at: performance.now(),
            height: scroller.clientHeight,
            top: scroller.scrollTop,
          });
        },
        { capture: true, passive: true }
      );
      const boxOf = (element: Element) => {
        const rect = element.getBoundingClientRect();
        return { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
      };
      const clipOf = (element: Element): Clip => {
        const rect = element.getBoundingClientRect();
        const scroller = document.querySelector("[data-inbox-pane-scroller]");
        let by: Clip["by"] = null;
        for (
          let box = element.parentElement;
          box !== null && by === null;
          box = box.parentElement
        ) {
          const style = getComputedStyle(box);
          if (style.overflowX === "visible" && style.overflowY === "visible") continue;
          const outer = box.getBoundingClientRect();
          const left = outer.left + box.clientLeft;
          const top = outer.top + box.clientTop;
          if (
            rect.right <= left ||
            rect.left >= left + box.clientWidth ||
            rect.bottom <= top ||
            rect.top >= top + box.clientHeight
          ) {
            by = {
              box: { height: box.clientHeight, width: box.clientWidth, x: left, y: top },
              name: `${box.localName}.${[...box.classList].join(".")}`,
              scrollLeft: box.scrollLeft,
              scrollTop: box.scrollTop,
            };
          }
        }
        return {
          by,
          element: boxOf(element),
          scroller:
            scroller === null
              ? null
              : { ...boxOf(scroller), height: scroller.clientHeight, top: scroller.scrollTop },
          window: { height: innerHeight, width: innerWidth },
        };
      };
      for (const type of ["pointerdown", "mousedown", "click", "keydown", "wheel", "touchstart"]) {
        addEventListener(
          type,
          (event) => {
            if (!event.isTrusted) return;
            const key = event instanceof KeyboardEvent ? { key: event.key } : {};
            state.inputs.push({ at: event.timeStamp, type, ...key });
          },
          { capture: true, passive: true }
        );
      }
      // The page cannot resize the window: a resize is the reader's.
      addEventListener("resize", (event) =>
        state.inputs.push({ at: event.timeStamp, type: "resize" })
      );
      type ElementEntry = PerformanceEntry & {
        element: Element | null;
        identifier: string;
        intersectionRect: DOMRectReadOnly | null;
        paintTime?: number;
        renderTime: number;
      };
      const takeEntries = (list: PerformanceEntry[]) => {
        const arrival = performance.now();
        for (const raw of list) {
          const entry = raw as ElementEntry;
          const rect = entry.intersectionRect;
          const clipped =
            entry.element !== null &&
            entry.identifier.startsWith("inbox-open:") &&
            (rect === null || rect.width <= 0 || rect.height <= 0);
          state.entries.push({
            arrival,
            ...(clipped && entry.element !== null ? { clip: clipOf(entry.element) } : {}),
            element: entry.element === null ? null : idOf(entry.element),
            identifier: entry.identifier,
            paintTime: typeof entry.paintTime === "number" ? entry.paintTime : null,
            rect:
              rect === null
                ? null
                : { height: rect.height, width: rect.width, x: rect.x, y: rect.y },
            renderTime: entry.renderTime,
            tag: entry.element?.localName ?? null,
          });
          if (clipped && entry.element !== null) {
            state.moves?.paintedOut(entry.element, idOf(entry.element));
          }
        }
      };
      const entryObserver = new PerformanceObserver((list) => takeEntries(list.getEntries()));
      entryObserver.observe({ buffered: true, type: "element" });
      const takeRecords = (records: MutationRecord[]) => {
        const at = performance.now();
        const watched = state.target?.firstWords;
        for (const record of records) {
          if (record.type === "attributes") {
            if (!(record.target instanceof Element)) continue;
            state.tagWrites.push({
              at,
              element: idOf(record.target),
              old: record.oldValue,
              value: timingOf(record.target),
            });
            continue;
          }
          for (const node of record.addedNodes) {
            insertions.set(node, at);
            if (!(node instanceof Element)) continue;
            const tagged = node.hasAttribute("elementtiming") ? [node] : [];
            for (const element of [...tagged, ...node.querySelectorAll("[elementtiming]")]) {
              insertedWords.set(element, allWordsOf(element));
            }
            if (watched === undefined) continue;
            const found = node.matches(watched) ? [node] : [...node.querySelectorAll(watched)];
            for (const element of found) state.words.set(idOf(element), wordsOf(element));
          }
        }
      };
      const mutations = new MutationObserver(takeRecords);
      mutations.observe(document, {
        attributeFilter: ["elementtiming"],
        attributeOldValue: true,
        attributes: true,
        childList: true,
        subtree: true,
      });
      state.flush = () => {
        takeEntries(entryObserver.takeRecords());
        takeRecords(mutations.takeRecords());
      };
      state.decide = () => {
        const target = state.target;
        if (target === null) return null;
        state.flush();
        const moment = performance.now();
        const own = [...document.querySelectorAll("[elementtiming]")].flatMap((element) => {
          const identifier = timingOf(element) ?? "";
          if (!identifier.startsWith("inbox-open:")) return [];
          const rest = identifier.slice("inbox-open:".length);
          const cut = rest.indexOf(":");
          if (!rest.slice(cut + 1).startsWith(`${target.threadId}:`)) return [];
          return [{ element, generation: Number(rest.slice(0, cut)), identifier }];
        });
        const newest = Math.max(-1, ...own.map((tag) => tag.generation));
        const kinds = Object.entries(target.kinds ?? {});
        const scopes = [...document.querySelectorAll(target.scope)];
        const active = document.activeElement;
        return {
          active: active === null ? null : idOf(active),
          moment,
          naming: scopes.some((scope) => scope.querySelector("[data-inbox-open-naming]") !== null),
          pending: scopes.some(
            (scope) =>
              scope.matches("[data-markdown-pending]") ||
              scope.querySelector("[data-markdown-pending]") !== null
          ),
          prefix: newest < 0 ? null : `inbox-open:${newest}:${target.threadId}:`,
          scrollTop: document.querySelector("[data-inbox-pane-scroller]")?.scrollTop ?? null,
          sidewaysOut: scopes.flatMap((scope) =>
            [...scope.querySelectorAll(":is(td, th), :is(td, th) *")]
              .filter((cell) => {
                const table = cell.closest("table");
                if (table === null) return false;
                const rect = cell.getBoundingClientRect();
                const left = table.getBoundingClientRect().left + table.clientLeft;
                return rect.right <= left || rect.left >= left + table.clientWidth;
              })
              .map(idOf)
          ),
          shown: own
            .filter(({ element }) => demanded(element) && inView(element))
            .map(({ element, identifier }) => ({
              element: idOf(element),
              holder: holders.find(([, candidate]) => element.matches(candidate))?.[0] ?? null,
              identifier,
              inserted: latest(element, (node) => insertions.get(node), moment) ?? null,
              kinds: kinds
                .filter(([, selector]) => element.closest(selector) !== null)
                .map(([name]) => name),
              tag: element.localName,
              textBox: element.hasAttribute("data-inbox-open-text"),
              whole: insertedWords.get(element) === allWordsOf(element),
              words: wordsOf(element),
            })),
        };
      };
      // The RUM SDK sets `window.DD_RUM` once it loads; its `addAction` is the call every mark of
      // the page makes (`rumMark`, `lib/rum.ts`), so the result is read in the call that marks.
      let rum: unknown;
      Object.defineProperty(window, "DD_RUM", {
        configurable: true,
        get: () => rum,
        set: (value: { addAction: (name: string, context?: object) => void }) => {
          const addAction = value.addAction.bind(value);
          value.addAction = (name, context) => {
            if (name === mark) {
              state.marks.push({
                at: performance.now(),
                context: JSON.parse(JSON.stringify(context ?? {})),
                decision: state.decide(),
                item: new URL(location.href).searchParams.get("item"),
              });
            }
            addAction(name, context);
          };
          rum = value;
        },
      });
    },
    {
      demandedSource: inboxOpenDemanded.toString(),
      holders: INBOX_OPEN_HOLDER_KINDS.map(({ candidate, part }): [string, string] => [
        part,
        candidate,
      ]),
      inViewSource: inboxOpenInView.toString(),
      latestSource: inboxOpenLatestInsertion.toString(),
      mark: TIMING_MARK.inboxOpen,
      movesSource: watchMoves.toString(),
    }
  );
}

/** Points the record at `target`, the open the next press makes. */
export async function aim(page: Page, target: OpenTarget): Promise<Aim> {
  await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, { timeout: 30_000 });
  return page.evaluate((target) => {
    const state = window.__completion;
    if (state === undefined) throw new Error("the completion record is not on this page");
    state.flush();
    state.target = target;
    state.watchMoves();
    return {
      at: performance.now(),
      inputs: state.inputs.length,
      marks: state.marks.length,
      tagWrites: state.tagWrites.length,
    };
  }, target);
}

/** Waits for the mark of the open `aim` pointed the record at (`CompletionState.aimedMark`), and
 *  reads the record `FRAMES_AFTER_MARK` frames later. A press that gives no mark within its bound
 *  and the grace after it answers a record with no mark. */
export async function awaitMark(page: Page, from: Aim, target: OpenTarget): Promise<OpenEvidence> {
  await page
    .waitForFunction(
      ({ from, row }) => {
        const state = window.__completion;
        return state !== undefined && state.aimedMark(state.marks, from, row) !== undefined;
      },
      { from, row: target.row },
      { polling: 50, timeout: PRESS_LIMIT_MS + MARK_GRACE_MS }
    )
    .catch((error: unknown) => {
      if (!(error instanceof Error && error.name === "TimeoutError")) throw error;
    });
  const evidence: OpenEvidence = await page.evaluate(
    async ({ frames, from, target }) => {
      const framesDone = Promise.withResolvers<void>();
      let left = frames;
      const next = () => {
        left -= 1;
        if (left <= 0) framesDone.resolve();
        else requestAnimationFrame(next);
      };
      requestAnimationFrame(next);
      await framesDone.promise;
      const state = window.__completion;
      if (state === undefined) throw new Error("the completion record is not on this page");
      state.flush();
      const moves = state.moves?.stop() ?? null;
      state.moves = null;
      const mark = state.aimedMark(state.marks, from, target.row) ?? null;
      const moment = mark?.decision?.moment ?? Number.POSITIVE_INFINITY;
      let after = 0;
      const moments = new Set<number>();
      for (const body of document.querySelectorAll(target.slices ?? target.scope)) {
        for (const holder of body.querySelectorAll("[elementtiming]")) {
          const at = state.latestOf(holder);
          if (at === undefined) continue;
          moments.add(at);
          if (at > moment) after += 1;
        }
      }
      return {
        entries: state.entries,
        inputs: state.inputs.slice(from.inputs),
        insertedAfterMark: after,
        insertionMoments: moments.size,
        mark,
        moves,
        scrolls: state.scrolls.filter((scroll) => scroll.at >= from.at),
        tagWrites: state.tagWrites.slice(from.tagWrites),
        target,
        words: [...state.words].map(([element, first]) => {
          const now = state.elements[element];
          return {
            connected: now.isConnected,
            element,
            first,
            now: (now.textContent ?? "").replace(/\s+/g, " ").trim(),
          };
        }),
      };
    },
    { frames: FRAMES_AFTER_MARK, from, target }
  );
  // Every open's record goes with the row, whatever its checks find, so a failure can be read
  // element by element rather than from the mark's summary alone.
  const info = test.info();
  const path = info.outputPath(`open-${opens.next++}-${target.threadId}.json`);
  await writeFile(path, JSON.stringify(evidence));
  await info.attach(`open ${target.row}`, { contentType: "application/json", path });
  return evidence;
}

/** How many opens this worker has recorded, which names each record's file uniquely. */
const opens = { next: 1 };

/** Moves the column's selection off `row` where it stands on it, by a press on another row, since
 *  a press on the row already selected opens nothing. */
export async function leaveRow(page: Page, row: string): Promise<void> {
  const where = await settledState(`the selection before ${row} is pressed`, [
    ["on the row", page.locator(`[data-inbox-row="${row}"][data-inbox-selected="true"]`)],
    ["elsewhere", selectedRow(page).and(page.locator(`:not([data-inbox-row="${row}"])`))],
  ]);
  if (where === "on the row") {
    const away = inboxList(page).locator(`[data-inbox-row]:not([data-inbox-row="${row}"])`).first();
    await away.locator("time").first().click();
    await expect(away).toHaveAttribute("data-inbox-selected", "true");
  }
}

/** Presses `target`'s row with the pointer and answers the record of the open it makes. */
export async function openRow(page: Page, target: OpenTarget): Promise<OpenEvidence> {
  await leaveRow(page, target.row);
  const from = await aim(page, target);
  await selectRow(page, target.row);
  return awaitMark(page, from, target);
}

/** The first Inbox page of a row: alice's Inbox, opened at row `item` where given, so that no
 *  press lands on a row the page opened with or read before it; else once the column has selected
 *  a row by itself. */
export async function openInbox(page: Page, item?: string): Promise<void> {
  if (item === undefined) {
    await page.goto("/?assignee=everyone");
    await expect(selectedRow(page)).toHaveCount(1, { timeout: 60_000 });
    return;
  }
  await page.goto(`/?assignee=everyone&item=${encodeURIComponent(item)}`);
  await expect(inboxList(page).locator(`[data-inbox-row="${item}"]`)).toHaveAttribute(
    "data-inbox-selected",
    "true",
    { timeout: 60_000 }
  );
}

/** The end rule's entry for each of the record's entries. */
function ruleEntries(entries: readonly SeenEntry[], moment: number): InboxOpenEntry<number>[] {
  return entries
    .filter((entry) => entry.arrival <= moment)
    .map((entry) => ({
      element: entry.element,
      identifier: entry.identifier,
      renderTime: entry.renderTime,
      ...(entry.paintTime === null ? {} : { paintTime: entry.paintTime }),
      ...(entry.rect === null ? {} : { intersectionRect: entry.rect }),
    }));
}

/** What the record says of one open, read with the shared end rule. */
export interface Judgement {
  readonly renderSource: unknown;
  readonly missedPaint: unknown;
  /** The press: the latest click or key the record saw at or before the time the mark's own
   *  `press_to_mark_ms` points at. */
  readonly press: number | null;
  /** The mark's end: its press and its `duration_ms`. */
  readonly markEnd: number | null;
  /** The end rule over the record: the demanded elements in view at the mark, their entries the
   *  page had by then, their insertions, and the frames, entering records and reader's acts that
   *  credit an element the page's layout moved into view. */
  readonly rule: InboxOpenEnd<number> | null;
  /** The end rule over each shown element alone: its own latest valid entry, or why it has none. */
  readonly own: Readonly<Record<number, InboxOpenEnd<number>>>;
  readonly shown: readonly ShownElement[];
  /** The shown elements whose own latest valid entry is the rule's end. */
  readonly endedOn: readonly ShownElement[];
  /** Why the record, read without the end rule, refutes an element the mark credits
   *  (`creditProblem`), or names one the rule credits and the mark does not: empty where the
   *  record bears out every credit. */
  readonly creditProblems: readonly string[];
}

/** One element an Inbox open's mark credits (`moved_into_view`), its times in ms from the press. */
interface MovedIntoView {
  readonly id: string;
  readonly entered_ms: number;
  readonly paint_id: string;
  readonly render_ms: number;
}

/**
 * Why the record refutes `item`, an element the mark credits, read from the record alone and not
 * through the end rule, or null where the record bears it out: an element in view at the mark
 * that carries the credited identifier under `prefix` was painted out of view after its latest
 * insertion (`p`); the record's own watch saw it enter view at `t`, its first entering record after
 * `p`, at or before the mark's `moment`; none of `readerActs` came in `(p, t]`; an entry of
 * `paint_id` was painted at or after the frame sample before `t` and at or before `t`; and `t` and
 * that entry's `renderTime` stand where the mark's `entered_ms` and `render_ms` put them.
 */
function creditProblem(
  evidence: OpenEvidence,
  shown: readonly ShownElement[],
  prefix: string,
  moment: number,
  readerActs: readonly number[],
  item: MovedIntoView
): string | null {
  const moves = evidence.moves;
  if (moves === undefined || moves === null) return "the record kept no watch of moves into view";
  const elements = shown.filter(({ identifier }) => identifier === `${prefix}${item.id}`);
  if (elements.length === 0) return "no element in view at the mark carries its identifier";
  const paints = evidence.entries.filter(
    (entry) => entry.identifier === `${prefix}${item.paint_id}` && entry.paintTime !== null
  );
  if (paints.length === 0) return `the record holds no entry of ${item.paint_id} with a paint time`;
  const reasons = [
    "the record's watch kept no entering record of it by the mark",
    "the record holds no paint of it out of view after its latest insertion and before it entered view",
    "a reader's act came between its paint out of view and its entering record",
    "the record holds no frame sample at or before its entering record",
    `no entry of ${item.paint_id} was painted in the frame that moved it`,
    `its entering record or ${item.paint_id}'s paint stands elsewhere than its ${item.entered_ms} ms and ${item.render_ms} ms put them`,
  ];
  let reached = 0;
  for (const { element, inserted } of elements) {
    const entered = moves.entered
      .filter((each) => each.element === element && each.at <= moment)
      .map(({ at }) => at);
    for (const at of entered) {
      const paintedOut = Math.max(
        Number.NEGATIVE_INFINITY,
        ...evidence.entries
          .filter(
            ({ element: painted, rect }) =>
              painted === element && rect !== null && (rect.width <= 0 || rect.height <= 0)
          )
          .map((entry) => entry.paintTime ?? entry.renderTime)
          .filter(
            (paintedAt) => paintedAt > (inserted ?? Number.NEGATIVE_INFINITY) && paintedAt < at
          )
      );
      if (
        paintedOut === Number.NEGATIVE_INFINITY ||
        entered.some((each) => each > paintedOut && each < at)
      ) {
        reached = Math.max(reached, 1);
        continue;
      }
      if (readerActs.some((act) => act > paintedOut && act <= at)) {
        reached = Math.max(reached, 2);
        continue;
      }
      let sampled: number | undefined;
      for (const sample of moves.frameSamples) if (sample <= at) sampled = sample;
      if (sampled === undefined) {
        reached = Math.max(reached, 3);
        continue;
      }
      const frame = sampled;
      const inFrame = paints.filter(
        ({ paintTime }) => paintTime !== null && paintTime >= frame && paintTime <= at
      );
      if (inFrame.length === 0) {
        reached = Math.max(reached, 4);
        continue;
      }
      const placed = inFrame.some(
        ({ renderTime }) =>
          Math.abs(at - (renderTime - item.render_ms) - item.entered_ms) <= CREDIT_TOLERANCE_MS
      );
      if (placed) return null;
      reached = Math.max(reached, 5);
    }
  }
  return reasons[reached] ?? null;
}

export function endOf(result: InboxOpenEnd<number> | null | undefined): number {
  return result !== null && result !== undefined && "end" in result ? result.end : Number.NaN;
}

/** The inputs an Inbox open's press starts from (`beginNamedPress`): a click on a row, or a key. */
const PRESS_INPUTS = ["click", "keydown"];

export function judge(evidence: OpenEvidence): Judgement {
  const mark = evidence.mark;
  const context = mark?.context ?? {};
  const decision = mark?.decision ?? null;
  const pressToMark = context.press_to_mark_ms;
  const derived = mark !== null && typeof pressToMark === "number" ? mark.at - pressToMark : null;
  // The page reads its clock for `press_to_mark_ms`, then in the same task calls the SDK whose
  // `addAction` the record stamps as `mark.at`: the press stands at or before `derived`, by
  // whatever ran or paused between the two reads. The tolerance covers the subtraction's rounding.
  const pressed =
    derived === null
      ? []
      : evidence.inputs
          .filter(
            (input) => PRESS_INPUTS.includes(input.type) && input.at <= derived + END_TOLERANCE_MS
          )
          .map((input) => input.at);
  const press = derived === null || pressed.length === 0 ? derived : Math.max(...pressed);
  const duration = context.duration_ms;
  const shown = decision?.shown ?? [];
  const inserted = new Map(shown.map((element) => [element.element, element.inserted]));
  const readerActs = evidence.inputs
    .filter(
      ({ key, type }) =>
        type === "wheel" ||
        type === "touchstart" ||
        type === "resize" ||
        (type === "keydown" && key !== undefined && Object.hasOwn(SCROLL_KEYS, key))
    )
    .map(({ at }) => at);
  const read = (inView: readonly number[]): InboxOpenEnd<number> | null =>
    decision === null || decision.prefix === null
      ? null
      : inboxOpenEnd({
          entries: ruleEntries(evidence.entries, decision.moment),
          inView,
          latestInsertion: (element) => inserted.get(element) ?? undefined,
          moment: decision.moment,
          prefix: decision.prefix,
          ...movesInputs(evidence.moves ?? undefined, readerActs),
        });
  const rule = read(shown.map((element) => element.element));
  const own: Record<number, InboxOpenEnd<number>> = {};
  for (const element of shown) {
    const alone = read([element.element]);
    if (alone !== null) own[element.element] = alone;
  }
  const named = context.moved_into_view;
  const items: readonly MovedIntoView[] = Array.isArray(named) ? named : [];
  const more = typeof context.moved_into_view_more === "number" ? context.moved_into_view_more : 0;
  const prefix = decision?.prefix ?? null;
  const creditProblems =
    decision === null || prefix === null
      ? []
      : [
          ...items.flatMap((item) => {
            const why = creditProblem(evidence, shown, prefix, decision.moment, readerActs, item);
            return why === null ? [] : [`${item.id}: ${why}`];
          }),
          ...(more > 0
            ? [`the mark names ${items.length} of ${items.length + more} credited elements`]
            : rule !== null && "end" in rule
              ? rule.credited.flatMap(({ element }) => {
                  const id = shown
                    .find((each) => each.element === element)
                    ?.identifier.slice(prefix.length);
                  return items.some((item) => item.id === id)
                    ? []
                    : [`${id}: the end rule credits it and the mark does not name it`];
                })
              : []),
        ];
  return {
    creditProblems,
    endedOn: shown.filter((element) => endOf(own[element.element]) === endOf(rule)),
    markEnd: press !== null && typeof duration === "number" ? press + duration : null,
    missedPaint: context.missed_paint ?? null,
    own,
    press,
    renderSource: context.render_source ?? null,
    rule,
    shown,
  };
}

/** Holds the open to the end the shared rule gives over the record: an element mark, its end at
 *  the rule's end, every element the mark credits borne out by the record read without the rule
 *  (`creditProblem`), and every element the rule counts one the application times, so a mark timed
 *  on a header, which no holder kind names, fails. Answers the judgement for the row's own
 *  checks. */
export function expectElementEnd(evidence: OpenEvidence, what: string): Judgement {
  const judged = judge(evidence);
  const words = new Map(judged.shown.map((element) => [element.element, element.words]));
  const missing =
    judged.rule !== null && "missing" in judged.rule
      ? judged.rule.missing.map(({ element, reason }) => `${reason}: ${words.get(element)}`)
      : [];
  const record = JSON.stringify({
    missing,
    overBound: evidence.mark?.context.over_bound_ms ?? null,
    shown: judged.shown.length,
  });
  expect(evidence.mark, `${what}: the open's mark`).not.toBeNull();
  expect(judged.renderSource, `${what}: what timed the mark (${record})`).toBe("element");
  expect(judged.rule, `${what}: the end rule over the page's record`).toHaveProperty("end");
  expect(
    Math.abs((judged.markEnd ?? Number.NaN) - endOf(judged.rule)),
    `${what}: the mark's end, against the end rule's over the page's record (${record})`
  ).toBeLessThanOrEqual(END_TOLERANCE_MS);
  expect(
    judged.creditProblems,
    `${what}: the elements the mark credits, against the page's record read without the end rule`
  ).toEqual([]);
  expect(
    judged.shown
      .filter((element) => element.holder === null)
      .map((element) => `${element.tag} ${element.identifier}: ${element.words.slice(0, 60)}`),
    `${what}: elements counted at the mark that no holder kind of the application names, such as a header`
  ).toEqual([]);
  return judged;
}

/** The shown elements of `kind`, each with its own latest valid entry. */
export function shownOf(judged: Judgement, kind: string): { element: ShownElement; end: number }[] {
  return judged.shown
    .filter((element) => element.kinds.includes(kind))
    .map((element) => ({ element, end: endOf(judged.own[element.element]) }));
}

/** Holds that an element of `kind` was in view at the mark with a valid entry of its own, counted
 *  in the end, which is no earlier than that entry. */
export function expectCounted(judged: Judgement, kind: string, what: string): number {
  const found = shownOf(judged, kind);
  expect(found.length, `${what}: an element of ${kind} in view at the mark`).toBeGreaterThan(0);
  const ends = found.map(({ end }) => end).filter((end) => !Number.isNaN(end));
  expect(
    ends.length,
    `${what}: a valid entry of an element of ${kind} (${JSON.stringify(found.map(({ element }) => [element.identifier, judged.own[element.element]]))})`
  ).toBeGreaterThan(0);
  expect(endOf(judged.rule), `${what}: the end against ${kind}'s paint`).toBeGreaterThanOrEqual(
    Math.max(...ends)
  );
  return Math.max(...ends);
}

/** Holds every shown element of `kind` to all its words at its first paint. Each held, when it
 *  last went into the page, the words it holds at the mark, so its one entry shows all of them;
 *  and each that holds words holds at the mark the whole of one of `texts`, the words the row
 *  seeded for the holders of `kind` as the page draws them. A holder that went in with part of
 *  its words and gets the rest only after the mark holds that part at both reads, so only
 *  `texts` refutes its first paint. */
export function expectWholeHolders(
  judged: Judgement,
  kind: string,
  texts: readonly string[],
  what: string
): void {
  const shown = judged.shown.filter((element) => element.kinds.includes(kind));
  expect(
    shown
      .filter((element) => !element.whole)
      .map((element) => `${element.tag} ${element.words.slice(0, 60)}`),
    `${what}: holders in view whose words changed after they went into the page`
  ).toEqual([]);
  const seeded = new Set(texts.map((text) => text.replace(/\s+/g, " ").trim()));
  expect(
    shown
      .filter((element) => element.words !== "" && !seeded.has(element.words))
      .map((element) => `${element.tag} ${element.words}`),
    `${what}: holders in view whose words at the mark are not the whole of a text the row seeded`
  ).toEqual([]);
}

/** Holds that the open ended on the paint of an element of `kind`. */
export function expectEndedOn(judged: Judgement, kind: string, what: string): void {
  expect(
    judged.endedOn.some((element) => element.kinds.includes(kind)),
    `${what}: the end is the paint of an element of ${kind}, not only of ${JSON.stringify(judged.endedOn.map((element) => [element.tag, element.words.slice(0, 40), element.kinds]))}`
  ).toBe(true);
}

/** Holds the mark's end, its press and `duration_ms`, to no earlier than `paint`: the
 *  `renderTime` of a paint the row read from the page's own entries, not through the end rule. */
export function expectEndNoEarlierThan(judged: Judgement, paint: number, what: string): void {
  expect(
    judged.markEnd ?? Number.NaN,
    `${what}: the mark's end (its press and duration_ms) against that paint, at ${paint}`
  ).toBeGreaterThanOrEqual(paint - END_TOLERANCE_MS);
}

/** How long after the press the mark's own clock read may stand: what ran between the page's read
 *  of its clock for `press_to_mark_ms` and the record's stamp of the mark, a task's tail. A clock
 *  started again at a later moment, such as a read's answer, stands that much after the press. */
const PRESS_READ_TOLERANCE_MS = 50;

/** Holds the mark to the original press, the row's first click after `aim`: the judge's press is
 *  that click, and the mark's own press, `press_to_mark_ms` back from the mark, stands at it.
 *  Answers the click's time. */
export function expectTimedFromPress(evidence: OpenEvidence, what: string): number {
  const click = evidence.inputs.find((input) => input.type === "click")?.at;
  expect(click, `cannot decide: ${what}: the record saw no click on the row`).toBeDefined();
  const pressToMark = evidence.mark?.context.press_to_mark_ms;
  expect(typeof pressToMark, `${what}: the mark's press_to_mark_ms`).toBe("number");
  const own = (evidence.mark?.at ?? Number.NaN) - Number(pressToMark) - (click ?? Number.NaN);
  expect(
    own,
    `${what}: the mark's own press (press_to_mark_ms back from the mark) after the click`
  ).toBeGreaterThanOrEqual(-END_TOLERANCE_MS);
  expect(
    own,
    `${what}: the mark's own press (press_to_mark_ms back from the mark) after the click`
  ).toBeLessThanOrEqual(PRESS_READ_TOLERANCE_MS);
  expect(judge(evidence).press, `${what}: the judge's press`).toBe(click);
  return click ?? Number.NaN;
}

/** The application writes each `elementtiming` value as it builds the element, off the page: no
 *  write reaches an element that is in the page. */
export function expectTagsWrittenAtBuild(evidence: OpenEvidence, what: string): void {
  expect(evidence.tagWrites, `${what}: writes of elementtiming to elements in the page`).toEqual(
    []
  );
}

/** One issue of project DONE, with `spec` as its spec where given, and the session live. */
export async function seedIssue(spec?: string): Promise<string> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "DONE", name: "Inbox open completion" });
  const issue = await createIssue({
    project: "DONE",
    title: "Completion",
    ...(spec === undefined ? {} : { spec }),
  });
  return issue.key;
}

export type Author = "session" | "other" | "bob";

export interface SeededThread {
  readonly root: string;
  readonly replies: readonly string[];
  /** The id of the document the root's anchor stands in, for a thread anchored in the spec. */
  readonly artifact: string | null;
}

/** A thread alice roots on `issue`, anchored to `quote` of its spec where given, with `replies`
 *  written by the session unless each says another author. */
export async function seedThread(
  issue: string,
  root: string,
  replies: readonly { readonly body: string; readonly by?: Author }[],
  quote?: string
): Promise<SeededThread> {
  const head = await createComment(issue, {
    body: root,
    ...(quote === undefined ? {} : { anchor: { artifact: "spec", quote } }),
  });
  const ids: string[] = [];
  for (const { body, by = "session" } of replies) {
    const options =
      by === "bob" ? { login: "bob" } : asSession(by === "other" ? OTHER_SESSION : THREAD_SESSION);
    ids.push((await createComment(issue, { body, reply_to: head.id }, options)).id);
  }
  return { artifact: head.anchor?.artifact_id ?? null, replies: ids, root: head.id };
}

/** Waits for alice's Inbox to list each thread of `roots`, as Reply rows or, where `kind` says,
 *  Agent rows. */
export async function awaitListed(
  roots: readonly string[],
  kind: "agent" | "reply" = "reply"
): Promise<void> {
  await expect
    .poll(
      async () => {
        const rows = (await listMyReplies({ kind: [kind], state: "inbox" })).rows ?? [];
        return roots.filter((root) => !rows.some((row) => row.thread_id === root));
      },
      { message: "alice's Inbox lists every seeded thread", timeout: 60_000 }
    )
    .toEqual([]);
}

/** A cyclic redundancy check of PNG's chunks (ISO 3309), by its table. */
const CRC_TABLE = Array.from({ length: 256 }, (_, byte) => {
  let crc = byte;
  for (let bit = 0; bit < 8; bit += 1) crc = crc & 1 ? 0xedb88320 ^ (crc >>> 1) : crc >>> 1;
  return crc >>> 0;
});

function pngChunk(type: string, data: Buffer): Buffer {
  const body = Buffer.concat([Buffer.from(type, "ascii"), data]);
  let crc = 0xffffffff;
  for (const byte of body) crc = CRC_TABLE[(crc ^ byte) & 0xff] ^ (crc >>> 8);
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length);
  const check = Buffer.alloc(4);
  check.writeUInt32BE((crc ^ 0xffffffff) >>> 0);
  return Buffer.concat([length, body, check]);
}

/** A PNG of one colour, `width` by `height`: a picture Chromium paints at a size of its own. */
function solidPng(width: number, height: number): Uint8Array<ArrayBuffer> {
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = 2;
  const row = Buffer.alloc(1 + width * 3);
  for (let x = 0; x < width; x += 1) row.set([40, 110, 200], 1 + x * 3);
  const pixels = Buffer.concat(Array.from({ length: height }, () => row));
  return Uint8Array.from(
    Buffer.concat([
      Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
      pngChunk("IHDR", header),
      pngChunk("IDAT", deflateSync(pixels)),
      pngChunk("IEND", Buffer.alloc(0)),
    ])
  );
}

export interface SeededPicture {
  /** The Markdown that embeds it at version 1. */
  readonly markdown: string;
  /** The path its bytes are read from. */
  readonly bytes: string;
  readonly slug: string;
}

/** Uploads a picture of `width` by `height` to `issue` as `name`. */
export async function seedPicture(
  issue: string,
  name: string,
  width: number,
  height: number
): Promise<SeededPicture> {
  const uploaded = await uploadIssueFile(issue, {
    bytes: solidPng(width, height),
    contentType: "image/png",
    name,
  });
  const slug = uploaded.artifact.slug;
  return {
    bytes: `/api/v1/issues/${issue}/artifacts/${slug}/versions/1`,
    markdown: `![${name}](dispatch://${issue}/artifact/${slug}@v1)`,
    slug,
  };
}

/** The public repository and commit a snippet's line link names, answered by the fake GitHub. */
const SNIPPET_REPO = "acme/inbox-completion";
const SNIPPET_COMMIT = "3826c0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7";
const SNIPPET_PATH = "src/first.go";

/** Seeds the fake GitHub with a file whose lines a link names, and a project that names its
 *  repository, since the snippet route answers lines only to a reader who sees such a project.
 *  Answers the link to lines `from` to `to`. */
export async function seedSnippet(from: number, to: number): Promise<string> {
  await seedFakeGithub({
    [SNIPPET_REPO]: {
      branches: ["main"],
      commits: [SNIPPET_COMMIT],
      contents: "read",
      installation_id: 4901,
      source_files: { [SNIPPET_PATH]: goFile(40) },
      visibility: "PUBLIC",
    },
  });
  await createProject({ key: "SNIP", name: "Snippet source" });
  await putProjectDefaultRepository("SNIP", SNIPPET_REPO);
  return `https://github.com/${SNIPPET_REPO}/blob/${SNIPPET_COMMIT}/${SNIPPET_PATH}#L${from}-L${to}`;
}

/** The words a snippet of `seedSnippet(from, to)`'s link draws in its holders: its header's
 *  repository and path, its lines and its commit, and the lines themselves. */
export function snippetWords(from: number, to: number): string[] {
  return [
    `${SNIPPET_REPO}/${SNIPPET_PATH}`,
    from === to ? `Line ${from}` : `Lines ${from} to ${to}`,
    SNIPPET_COMMIT.slice(0, 7),
    linesOf(from, to).join("\n"),
  ];
}

/** A gate on every `GET` whose path is `path`: each waits until `release`, then goes on. `seen`
 *  counts the requests the gate holds or held. */
export async function holdGets(
  page: Page,
  matches: (url: URL) => boolean
): Promise<{ release: () => void; seen: () => number }> {
  const gate = Promise.withResolvers<void>();
  let seen = 0;
  await page.route(matches, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    seen += 1;
    await gate.promise;
    return route.fallback();
  });
  return { release: gate.resolve, seen: () => seen };
}

/** Watches every `GET` `matches` takes: the `n`th, from 0, is refused with status `refuse(n)` in
 *  the body shape of Dispatch's refusals where that gives one, and goes on otherwise. `timed`
 *  answers, for each request so far, whether it asked for a timing ID (`Dispatch-Timing: 1`), as
 *  an attempt the page times for a press does. */
export async function watchGets(
  page: Page,
  matches: (url: URL) => boolean,
  refuse: (attempt: number) => number | undefined = () => undefined
): Promise<{ timed: () => boolean[] }> {
  const timed: boolean[] = [];
  await page.route(matches, (route) => {
    const request = route.request();
    if (request.method() !== "GET") return route.fallback();
    const status = refuse(timed.length);
    timed.push(request.headers()[DISPATCH_TIMING_HEADER.toLowerCase()] === "1");
    if (status === undefined) return route.fallback();
    return route.fulfill({ json: { code: "TEST_REFUSED", error: "test refusal" }, status });
  });
  return { timed: () => [...timed] };
}

/** Hides the page from the reader, or shows it again, as the browser does when its tab goes to
 *  the back or comes forward: `document.hidden`, `document.visibilityState` and the
 *  `visibilitychange` after them. Playwright has no way to hide a page, so the row writes what a
 *  hidden tab reads, as `web/src/__tests__/page-visibility.ts` does for the unit tests. */
export async function setPageHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hidden) => {
    if (hidden) {
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => "hidden",
      });
    } else {
      Reflect.deleteProperty(document, "hidden");
      Reflect.deleteProperty(document, "visibilityState");
    }
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

/** A gate on the picture another website serves at `url`: each request for it waits until
 *  `release`, then is answered with a PNG of `width` by `height`. `seen` counts the requests the
 *  gate holds or held. */
export async function holdExternalPicture(
  page: Page,
  url: string,
  width: number,
  height: number
): Promise<{ release: () => void; seen: () => number }> {
  const gate = Promise.withResolvers<void>();
  let seen = 0;
  await page.route(url, async (route) => {
    seen += 1;
    await gate.promise;
    return route.fulfill({ body: Buffer.from(solidPng(width, height)), contentType: "image/png" });
  });
  return { release: gate.resolve, seen: () => seen };
}

/** Holds the Markdown engine's serializer chunk (`markdown-engine.ts`'s `loadEngine`, which every
 *  page warms at boot) until `release`: every body the page draws until then is still parsing,
 *  and each paints from a task of its own once the engine lands, as on a cold page. */
export function holdMarkdownEngine(page: Page) {
  return holdGets(page, (url) => /^\/assets\/markdown-serializer-[^/]+\.js$/.test(url.pathname));
}

/** Holds the parse worker's chunk (`markdown-engine.ts`'s `newParseWorker`) until `release`: a body
 *  the worker parses holds its raw text until then. The worker's time limit runs only once its
 *  chunk has loaded, so the held body is never parsed on the page instead. */
export function holdParseWorker(page: Page) {
  return holdGets(page, (url) => /\/markdown-parse\.worker[^/]*\.js$/.test(url.pathname));
}

/** Serves every JSON read of the API with comment `id`'s stored tree taken off, so the page
 *  parses that body itself, as it does a body read by a server of an earlier build. */
export async function withoutStoredTree(page: Page, id: string): Promise<void> {
  await page.route(
    (url) => url.pathname.startsWith("/api/"),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const response = await route.fetch();
      if (!(response.headers()["content-type"] ?? "").includes("json")) {
        return route.fulfill({ response });
      }
      const strip = (value: unknown): unknown => {
        if (Array.isArray(value)) return value.map(strip);
        if (value === null || typeof value !== "object") return value;
        const entries = Object.entries(value).map(([key, inner]) => [key, strip(inner)] as const);
        const own = entries.some(([key, inner]) => key === "id" && inner === id);
        return Object.fromEntries(own ? entries.filter(([key]) => key !== "body_tree") : entries);
      };
      return route.fulfill({ json: strip(await response.json()), response });
    }
  );
}

/** Holds the agent registry's read of `session` until `release`, so a byline naming it stays
 *  unsettled. */
export function holdRegistry(page: Page, session: string) {
  return holdGets(
    page,
    (url) =>
      url.pathname === "/api/v1/agents/states" && url.searchParams.getAll("id").includes(session)
  );
}

/** Taps the page's live socket, passing every frame through, so a row can hand the page an event
 *  of its own: the page's withdrawal of every snippet it drew, as a GitHub authority event's
 *  `github_repository.invalidated` makes it, which a stack without the GitHub event intake cannot
 *  publish. */
export async function tapLiveSocket(page: Page): Promise<{ withdrawSnippets: () => void }> {
  let events: { socket: WebSocketRoute; sub: unknown } | undefined;
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    const server = socket.connectToServer();
    server.onMessage((frame) => {
      const parsed: unknown = JSON.parse(typeof frame === "string" ? frame : frame.toString());
      if (
        typeof parsed === "object" &&
        parsed !== null &&
        "type" in parsed &&
        parsed.type === "events_start" &&
        "sub" in parsed
      ) {
        events = { socket, sub: parsed.sub };
      }
      socket.send(frame);
    });
  });
  return {
    withdrawSnippets: () => {
      if (events === undefined) throw new Error("the page's event feed never started");
      events.socket.send(
        JSON.stringify({
          event: {
            actor: { id: "github-events", kind: "system" },
            created_at: new Date().toISOString(),
            id: 0,
            issue_key: null,
            notify: false,
            payload: { every_repository: true, repository_ids: [] },
            seq: 0,
            type: "github_repository.invalidated",
          },
          id: "e2e-snippet-withdrawal",
          sub: events.sub,
          type: "event",
        })
      );
    },
  };
}

/** Takes every `elementtiming` value the application writes off the page's elements before
 *  they paint, as the build with the application's tags removed draws: the negative control. */
export async function withoutApplicationTags(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const setAttribute = Element.prototype.setAttribute;
    Element.prototype.setAttribute = function (this: Element, name: string, value: string) {
      if (name.toLowerCase() === "elementtiming") return;
      setAttribute.call(this, name, value);
    };
    const strip = (node: Node) => {
      if (!(node instanceof Element)) return;
      node.removeAttribute("elementtiming");
      for (const tagged of node.querySelectorAll("[elementtiming]")) {
        tagged.removeAttribute("elementtiming");
      }
    };
    new MutationObserver((records) => {
      for (const record of records) {
        if (record.type === "attributes") strip(record.target);
        else for (const node of record.addedNodes) strip(node);
      }
    }).observe(document, {
      attributeFilter: ["elementtiming"],
      attributes: true,
      childList: true,
      subtree: true,
    });
  });
}

/** One checkpoint of guard (c)'s script: the pane as drawn, the identities of its text holders,
 *  the mutation records inside the threads since the checkpoint before, and the reader's place. */
export interface Checkpoint {
  readonly name: string;
  readonly dom: string;
  readonly holders: readonly string[];
  readonly records: readonly string[];
  readonly selection: string;
  readonly focus: string;
  readonly scroll: readonly number[];
}

/** Before the page's first navigation, starts guard (c)'s record of the mutations inside every
 *  thread the pane draws. Each record is named by what it touched, never by a position, so two
 *  runs whose tasks fall in different batches still name the same records. */
export async function recordDraws(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const named = (node: Node): string => {
      if (!(node instanceof Element)) {
        return `${node.nodeName}:${(node.nodeValue ?? "").replace(/\s+/g, " ").trim().slice(0, 40)}`;
      }
      const parts = [node.localName];
      for (const attribute of [
        "elementtiming",
        "data-inbox-thread",
        "data-inbox-thread-turn",
        "data-language",
        "data-snippet-part",
        "data-inbox-open-text",
        "data-markdown-pending",
        "role",
        "class",
      ]) {
        const value = node.getAttributeNode(attribute)?.value;
        if (value !== undefined) parts.push(`${attribute}=${value}`);
      }
      const turn = node.closest("[data-inbox-thread-turn]");
      const inTurn = turn?.getAttributeNode("data-inbox-thread-turn")?.value;
      if (inTurn !== undefined) parts.push(`in=${inTurn}`);
      return parts.join(" ");
    };
    const records: string[] = [];
    Reflect.set(window, "__draws", records);
    new MutationObserver((batch) => {
      for (const record of batch) {
        const target =
          record.target instanceof Element ? record.target : record.target.parentElement;
        if (target?.closest('[data-testid="inbox-pane"] [data-inbox-thread]') == null) continue;
        records.push(
          JSON.stringify({
            added: [...record.addedNodes].map(named),
            attribute: record.attributeName,
            removed: [...record.removedNodes].map(named),
            target: named(record.target),
            type: record.type,
          })
        );
      }
    }).observe(document, { attributes: true, characterData: true, childList: true, subtree: true });
  });
}

/** Takes one checkpoint of guard (c)'s script and starts the next record. */
export function checkpoint(page: Page, name: string): Promise<Checkpoint> {
  return page.evaluate((name) => {
    const pane = document.querySelector('[data-testid="inbox-pane"]');
    if (pane === null) throw new Error("the Inbox pane is absent at a checkpoint");
    const serialize = (node: Node): string => {
      if (node.nodeType === Node.TEXT_NODE) return JSON.stringify(node.nodeValue ?? "");
      if (!(node instanceof Element)) return "";
      if (node.localName === "time") return "<time>";
      if (node.localName === "svg") {
        return `<svg ${node.getAttributeNode("viewBox")?.value ?? ""} ${node.querySelectorAll("*").length}>`;
      }
      const attributes = [...node.attributes]
        .map((attribute) => `${attribute.name}=${JSON.stringify(attribute.value)}`)
        .sort()
        .join(" ");
      return `<${node.localName} ${attributes}>${[...node.childNodes].map(serialize).join("")}</${node.localName}>`;
    };
    const host = window as Window & { __drawSeq?: WeakMap<Element, number>; __drawNext?: number };
    host.__drawSeq ??= new WeakMap();
    const sequence = host.__drawSeq;
    const holders = [...pane.querySelectorAll("[elementtiming]")].map((holder) => {
      let number = sequence.get(holder);
      if (number === undefined) {
        number = host.__drawNext ?? 0;
        host.__drawNext = number + 1;
        sequence.set(holder, number);
      }
      return `${number} ${holder.localName} ${holder.getAttributeNode("elementtiming")?.value}`;
    });
    const path = (node: Node | null): string => {
      const steps: number[] = [];
      for (let at = node; at !== null && at !== pane; at = at.parentNode) {
        const parent: Node | null = at.parentNode;
        if (parent === null) return "outside the pane";
        steps.unshift([...parent.childNodes].indexOf(at as ChildNode));
      }
      return steps.join("/");
    };
    const selection = getSelection();
    const active = document.activeElement;
    const records = (Reflect.get(window, "__draws") as string[]).splice(0);
    return {
      dom: serialize(pane),
      focus:
        active === null
          ? "none"
          : `${active.localName} ${active.getAttributeNode("aria-label")?.value ?? ""} ${path(active)}`,
      holders,
      name,
      records: records.sort(),
      scroll: [
        ...pane.querySelectorAll(
          "[data-inbox-pane-scroller], pre, table, .dispatch-mermaid-preview"
        ),
      ].flatMap((scroller) => [scroller.scrollTop, scroller.scrollLeft]),
      selection:
        selection === null || selection.rangeCount === 0
          ? "none"
          : JSON.stringify([
              path(selection.anchorNode),
              selection.anchorOffset,
              path(selection.focusNode),
              selection.focusOffset,
              (selection as Selection & { direction?: string }).direction ?? "",
              selection.toString(),
            ]),
    };
  }, name);
}

/** React's `useId` tokens (`_r_1f_`, and the older `«r1f»` and `:r1f:`), whose counter follows the
 *  order components mount in: a read that lands earlier in one run mounts a stand-in the other run
 *  never mounts, and every later token shifts. */
const USE_ID = /_r_[0-9a-z]+_|«r[0-9a-z]+»|:r[0-9a-z]+:/g;

/** What a `recordDraws` record of a write to an element's `style` attribute holds. */
const STYLE_RECORD = '"attribute":"style"';

/** `point` with each `useId` token named by its order of first appearance in the checkpoint: the
 *  DOM, the focus, the holders and the selection first, then the records in the order of their
 *  words with every token masked, so neither the order components mounted in nor the order the
 *  records arrived in names a token. An identifier keeps its prefix, its generation and its thread
 *  as they are. */
function withIdsInOrder(point: Checkpoint): Checkpoint {
  const order = new Map<string, string>();
  const rename = (text: string) =>
    text.replace(USE_ID, (token) => {
      let name = order.get(token);
      if (name === undefined) {
        name = `«id${order.size + 1}»`;
        order.set(token, name);
      }
      return name;
    });
  const dom = rename(point.dom);
  const focus = rename(point.focus);
  const holders = point.holders.map(rename);
  const selection = rename(point.selection);
  const masked = (record: string) => record.replace(USE_ID, "«id»");
  const records = point.records
    .map((record) => ({ masked: masked(record), record }))
    .sort((one, other) => (one.masked < other.masked ? -1 : one.masked > other.masked ? 1 : 0))
    .map(({ record }) => rename(record))
    .sort()
    // A style write is layout work, a table cell's line width or a scroller's, and how many of
    // them a reselection's swap makes on one element follows how its changes fall into frames, so
    // two unarmed runs of one script can differ in that count: equal style records count once. A
    // tag or a draw is a node or another attribute, and each of those still counts.
    .filter(
      (record, index, sorted) => !(record.includes(STYLE_RECORD) && record === sorted[index - 1])
    );
  return { dom, focus, holders, name: point.name, records, scroll: point.scroll, selection };
}

/** Where two runs of guard (c)'s script part: each checkpoint's part that differs, with the first
 *  place it differs, once each run's `useId` tokens are named by their order of appearance. */
export function checkpointDifferences(
  firstRun: readonly Checkpoint[],
  secondRun: readonly Checkpoint[]
): string[] {
  const first = firstRun.map(withIdsInOrder);
  const second = secondRun.map(withIdsInOrder);
  const parts = ["dom", "holders", "records", "selection", "focus", "scroll"] as const;
  const found: string[] = [];
  if (first.length !== second.length)
    found.push(`${first.length} against ${second.length} checkpoints`);
  for (const [index, one] of first.entries()) {
    const other = second[index];
    if (other === undefined) break;
    for (const part of parts) {
      const a = JSON.stringify(one[part]);
      const b = JSON.stringify(other[part]);
      if (a === b) continue;
      let at = 0;
      while (at < a.length && a[at] === b[at]) at += 1;
      found.push(
        `${one.name} ${part}: ${a.slice(Math.max(0, at - 60), at + 120)} | ${b.slice(Math.max(0, at - 60), at + 120)}`
      );
    }
  }
  return found;
}
