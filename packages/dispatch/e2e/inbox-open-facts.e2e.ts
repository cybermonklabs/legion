/** The seven Chromium facts the Inbox open's end rule rests on. Each row tags its text holders with
 *  `elementtiming` before their first paint and reads Chromium's own Element Timing entries:
 *  (1) an element removed and inserted again, and one moved with `moveBefore`, each get a new
 *  entry and an insertion record; (2) an element painted below its scroller's fold gets an entry
 *  with an empty intersection, and none when scrolled into view; (3) a text holder attached whole
 *  gets one entry that covers all its lines; (4) a table cell outside its table's sideways
 *  scroller gets an empty entry or none, and the in-view rule calls it not in view; (5) a keyed
 *  inner text box in a link or a button gets an entry of its own after a swap and draws as the
 *  words in the control do, and the candidate's byline lines (cut by their host, or wrapping in a
 *  turn head) draw as main's, read from element screenshots in the app's own CSS, and keep main's
 *  height and baseline under a coarse pointer too; (6) a list item whose border box reaches 1 px
 *  into its scroller's view, with none of its text, gets an empty intersection, one whose text
 *  reaches in gets a non-empty one, and the in-view rule calls them out of view and in view; (7)
 *  under a controlled frame schedule (`HeadlessExperimental.beginFrame`), an element painted out
 *  of view that the page's layout moves into view is presented in the frame whose entries the end
 *  rule reads for it: the frame its entering-view record falls in, which holds the paint of the
 *  element whose insertion moved it, or of a picture above it whose load moved it where the column
 *  does not anchor its scroll (where it does, the element keeps its place), while a move with no
 *  element painted in its frame, or a reader's scroll, leaves that frame no entry of its own. A
 *  row that cannot decide its fact fails and says why. A last row decides that an inline name made
 *  positioned (`position: relative`), in a turn head whose line wraps, gets an entry of its own that
 *  covers its words, which its block's entry then leaves out, and records, deciding nothing, what a
 *  plain inline name and one with `will-change` get. Each row writes what it saw, with the Chromium
 *  version, to its JSON in its output directory and prints it; the fifth also attaches its
 *  screenshots.
 *
 *  @stack real Chromium's own paint entries and drawing, which no recording replays. The two
 *  rows of the fifth fact sign in and draw over the app's own page, for the app's built style
 *  sheet; every other row's page is answered by a route. */
import { writeFileSync } from "node:fs";
import { crc32, deflateSync } from "node:zlib";

import { chromium } from "@playwright/test";
import {
  AGENT_SPAN_CLASS,
  BYLINE_LINK_GROUP,
  BYLINE_TAIL_ATTRIBUTE,
  CUT_LINE_HOST,
  CUT_LINE_INK_MUTED,
  CUT_LINE_INK_MUTED_STRONG,
  CUT_LINE_WORDS,
  INLINE_LINK_CLASS,
  LINK_CLASS,
  LINK_WORDS_CLASS,
  MARK_CLASS,
  NAME_BOX_CLASS,
  WRAPPING_NAME_CLASS,
} from "../web/src/features/refs/byline-classes";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenInView } from "../web/src/lib/inbox-open-end";
import { textMutedOnCanvas } from "../web/src/theme/classes";
import {
  liveDotBg,
  secondaryButtonBorder,
  textMutedOnSurfaceMuted,
} from "../web/src/theme/shell-classes";
import { decodePaintPNG, type PaintImage } from "./acceptance/inbox-thread-parity-compare";
import { chromiumLaunch } from "./chromium-network";
import { PAINT_BROWSER_FLAGS, PAINT_FRAME_INTERVAL_MS } from "./inbox-thread-parity-snapshot";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

test.describe.configure({ retries: 0 });
test.use({ signedIn: false });

const ENTRY_WAIT_MS = 5_000;

const FACT_ORIGIN = "http://inbox-open-facts.test";

interface ElementTimingEntry extends PerformanceEntry {
  readonly element: Element | null;
  readonly identifier: string;
  readonly intersectionRect: DOMRectReadOnly;
  readonly paintTime?: number;
  readonly presentationTime?: number | null;
  readonly renderTime: number;
}

interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

interface Paint {
  readonly connected: boolean | null;
  readonly deliveredAt: number;
  readonly element: string | null;
  readonly identifier: string;
  readonly intersectionRect: Box;
  readonly paintTime: number | null;
  readonly presentationTime: number | null;
  readonly renderTime: number;
  readonly startTime: number;
}

interface Insertion {
  readonly added: string[];
  readonly removed: string[];
  readonly step: string;
  readonly target: string;
}

interface FactProbe {
  readonly supported: boolean;
  step: string;
  box(target: Element | Range): Box;
  byId(id: string): HTMLElement;
  clip(element: Element): Box;
  empty(paint: Paint): boolean;
  inView(element: Element): boolean;
  inserted(element: Element, step: string): boolean;
  insertions(): Insertion[];
  make(tag: string, identifier: string | null, text: string, className?: string): HTMLElement;
  paintedAs(identifier: string, element: Element): boolean;
  paints(identifier: string): Paint[];
  settle(name: string): Promise<boolean>;
  take(): void;
}

declare global {
  interface Window {
    __inboxOpenFacts?: FactProbe;
    __moveFacts?: MoveFacts;
  }
}

function installProbe({ inViewSource, waitMs }: { inViewSource: string; waitMs: number }): void {
  const toBox = (rect: DOMRectReadOnly): Box => ({
    bottom: rect.bottom,
    height: rect.height,
    left: rect.left,
    right: rect.right,
    top: rect.top,
    width: rect.width,
  });
  const describe = (node: Node): string => {
    if (!(node instanceof Element)) return node.nodeName.toLowerCase();
    const id = node.id === "" ? "" : `#${node.id}`;
    const timing = node.getAttribute("elementtiming");
    return `${node.tagName.toLowerCase()}${id}${timing === null ? "" : `[elementtiming=${timing}]`}`;
  };
  const painted: Paint[] = [];
  const paintedElements: (Element | null)[] = [];
  const supported = PerformanceObserver.supportedEntryTypes.includes("element");
  if (supported) {
    new PerformanceObserver((list) => {
      const deliveredAt = performance.now();
      for (const entry of list.getEntries() as ElementTimingEntry[]) {
        painted.push({
          connected: entry.element === null ? null : entry.element.isConnected,
          deliveredAt,
          element: entry.element === null ? null : describe(entry.element),
          identifier: entry.identifier,
          intersectionRect: toBox(entry.intersectionRect),
          paintTime: entry.paintTime ?? null,
          presentationTime: entry.presentationTime ?? null,
          renderTime: entry.renderTime,
          startTime: entry.startTime,
        });
        paintedElements.push(entry.element);
      }
    }).observe({ buffered: true, type: "element" });
  }
  const stage = document.getElementById("stage");
  if (stage === null) throw new Error("the fact's page has no #stage");
  const log: { readonly record: MutationRecord; readonly step: string }[] = [];
  const watcher = new MutationObserver((records) => {
    for (const record of records) log.push({ record, step: probe.step });
  });
  watcher.observe(stage, { childList: true, subtree: true });
  const paints = (identifier: string): Paint[] =>
    painted.filter((paint) => paint.identifier === identifier);
  const until = async (holds: () => boolean): Promise<boolean> => {
    const start = performance.now();
    while (!holds()) {
      if (performance.now() - start > waitMs) return false;
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      await promise;
    }
    return true;
  };
  const make = (
    tag: string,
    identifier: string | null,
    text: string,
    className?: string
  ): HTMLElement => {
    const element = document.createElement(tag);
    if (identifier !== null) element.setAttribute("elementtiming", identifier);
    if (className !== undefined) element.className = className;
    element.textContent = text;
    return element;
  };
  const sentinel = async (identifier: string): Promise<boolean> => {
    const element = make("div", identifier, identifier);
    element.style.cssText =
      "position: fixed; right: 8px; bottom: 8px; z-index: 2147483647; font-size: 12px; background: #fff;";
    document.body.append(element);
    return until(() => paints(identifier).length > 0);
  };
  const probe: FactProbe = {
    box: (target) => toBox(target.getBoundingClientRect()),
    byId: (id) => {
      const element = document.getElementById(id);
      if (element === null) throw new Error(`the fact's page has no #${id}`);
      return element;
    },
    clip: (element) => {
      const outer = element.getBoundingClientRect();
      const left = outer.left + element.clientLeft;
      const top = outer.top + element.clientTop;
      return {
        bottom: top + element.clientHeight,
        height: element.clientHeight,
        left,
        right: left + element.clientWidth,
        top,
        width: element.clientWidth,
      };
    },
    empty: (paint) => paint.intersectionRect.width <= 0 || paint.intersectionRect.height <= 0,
    inView: new Function(`return (${inViewSource});`)() as (element: Element) => boolean,
    inserted: (element, step) =>
      log.some(
        (entry) =>
          entry.step === step &&
          [...entry.record.addedNodes].some((node) => node === element || node.contains(element))
      ),
    insertions: () =>
      log.map(({ record, step }) => ({
        added: [...record.addedNodes].map(describe),
        removed: [...record.removedNodes].map(describe),
        step,
        target: describe(record.target),
      })),
    make,
    paintedAs: (identifier, element) =>
      painted.some(
        (paint, index) => paint.identifier === identifier && paintedElements[index] === element
      ),
    paints,
    settle: async (name) => {
      const first = await sentinel(`${name}-a`);
      for (let frame = 0; frame < 2; frame += 1) {
        const { promise, resolve } = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        await promise;
      }
      const second = await sentinel(`${name}-b`);
      return first && second;
    },
    step: "load",
    supported,
    take: () => {
      for (const record of watcher.takeRecords()) log.push({ record, step: probe.step });
    },
  };
  window.__inboxOpenFacts = probe;
}

async function openFact(page: Page, fact: string, style: string, body: string): Promise<void> {
  const html = [
    "<!doctype html>",
    '<html lang="en"><head><meta charset="utf-8"><title>Inbox open facts</title><style>',
    "html, body { margin: 0; }",
    "body { font-family: sans-serif; font-size: 16px; color: #111; background: #fff; }",
    style,
    `</style></head><body><main id="stage">${body}</main></body></html>`,
  ].join("\n");
  await page.route(`${FACT_ORIGIN}/**`, (route) =>
    route.fulfill({ body: html, contentType: "text/html; charset=utf-8" })
  );
  await page.goto(`${FACT_ORIGIN}/${fact}`);
  await page.evaluate(installProbe, {
    inViewSource: inboxOpenInView.toString(),
    waitMs: ENTRY_WAIT_MS,
  });
}

async function report(
  testInfo: TestInfo,
  browser: Browser,
  fact: string,
  observed: unknown
): Promise<string> {
  const chromium = browser.version();
  const path = testInfo.outputPath(`${fact}.json`);
  writeFileSync(path, `${JSON.stringify({ chromium, fact, observed }, null, 2)}\n`);
  await testInfo.attach(fact, { contentType: "application/json", path });
  console.log(`inbox-open-facts ${fact}, Chromium ${chromium}: ${JSON.stringify(observed)}`);
  return chromium;
}

function expectDecidable(
  chromium: string,
  fact: string,
  observed: { supported: boolean; settled: Record<string, boolean> }
): void {
  expect(
    observed.supported,
    `Chromium ${chromium} has no Element Timing ("element" is not among PerformanceObserver.supportedEntryTypes), so ${fact} cannot be decided`
  ).toBe(true);
  expect(
    Object.entries(observed.settled)
      .filter(([, settled]) => !settled)
      .map(([name]) => name),
    `Chromium ${chromium} made no entry for these sentinels within ${ENTRY_WAIT_MS} ms of their insertion, so ${fact} cannot be decided`
  ).toEqual([]);
}

const REINSERTED = ["fact1-again", "fact1-again-nested"] as const;
const MOVED = ["fact1-moved", "fact1-moved-nested"] as const;

test("fact 1: an element removed and inserted again, and one moved with moveBefore, each get a new entry after the move and an insertion record", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "fact-1",
    "section { padding: 8px; } p { margin: 0 0 8px; }",
    '<section id="from"></section><section id="to"></section>'
  );
  const observed = await page.evaluate(async () => {
    const facts = window.__inboxOpenFacts;
    if (facts === undefined) throw new Error("the fact probe is not on the page");
    const from = facts.byId("from");
    const to = facts.byId("to");
    const hosted = (identifier: string, text: string): [HTMLElement, HTMLElement] => {
      const host = document.createElement("div");
      const body = facts.make("p", identifier, text);
      host.append(body);
      return [host, body];
    };
    const again = facts.make("p", "fact1-again", "A body that is removed and inserted again.");
    const [againHost, againNested] = hosted(
      "fact1-again-nested",
      "A body inside a host that is removed and inserted again."
    );
    const moved = facts.make("p", "fact1-moved", "A body that is moved with moveBefore.");
    const [movedHost, movedNested] = hosted(
      "fact1-moved-nested",
      "A body inside a host that is moved with moveBefore."
    );
    facts.step = "press";
    from.append(again, againHost, moved, movedHost);
    facts.take();
    const first = await facts.settle("fact1-first");

    facts.step = "removed and inserted again";
    const reinsertedAt = performance.now();
    again.remove();
    to.append(again);
    againHost.remove();
    to.append(againHost);
    facts.take();

    const moveBefore = (
      Element.prototype as Element & {
        moveBefore?: (this: Element, node: Node, child: Node | null) => void;
      }
    ).moveBefore;
    facts.step = "moved with moveBefore";
    const movedAt = performance.now();
    if (moveBefore !== undefined) {
      moveBefore.call(to, moved, null);
      moveBefore.call(to, movedHost, null);
    }
    facts.take();
    const moves = await facts.settle("fact1-moves");

    const read = (element: HTMLElement, step: string, at: number) => {
      const paints = facts.paints(element.getAttribute("elementtiming") ?? "");
      return {
        insertedAtPress: facts.inserted(element, "press"),
        insertedByMove: facts.inserted(element, step),
        movedAt: at,
        paints,
        paintsAfterMove: paints.filter((paint) => paint.renderTime > at).length,
        paintsBeforeMove: paints.filter((paint) => paint.renderTime <= at).length,
        section: element.closest("section")?.id ?? null,
        step,
      };
    };
    return {
      cases: {
        "fact1-again": read(again, "removed and inserted again", reinsertedAt),
        "fact1-again-nested": read(againNested, "removed and inserted again", reinsertedAt),
        "fact1-moved": read(moved, "moved with moveBefore", movedAt),
        "fact1-moved-nested": read(movedNested, "moved with moveBefore", movedAt),
      },
      insertions: facts.insertions(),
      moveBefore: typeof moveBefore === "function",
      settled: { first, moves },
      supported: facts.supported,
    };
  });
  const chromium = await report(testInfo, browser, "fact-1", observed);
  expectDecidable(chromium, "fact 1", observed);
  for (const identifier of [...REINSERTED, ...MOVED]) {
    expect(
      observed.cases[identifier].paintsBeforeMove,
      `Chromium ${chromium} made no entry for ${identifier} at its first attach, so fact 1 cannot be decided`
    ).toBeGreaterThan(0);
  }
  const expectMoved = (identifier: (typeof REINSERTED | typeof MOVED)[number]): void => {
    const seen = observed.cases[identifier];
    expect
      .soft(
        seen.insertedAtPress,
        `the MutationObserver observing from the press recorded no insertion of ${identifier} at its first attach`
      )
      .toBe(true);
    expect
      .soft(
        seen.insertedByMove,
        `the MutationObserver recorded no addedNodes record holding ${identifier} when it was ${seen.step}`
      )
      .toBe(true);
    expect
      .soft(
        seen.paintsAfterMove,
        `Chromium ${chromium} made no entry for ${identifier} after it was ${seen.step}: its entries' render times are ${JSON.stringify(seen.paints.map((paint) => paint.renderTime))}, the move was at ${seen.movedAt}`
      )
      .toBeGreaterThan(0);
  };
  for (const identifier of REINSERTED) expectMoved(identifier);
  expect(
    observed.moveBefore,
    `Element.prototype.moveBefore is absent in Chromium ${chromium}, so the move moveThreadHost makes when the browser has it cannot be checked, and fact 1 fails`
  ).toBe(true);
  for (const identifier of MOVED) expectMoved(identifier);
});

test("fact 2: an element painted below its scroller's fold gets an entry with an empty intersection, and none when it is scrolled into view", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "fact-2",
    [
      "#scroller { position: absolute; left: 16px; top: 16px; width: 420px; height: 120px;",
      "  overflow: auto; border: 1px solid #888; }",
      "#scroller p { margin: 0; padding: 4px 8px; }",
      ".fold { height: 320px; } .tail { height: 40px; }",
    ].join("\n"),
    '<div id="scroller"></div>'
  );
  const observed = await page.evaluate(async () => {
    const facts = window.__inboxOpenFacts;
    if (facts === undefined) throw new Error("the fact probe is not on the page");
    const scroller = facts.byId("scroller");
    const above = facts.make("p", "fact2-above", "A line inside the scroller's view.");
    const below = facts.make("p", "fact2-below", "A line painted below the scroller's fold.");
    facts.step = "attach";
    scroller.append(
      above,
      facts.make("div", null, "", "fold"),
      below,
      facts.make("div", null, "", "tail")
    );
    facts.take();
    const view = facts.clip(scroller);
    const before = facts.box(below);
    const inViewBefore = facts.inView(below);
    const painted = await facts.settle("fact2-paint");

    const scrolledAt = performance.now();
    scroller.scrollTop = scroller.scrollHeight;
    const scrolled = await facts.settle("fact2-scroll");
    const after = facts.box(below);
    const belowPaints = facts.paints("fact2-below");
    return {
      above: facts.paints("fact2-above"),
      after,
      before,
      below: belowPaints,
      belowFoldInsideWindow:
        before.top >= view.bottom &&
        before.top >= 0 &&
        before.left >= 0 &&
        before.bottom <= innerHeight &&
        before.right <= innerWidth,
      emptyBeforeScroll: belowPaints.filter(
        (paint) => paint.renderTime <= scrolledAt && facts.empty(paint)
      ).length,
      inViewAfter: facts.inView(below),
      inViewBefore,
      intoView: after.top >= view.top && after.bottom <= view.bottom,
      nonEmptyAbove: facts.paints("fact2-above").filter((paint) => !facts.empty(paint)).length,
      paintsAfterScroll: belowPaints.filter((paint) => paint.renderTime > scrolledAt).length,
      paintsBeforeScroll: belowPaints.filter((paint) => paint.renderTime <= scrolledAt).length,
      scrollTop: scroller.scrollTop,
      scrolledAt,
      settled: { painted, scrolled },
      supported: facts.supported,
      view,
      window: { height: innerHeight, width: innerWidth },
    };
  });
  const chromium = await report(testInfo, browser, "fact-2", observed);
  expectDecidable(chromium, "fact 2", observed);
  expect(
    observed.above.length,
    `Chromium ${chromium} made no entry for the line inside the scroller's view, so fact 2 cannot be decided`
  ).toBeGreaterThan(0);
  expect
    .soft(
      observed.belowFoldInsideWindow,
      "the line below the fold is not wholly below the scroller's view and inside the window"
    )
    .toBe(true);
  expect
    .soft(observed.nonEmptyAbove, "the line inside the scroller's view got an empty intersection")
    .toBeGreaterThan(0);
  expect
    .soft(
      observed.paintsBeforeScroll,
      `Chromium ${chromium} made no entry for the line it painted below the scroller's fold`
    )
    .toBeGreaterThan(0);
  expect
    .soft(
      observed.emptyBeforeScroll,
      "an entry of the line painted below the fold has a non-empty intersection"
    )
    .toBe(observed.paintsBeforeScroll);
  expect.soft(observed.intoView, "the scroll did not bring the line into the view").toBe(true);
  expect
    .soft(
      observed.paintsAfterScroll,
      `Chromium ${chromium} made a later entry for the line when it was scrolled into view`
    )
    .toBe(0);
});

const WHOLE_HOLDER =
  "A text holder that its owner attaches whole, in one task, holds every one of its words when " +
  "Chromium first paints it. So the one entry Chromium makes for the holder covers each of its " +
  "lines, from the first word of the paragraph to the last one, and the clock can stop on it.";
const FIRST_HALF =
  "A holder whose words arrive in two tasks is painted first with half of them, and Chromium " +
  "makes its one entry for the holder then.";
const SECOND_HALF =
  " When the rest of its words attach after that paint, the paragraph grows by more lines, and " +
  "Chromium makes no second entry for it, so the one entry it made shows the first half alone.";

test("fact 3: a text holder attached whole gets one entry that covers all its lines, and one attached in two tasks an entry of its first part alone", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "fact-3",
    "#column { width: 440px; padding: 16px; } #column p { margin: 0 0 24px; }",
    '<div id="column"></div>'
  );
  const observed = await page.evaluate(
    async ({ first, rest, whole }) => {
      const facts = window.__inboxOpenFacts;
      if (facts === undefined) throw new Error("the fact probe is not on the page");
      const column = facts.byId("column");
      const lines = (element: Element): number => {
        const range = document.createRange();
        range.selectNodeContents(element);
        return new Set([...range.getClientRects()].map((rect) => Math.round(rect.top))).size;
      };

      facts.step = "whole";
      const holder = facts.make("p", "fact3-whole", whole);
      column.append(holder);
      facts.take();
      const wholePainted = await facts.settle("fact3-whole-paint");

      facts.step = "first half";
      const halves = facts.make("p", "fact3-halves", first);
      column.append(halves);
      facts.take();
      const firstPainted = await facts.settle("fact3-first-paint");
      const firstBox = facts.box(halves);
      const firstLines = lines(halves);

      facts.step = "second half";
      const restAt = performance.now();
      halves.append(document.createTextNode(rest));
      facts.take();
      const restPainted = await facts.settle("fact3-rest-paint");

      const wholeBox = facts.box(holder);
      const wholeEntry = facts.paints("fact3-whole")[0] ?? null;
      const halvesBox = facts.box(halves);
      const halvesEntry = facts.paints("fact3-halves")[0] ?? null;
      return {
        halves: {
          box: halvesBox,
          entryHeightAgainstFirst:
            halvesEntry === null
              ? null
              : Math.abs(halvesEntry.intersectionRect.height - firstBox.height),
          entryShortOfWhole:
            halvesEntry === null ? null : halvesBox.height - halvesEntry.intersectionRect.height,
          firstBox,
          firstLines,
          lines: lines(halves),
          paints: facts.paints("fact3-halves"),
          paintsAfterRest: facts.paints("fact3-halves").filter((paint) => paint.renderTime > restAt)
            .length,
          restAt,
        },
        settled: { firstPainted, restPainted, wholePainted },
        supported: facts.supported,
        whole: {
          box: wholeBox,
          entryHeightAgainstBox:
            wholeEntry === null
              ? null
              : Math.abs(wholeEntry.intersectionRect.height - wholeBox.height),
          insideWindow:
            wholeBox.top >= 0 &&
            wholeBox.left >= 0 &&
            wholeBox.bottom <= innerHeight &&
            wholeBox.right <= innerWidth,
          lines: lines(holder),
          paints: facts.paints("fact3-whole"),
        },
        window: { height: innerHeight, width: innerWidth },
      };
    },
    { first: FIRST_HALF, rest: SECOND_HALF, whole: WHOLE_HOLDER }
  );
  const chromium = await report(testInfo, browser, "fact-3", observed);
  expectDecidable(chromium, "fact 3", observed);
  expect(
    observed.whole.paints.length,
    `Chromium ${chromium} made no entry for the holder attached whole, so fact 3 cannot be decided`
  ).toBeGreaterThan(0);
  expect(
    observed.halves.paints.length,
    `Chromium ${chromium} made no entry for the holder attached in two tasks, so fact 3 cannot be decided`
  ).toBeGreaterThan(0);
  expect
    .soft(observed.whole.lines, "the holder attached whole does not run over several lines")
    .toBeGreaterThanOrEqual(3);
  expect
    .soft(observed.whole.insideWindow, "the holder attached whole is not wholly inside the window")
    .toBe(true);
  expect
    .soft(observed.whole.paints.length, "the holder attached whole got more than one entry")
    .toBe(1);
  expect
    .soft(
      observed.whole.entryHeightAgainstBox ?? Number.POSITIVE_INFINITY,
      "the entry of the holder attached whole does not cover its box within 2 px of its height"
    )
    .toBeLessThanOrEqual(2);
  expect
    .soft(
      observed.halves.lines,
      "the second half added no line to the holder attached in two tasks"
    )
    .toBeGreaterThan(observed.halves.firstLines);
  expect
    .soft(observed.halves.paints.length, "the holder attached in two tasks got more than one entry")
    .toBe(1);
  expect
    .soft(
      observed.halves.paintsAfterRest,
      `Chromium ${chromium} made a second entry when the rest of the holder's words attached`
    )
    .toBe(0);
  expect
    .soft(
      observed.halves.entryHeightAgainstFirst ?? Number.POSITIVE_INFINITY,
      "the entry of the holder attached in two tasks does not match its first part's height within 2 px"
    )
    .toBeLessThanOrEqual(2);
  expect
    .soft(
      observed.halves.entryShortOfWhole ?? Number.NEGATIVE_INFINITY,
      "the entry of the holder attached in two tasks covers its whole box, not its first part alone"
    )
    .toBeGreaterThan(2);
});

const FACT_4_SCROLL_LEFT = 600;

test("fact 4: a table cell outside its table's sideways scroller gets an entry with an empty intersection or none, and the in-view rule calls it not in view", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "fact-4",
    [
      "#wrap { position: absolute; left: 800px; top: 40px; width: 320px; overflow-x: auto; }",
      "#wrap table { border-collapse: collapse; border-spacing: 0; table-layout: fixed;",
      "  width: 2400px; }",
      "#wrap td { width: 200px; padding: 4px 0; white-space: nowrap; }",
    ].join("\n"),
    ""
  );
  const observed = await page.evaluate(
    async ({ scrollLeft }) => {
      const facts = window.__inboxOpenFacts;
      if (facts === undefined) throw new Error("the fact probe is not on the page");
      const wrap = document.createElement("div");
      wrap.id = "wrap";
      const table = document.createElement("table");
      const identifiers = [null, "fact4-out", null, "fact4-in"];
      const cells = Array.from({ length: 12 }, (_, index) =>
        facts.make("td", identifiers[index] ?? null, `cell ${index + 1}`)
      );
      table.insertRow().append(...cells);
      wrap.append(table);
      facts.step = "attach";
      facts.byId("stage").append(wrap);
      wrap.scrollLeft = scrollLeft;
      facts.take();
      const scrolledTo = wrap.scrollLeft;
      const paintsAtScroll = facts.paints("fact4-out").length + facts.paints("fact4-in").length;
      const painted = await facts.settle("fact4-paint");

      const view = facts.clip(wrap);
      const [, outCell, , inCell] = cells;
      const out = facts.box(outCell);
      const inside = facts.box(inCell);
      const outPaints = facts.paints("fact4-out");
      const inPaints = facts.paints("fact4-in");
      return {
        inCell: {
          box: inside,
          inView: facts.inView(inCell),
          insideScroller:
            inside.left >= view.left &&
            inside.right <= view.right &&
            inside.top >= view.top &&
            inside.bottom <= view.bottom,
          nonEmpty: inPaints.filter((paint) => !facts.empty(paint)).length,
          paints: inPaints,
        },
        outCell: {
          box: out,
          inView: facts.inView(outCell),
          insideWindow:
            out.left >= 0 && out.top >= 0 && out.right <= innerWidth && out.bottom <= innerHeight,
          nonEmpty: outPaints.filter((paint) => !facts.empty(paint)).length,
          outsideScroller: out.right <= view.left || out.left >= view.right,
          paints: outPaints,
        },
        paintsAtScroll,
        scrolledTo,
        settled: { painted },
        supported: facts.supported,
        view,
        window: { height: innerHeight, width: innerWidth },
      };
    },
    { scrollLeft: FACT_4_SCROLL_LEFT }
  );
  const chromium = await report(testInfo, browser, "fact-4", observed);
  expectDecidable(chromium, "fact 4", observed);
  expect(
    observed.inCell.paints.length,
    `Chromium ${chromium} made no entry for the cell inside the scroller, so fact 4 cannot be decided`
  ).toBeGreaterThan(0);
  expect
    .soft(observed.scrolledTo, "the scroller did not take its scroll before the first paint")
    .toBe(FACT_4_SCROLL_LEFT);
  expect
    .soft(observed.paintsAtScroll, "a cell had an entry before the scroller took its scroll")
    .toBe(0);
  expect
    .soft(
      observed.outCell.outsideScroller,
      "the second cell is not wholly outside the scroller's box"
    )
    .toBe(true);
  expect.soft(observed.outCell.insideWindow, "the second cell is not inside the window").toBe(true);
  expect
    .soft(observed.inCell.insideScroller, "the fourth cell is not inside the scroller's box")
    .toBe(true);
  expect
    .soft(observed.inCell.nonEmpty, "the cell inside the scroller got an empty intersection")
    .toBeGreaterThan(0);
  expect
    .soft(
      observed.outCell.nonEmpty,
      `Chromium ${chromium} gave the cell outside the scroller an entry with a non-empty intersection`
    )
    .toBe(0);
  expect
    .soft(observed.outCell.inView, "inboxOpenInView calls the cell outside the scroller in view")
    .toBe(false);
  expect
    .soft(observed.inCell.inView, "inboxOpenInView calls the cell inside the scroller not in view")
    .toBe(true);
});

const MAIN_BYLINE = {
  agent: "min-w-0 [overflow-wrap:anywhere]",
  askedHost: "truncate min-w-0",
  askedLine:
    "flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full",
  askedText: "text-sm text-ink-muted-strong",
  dot: "shrink-0",
  link: "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline",
  mark: "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success",
  quoteHost: "min-w-0 truncate",
  quoteLine:
    "flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs border-line-strong text-ink-muted gap-1",
  time: "shrink-0",
  turnLine: "mb-1 flex flex-wrap items-center gap-x-2 text-xs text-ink-muted-strong",
} as const;

const CANDIDATE_BYLINE = {
  agent: AGENT_SPAN_CLASS,
  askedHost: `truncate min-w-0 ${CUT_LINE_HOST} ${CUT_LINE_INK_MUTED_STRONG}`,
  askedLine:
    "flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full",
  askedText: `text-sm ${textMutedOnSurfaceMuted}`,
  cutWords: CUT_LINE_WORDS,
  dot: "shrink-0",
  link: `${LINK_CLASS} ${INLINE_LINK_CLASS} ${BYLINE_LINK_GROUP}`,
  mark: `${MARK_CLASS} ${liveDotBg}`,
  nameBox: NAME_BOX_CLASS,
  plainLink: LINK_CLASS,
  quoteHost: `min-w-0 truncate ${CUT_LINE_HOST} ${CUT_LINE_INK_MUTED}`,
  quoteLine: `flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs ${secondaryButtonBorder} ${textMutedOnCanvas} gap-1`,
  tail: BYLINE_TAIL_ATTRIBUTE,
  textBox: INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  time: "shrink-0",
  turnLine: `mb-1 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurfaceMuted}`,
  words: { plain: LINK_WORDS_CLASS, underlined: `${LINK_WORDS_CLASS} underline` },
  wrappingName: WRAPPING_NAME_CLASS,
} as const;

type BylineForm = "base" | "candidate" | "control";

interface BylineCase {
  readonly after: readonly string[];
  readonly attribution: string;
  readonly cut: "name" | "tail" | "whole" | "wraps";
  readonly forms: readonly BylineForm[];
  readonly key: string;
  readonly line: "asked" | "quote" | "turn";
  readonly name: string;
  readonly width: number;
}

const LONG_NAME = "reviewer session whose title is much more than the header has room to show";

const BYLINE_CASES: readonly BylineCase[] = [
  {
    after: [],
    attribution: "",
    cut: "name",
    forms: ["base", "candidate", "control"],
    key: "asked-narrow",
    line: "asked",
    name: LONG_NAME,
    width: 260,
  },
  {
    after: [],
    attribution: "",
    cut: "whole",
    forms: ["base", "candidate", "control"],
    key: "asked-wide",
    line: "asked",
    name: LONG_NAME,
    width: 900,
  },
  {
    after: ["'s passage"],
    attribution: " (for alice)",
    cut: "name",
    forms: ["base", "candidate"],
    key: "quote-name",
    line: "quote",
    name: LONG_NAME,
    width: 220,
  },
  {
    after: ["'s passage", " · edited"],
    attribution: " (for owner)",
    cut: "tail",
    forms: ["base", "candidate"],
    key: "quote-tail",
    line: "quote",
    name: "reviewer",
    width: 250,
  },
  {
    after: [],
    attribution: "",
    cut: "wraps",
    forms: ["base", "candidate"],
    key: "turn",
    line: "turn",
    name: LONG_NAME,
    width: 300,
  },
];
const CUT_KEYS = BYLINE_CASES.filter(({ cut }) => cut === "name" || cut === "tail").map(
  ({ key }) => key
);
const QUOTE_KEYS = BYLINE_CASES.filter(({ line }) => line === "quote").map(({ key }) => key);

const CONTROL_CASES = [
  { box: NAME_BOX_CLASS, control: "a", name: "link-inline-block" },
  { box: "block", control: "a", name: "link-block" },
  { box: NAME_BOX_CLASS, control: "button", name: "button-inline-block" },
  { box: "block", control: "button", name: "button-block" },
] as const;
const CONTROL_WORDS = "Approve the plan and its two documents";

const SHOT_IDS = [
  ...BYLINE_CASES.flatMap(({ forms, key }) => forms.map((form) => `line-${form}-${key}`)),
  ...CONTROL_CASES.flatMap(({ control, name }) =>
    (control === "a" ? ["base", "candidate", "control"] : ["base", "candidate"]).map(
      (form) => `${name}-${form}`
    )
  ),
];

const CHANNEL_TOLERANCE = 32;
const DIFFERING_PIXELS = 8;
const INK_CONTRAST = 64;

async function openAppStage(page: Page): Promise<void> {
  await page.goto("/");
  await page.evaluate(() => {
    if (document.getElementById("stage") !== null) {
      throw new Error("the app's page holds a #stage of its own");
    }
    const stage = document.createElement("main");
    stage.id = "stage";
    stage.style.cssText =
      "position: fixed; inset: 0; z-index: 2147483646; overflow: hidden; background: var(--color-root-canvas);";
    document.body.append(stage);
  });
  await page.evaluate(installProbe, {
    inViewSource: inboxOpenInView.toString(),
    waitMs: ENTRY_WAIT_MS,
  });
}

async function drawBylines({
  candidate,
  cases,
  main,
}: {
  candidate: typeof CANDIDATE_BYLINE;
  cases: readonly BylineCase[];
  main: typeof MAIN_BYLINE;
}) {
  const facts = window.__inboxOpenFacts;
  if (facts === undefined) throw new Error("the fact probe is not on the page");
  const stage = facts.byId("stage");
  const leads = { asked: "Asked by ", quote: "Replying to ", turn: "" };
  const classesOf = (form: BylineForm) => (form === "base" ? main : candidate);

  const byline = ({ after, attribution, key, line, name, width }: BylineCase, form: BylineForm) => {
    const cut = form !== "base";
    const own = classesOf(form);
    const lineClasses = { asked: own.askedLine, quote: own.quoteLine, turn: own.turnLine };
    const hostClasses = { asked: own.askedHost, quote: own.quoteHost, turn: undefined };
    const row = facts.make(line === "turn" ? "p" : "span", null, "", lineClasses[line]);
    row.id = `fact5-line-${form}-${key}`;
    if (line === "asked") row.setAttribute("data-dispatch-ask-asked", "");
    const host = facts.make("span", null, "", hostClasses[line]);
    if (line === "asked") host.title = name;
    const lead = leads[line];
    if (lead !== "") host.append(cut ? facts.make("span", null, lead, candidate.cutWords) : lead);
    const agent = facts.make("span", null, "", own.agent);
    agent.setAttribute("data-agent-name", "fact5-session");
    agent.setAttribute("data-agent-state", "running");
    const mark = facts.make("span", null, "", own.mark);
    mark.setAttribute("role", "img");
    mark.setAttribute("aria-label", "Running");
    const link = facts.make("a", null, "", own.link);
    link.setAttribute("href", "#fact5-session");
    const text = document.createTextNode(name);
    let nameHolder: HTMLElement | null = null;
    if (cut) {
      nameHolder = facts.make(
        "span",
        form === "candidate" ? `fact5-name-${key}` : null,
        "",
        line === "turn" ? candidate.wrappingName : candidate.nameBox
      );
      nameHolder.setAttribute(candidate.textBox, "");
      const shown = facts.make(
        "span",
        null,
        "",
        form === "control" ? candidate.words.plain : candidate.words.underlined
      );
      shown.append(text);
      nameHolder.append(shown);
      link.append(nameHolder);
    } else {
      link.append(text);
    }
    agent.append(mark, link);
    const tails: HTMLElement[] = [];
    const follow = (parent: HTMLElement, words: readonly string[]): void => {
      if (words.length === 0) return;
      if (!cut) {
        parent.append(...words);
        return;
      }
      const tail = facts.make("span", null, "");
      tail.setAttribute(candidate.tail, "");
      tail.append(...words);
      parent.append(tail);
      tails.push(tail);
    };
    follow(agent, attribution === "" ? [] : [attribution]);
    host.append(agent);
    follow(host, after);
    let afterText: Text | null = null;
    if (line === "turn") {
      afterText = document.createTextNode(" · ");
      host.append(afterText, facts.make("time", null, "5 minutes ago"));
    }
    row.append(host);
    if (line === "asked") {
      const dot = facts.make("span", null, "·", own.dot);
      dot.setAttribute("aria-hidden", "true");
      const time = facts.make("span", null, "", own.time);
      time.append(facts.make("time", null, "5 minutes ago"));
      row.append(dot, time);
    }
    return { afterText, form, host, key, line, mark, nameHolder, row, tails, text, width };
  };

  facts.step = "bylines";
  const drawnBylines = cases.flatMap((bylineCase) =>
    bylineCase.forms.map((form) => byline(bylineCase, form))
  );
  for (const [index, placedByline] of drawnBylines.entries()) {
    const holder = facts.make(
      "div",
      null,
      "",
      placedByline.line === "asked" ? classesOf(placedByline.form).askedText : undefined
    );
    holder.style.cssText = `position: absolute; left: 16px; top: ${16 + index * 40}px; width: ${placedByline.width}px;`;
    holder.append(placedByline.row);
    stage.append(holder);
  }
  facts.take();
  await document.fonts.ready;
  const settled = await facts.settle("fact5-bylines");

  const layoutOf = (element: HTMLElement) => {
    const style = getComputedStyle(element);
    const computed = element.computedStyleMap();
    return {
      display: style.display,
      insets: Object.fromEntries(
        (["top", "right", "bottom", "left"] as const).map(
          (side) => [side, String(computed.get(side))] as const
        )
      ),
      isolation: style.isolation,
      position: style.position,
      rotate: style.rotate,
      scale: style.scale,
      transform: style.transform,
      translate: style.translate,
      willChange: style.willChange,
      zIndex: style.zIndex,
    };
  };

  const measure = ({
    afterText,
    host,
    mark,
    nameHolder,
    row,
    tails,
    text,
  }: (typeof drawnBylines)[number]) => {
    const holder = text.parentElement;
    if (holder === null) throw new Error("the byline's name stands in no element");
    const letters = (node: Text, from: number, to: number) => {
      const range = document.createRange();
      range.setStart(node, from);
      range.setEnd(node, to);
      return range;
    };
    const whole = document.createRange();
    whole.selectNodeContents(text);
    const ruler = new OffscreenCanvas(1, 1).getContext("2d");
    if (ruler === null) throw new Error("no 2d context to measure an ellipsis");
    const style = getComputedStyle(holder);
    ruler.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    const hostBox = facts.box(host);
    const hostClip = facts.clip(host);
    const inHost = (box: { bottom: number; left: number; right: number; top: number }) => ({
      bottom: box.bottom - hostBox.top,
      left: box.left - hostBox.left,
      right: box.right - hostBox.left,
      top: box.top - hostBox.top,
    });
    const boxClip = nameHolder === null ? null : facts.clip(nameHolder);
    const first = facts.box(letters(text, 0, 1));
    const markBox = facts.box(mark);
    const nameRects = [...whole.getClientRects()].map((rect) => inHost(rect));
    const tailWidths = tails.map((tail) => {
      const box = facts.box(tail);
      return Math.max(0, Math.min(box.right, hostClip.right) - Math.max(box.left, hostClip.left));
    });
    return {
      after: afterText === null ? null : inHost(facts.box(letters(afterText, 0, 1))),
      cutsItsName: nameHolder !== null && nameHolder.scrollWidth > nameHolder.clientWidth,
      ellipsisAdvance: ruler.measureText("…").width,
      first,
      host: hostClip,
      hostColor: getComputedStyle(host).color,
      hostHeight: hostBox.height,
      hostScrollWidth: host.scrollWidth,
      inHost: {
        baseline: first.bottom - hostBox.top,
        firstLeft: first.left - hostBox.left,
        markLeft: markBox.left - hostBox.left,
        markTop: markBox.top - hostBox.top,
      },
      line: facts.box(row),
      mark: markBox,
      nameEnd: facts.box(whole).right,
      nameLayout: nameHolder === null ? null : layoutOf(nameHolder),
      nameLines: new Set(nameRects.map((rect) => Math.round(rect.top))).size,
      nameRects,
      nameStartsInHost: first.left < hostClip.right - 1,
      tailWidths,
      visibleTails: tailWidths.filter((width) => width >= 1).length,
      wordsClipRight: Math.min(hostClip.right, boxClip?.right ?? Number.POSITIVE_INFINITY),
    };
  };

  return {
    bylines: Object.fromEntries(
      drawnBylines.map(
        (measured) => [`${measured.form}-${measured.key}`, measure(measured)] as const
      )
    ),
    names: Object.fromEntries(
      cases.map(({ key }) => {
        const paints = facts.paints(`fact5-name-${key}`);
        return [
          key,
          { nonEmpty: paints.filter((paint) => !facts.empty(paint)).length, paints },
        ] as const;
      })
    ),
    settled,
    supported: facts.supported,
    window: { height: innerHeight, width: innerWidth },
  };
}

function unruledClasses(): { missingClasses: string[]; unreadableSheets: string[] } {
  const stage = document.getElementById("stage");
  if (stage === null) throw new Error("the app's page has no stage");
  const selectors: string[] = [];
  const unreadableSheets: string[] = [];
  const walk = (rules: CSSRuleList): void => {
    for (const rule of rules) {
      if (rule instanceof CSSStyleRule) selectors.push(rule.selectorText);
      if (rule instanceof CSSGroupingRule) walk(rule.cssRules);
    }
  };
  for (const sheet of document.styleSheets) {
    try {
      walk(sheet.cssRules);
    } catch {
      unreadableSheets.push(sheet.href ?? "a sheet with no address");
    }
  }
  const ruled = selectors.join("\n");
  const tokens = new Set(
    [...stage.querySelectorAll("[class]")].flatMap((element) => [...element.classList])
  );
  return {
    missingClasses: [...tokens].filter((token) => !ruled.includes(`.${CSS.escape(token)}`)).sort(),
    unreadableSheets,
  };
}

// SLOW(>=2s): it signs in and loads the app's page for the app's own style sheet, and takes and
test("fact 5: a keyed inner text box in a link or a button gets an entry of its own and draws as the base form does, and the candidate's byline lines draw as main's, in the app's own CSS", async ({
  browser,
}, testInfo) => {
  const context = await asUser(browser, "alice", { viewport: { height: 720, width: 1280 } });
  try {
    const page = await context.newPage();
    await openAppStage(page);
    const built = await page.evaluate(drawBylines, {
      candidate: CANDIDATE_BYLINE,
      cases: BYLINE_CASES,
      main: MAIN_BYLINE,
    });
    const controlled = await page.evaluate(
      async ({ candidate, cases, main, words }) => {
        const facts = window.__inboxOpenFacts;
        if (facts === undefined) throw new Error("the fact probe is not on the page");
        const boxOf = (tag: string, box: string, identifier: string): HTMLElement => {
          const element = facts.make("span", identifier, "", box);
          element.setAttribute(candidate.textBox, "");
          element.append(
            tag === "a" ? facts.make("span", null, words, candidate.words.underlined) : words
          );
          return element;
        };
        const controlOf = (tag: string, label: string, className: string): HTMLElement => {
          const control = facts.make(tag, null, "");
          if (tag === "a") {
            control.className = className;
            control.setAttribute("href", `#fact5-${label}`);
          } else {
            control.setAttribute("type", "button");
          }
          return control;
        };
        facts.step = "controls";
        for (const [index, { box, control: tag, name: label }] of cases.entries()) {
          const baseControl = controlOf(tag, label, main.link);
          baseControl.append(words);
          const boxedControl = controlOf(tag, label, candidate.link);
          boxedControl.append(boxOf(tag, box, `fact5-${label}-1`));
          const forms: [string, number, HTMLElement, string][] = [
            ["base", 16, baseControl, main.askedText],
            ["candidate", 360, boxedControl, candidate.askedText],
          ];
          if (tag === "a") {
            const plain = controlOf(tag, label, candidate.plainLink);
            const plainBox = facts.make("span", null, "", box);
            plainBox.append(facts.make("span", null, words, candidate.words.plain));
            plain.append(plainBox);
            forms.push(["control", 704, plain, candidate.askedText]);
          }
          for (const [form, left, control, holderClass] of forms) {
            const holder = facts.make("div", null, "", holderClass);
            holder.id = `fact5-${label}-${form}`;
            holder.style.cssText = `position: absolute; left: ${left}px; top: ${520 + index * 48}px; width: 320px;`;
            holder.append(control);
            facts.byId("stage").append(holder);
          }
        }
        facts.take();
        const built = await facts.settle("fact5-controls");

        const controls = [];
        for (const { box, control: tag, name: label } of cases) {
          const control = facts.byId(`fact5-${label}-candidate`).firstElementChild;
          if (control === null) throw new Error(`the ${label} holder holds no control`);
          const next = boxOf(tag, box, `fact5-${label}-2`);
          facts.step = `swap ${label}`;
          const swappedAt = performance.now();
          control.firstElementChild?.remove();
          control.append(next);
          facts.take();
          const settled = await facts.settle(`fact5-${label}-swap`);
          const second = facts.paints(`fact5-${label}-2`);
          controls.push([
            label,
            {
              first: facts.paints(`fact5-${label}-1`),
              newBoxPainted: facts.paintedAs(`fact5-${label}-2`, next),
              second,
              secondAfterSwap: second.filter((paint) => paint.renderTime > swappedAt).length,
              settled,
              swappedAt,
            },
          ] as const);
        }
        return {
          controls: Object.fromEntries(controls),
          settled: {
            controls: built,
            ...Object.fromEntries(controls.map(([label, seen]) => [label, seen.settled] as const)),
          },
        };
      },
      {
        candidate: CANDIDATE_BYLINE,
        cases: CONTROL_CASES,
        main: MAIN_BYLINE,
        words: CONTROL_WORDS,
      }
    );
    const ruled = await page.evaluate(unruledClasses);

    await page.mouse.move(1272, 712);
    const shots: Record<string, string> = {};
    const shoot = async (id: string, element: string): Promise<void> => {
      const shot = await page.locator(`#fact5-${element}`).screenshot({ animations: "disabled" });
      const path = testInfo.outputPath(`fact-5-${id}.png`);
      writeFileSync(path, shot);
      await testInfo.attach(`fact-5-${id}`, { contentType: "image/png", path });
      shots[id] = shot.toString("base64");
    };
    for (const id of SHOT_IDS) await shoot(id, id);
    for (const key of QUOTE_KEYS) {
      for (const form of ["base", "candidate"] as const) {
        await page.locator(`#fact5-line-${form}-${key} a`).hover({ position: { x: 4, y: 4 } });
        await shoot(`hover-line-${form}-${key}`, `line-${form}-${key}`);
      }
    }
    await page.mouse.move(1272, 712);

    const drawn = await page.evaluate(
      async ({
        built,
        bylineCases,
        cases,
        contrast,
        cutKeys,
        quoteKeys,
        shots,
        slack,
        tolerance,
      }) => {
        const decode = async (base64: string): Promise<ImageData> => {
          const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
          const bitmap = await createImageBitmap(new Blob([bytes], { type: "image/png" }));
          const context = new OffscreenCanvas(bitmap.width, bitmap.height).getContext("2d");
          if (context === null) throw new Error("no 2d context to decode a shot");
          context.drawImage(bitmap, 0, 0);
          return context.getImageData(0, 0, bitmap.width, bitmap.height);
        };
        const images = new Map<string, ImageData>();
        for (const [id, base64] of Object.entries(shots)) images.set(id, await decode(base64));
        const image = (id: string): ImageData => {
          const found = images.get(id);
          if (found === undefined) throw new Error(`no shot ${id}`);
          return found;
        };
        const geometry = (key: string) => {
          const found = built.bylines[key];
          if (found === undefined) throw new Error(`no byline ${key}`);
          return found;
        };

        type Region = { readonly from: number; readonly name: string; readonly to: number };
        const compare = (a: string, b: string, regions: readonly Region[]) => {
          const first = image(a);
          const second = image(b);
          const sameSize = first.width === second.width && first.height === second.height;
          const byRegion: Record<string, number> = {};
          let differing = 0;
          let maxDifference = 0;
          let box: { bottom: number; left: number; right: number; top: number } | null = null;
          for (let y = 0; sameSize && y < first.height; y += 1) {
            for (let x = 0; x < first.width; x += 1) {
              const at = (y * first.width + x) * 4;
              let difference = 0;
              for (let channel = 0; channel < 4; channel += 1) {
                difference = Math.max(
                  difference,
                  Math.abs(first.data[at + channel] - second.data[at + channel])
                );
              }
              maxDifference = Math.max(maxDifference, difference);
              if (difference <= tolerance) continue;
              differing += 1;
              box =
                box === null
                  ? { bottom: y + 1, left: x, right: x + 1, top: y }
                  : {
                      bottom: Math.max(box.bottom, y + 1),
                      left: Math.min(box.left, x),
                      right: Math.max(box.right, x + 1),
                      top: Math.min(box.top, y),
                    };
              const region =
                regions.find((stretch) => x + 0.5 >= stretch.from && x + 0.5 < stretch.to)?.name ??
                "whole";
              byRegion[region] = (byRegion[region] ?? 0) + 1;
            }
          }
          return {
            a,
            b,
            differing,
            differingBox: box,
            differingByRegion: byRegion,
            matches: sameSize && differing <= slack,
            maxDifference,
            sizes: { a: [first.width, first.height], b: [second.width, second.height] },
          };
        };
        const regionsOf = (key: string): Region[] => {
          const base = geometry(`base-${key}`);
          const left = base.line.left;
          return [
            { from: 0, name: "words", to: base.mark.left - left },
            { from: base.mark.left - left, name: "mark", to: base.first.left - left },
            { from: base.first.left - left, name: "name", to: base.host.right - left },
            { from: base.host.right - left, name: "after", to: base.line.width },
          ];
        };

        const lineInk = (form: BylineForm, key: string) => {
          const drawnLine = geometry(`${form}-${key}`);
          const shot = image(`line-${form}-${key}`);
          const background = [0, 1, 2].map((channel) => {
            const values = Array.from(
              { length: shot.width },
              (_, x) => shot.data[x * 4 + channel]
            ).sort((a, b) => a - b);
            return values[values.length >> 1];
          });
          const ink = (x: number, y: number): boolean => {
            const at = (y * shot.width + x) * 4;
            return background.some(
              (value, channel) => Math.abs(shot.data[at + channel] - value) >= contrast
            );
          };
          const left = Math.max(0, Math.floor(drawnLine.host.left - drawnLine.line.left));
          const right = Math.min(shot.width, Math.ceil(drawnLine.host.right - drawnLine.line.left));
          let inkRight: number | null = null;
          for (let x = right - 1; x >= left && inkRight === null; x -= 1) {
            for (let y = 0; y < shot.height; y += 1) {
              if (ink(x, y)) {
                inkRight = x + 1;
                break;
              }
            }
          }
          return { background, drawnLine, ink, inkRight, shot };
        };

        const readCut = (form: BylineForm, key: string) => {
          const { background, drawnLine, ink, inkRight, shot } = lineInk(form, key);
          if (inkRight === null) {
            return {
              background,
              ellipsisColour: null,
              ellipsisUnderlineInk: null,
              inkRight: null,
              underlineCoverage: 0,
              underlineRow: null,
            };
          }
          const firstLeft = drawnLine.first.left - drawnLine.line.left;
          const firstMiddle =
            (drawnLine.first.top + drawnLine.first.bottom) / 2 - drawnLine.line.top;
          const from = Math.ceil(firstLeft) + 1;
          const to = Math.floor(inkRight - drawnLine.ellipsisAdvance) - 1;
          let coverage = 0;
          let row = -1;
          for (let y = Math.ceil(firstMiddle); y < shot.height; y += 1) {
            let inked = 0;
            for (let x = from; x < to; x += 1) if (ink(x, y)) inked += 1;
            const share = inked / Math.max(1, to - from);
            if (share > coverage) {
              coverage = share;
              row = y;
            }
          }
          const underlineRow = coverage >= 0.8 ? row : null;
          const ellipsisFrom = Math.max(0, Math.round(inkRight - 0.75 * drawnLine.ellipsisAdvance));
          let ellipsisUnderlineInk: number | null = null;
          if (underlineRow !== null) {
            ellipsisUnderlineInk = 0;
            for (let x = ellipsisFrom; x < inkRight; x += 1) {
              if (ink(x, underlineRow)) ellipsisUnderlineInk += 1;
            }
          }
          let ellipsisColour: number[] | null = null;
          let strongest = -1;
          for (let x = ellipsisFrom; x < inkRight; x += 1) {
            for (let y = 0; y < (underlineRow ?? shot.height); y += 1) {
              const at = (y * shot.width + x) * 4;
              const pixel = [shot.data[at], shot.data[at + 1], shot.data[at + 2]];
              const strength = Math.max(
                ...pixel.map((value, channel) => Math.abs(value - background[channel]))
              );
              if (strength > strongest) {
                strongest = strength;
                ellipsisColour = pixel;
              }
            }
          }
          return {
            background,
            ellipsisColour,
            ellipsisUnderlineInk,
            inkRight: inkRight + drawnLine.line.left - drawnLine.host.left,
            underlineCoverage: coverage,
            underlineRow,
          };
        };

        return {
          comparisons: Object.fromEntries([
            ...bylineCases.flatMap(({ forms, key }) =>
              forms
                .filter((form) => form !== "base")
                .map(
                  (form) =>
                    [
                      `line-${form}-${key}`,
                      compare(`line-base-${key}`, `line-${form}-${key}`, regionsOf(key)),
                    ] as const
                )
            ),
            ...quoteKeys.flatMap((key) => [
              [
                `hover-line-candidate-${key}`,
                compare(`hover-line-base-${key}`, `hover-line-candidate-${key}`, regionsOf(key)),
              ] as const,
              [
                `hover-line-base-${key}`,
                compare(`line-base-${key}`, `hover-line-base-${key}`, regionsOf(key)),
              ] as const,
            ]),
            ...cases.flatMap(({ control, name }) =>
              (control === "a" ? ["candidate", "control"] : ["candidate"]).map(
                (form) =>
                  [`${name}-${form}`, compare(`${name}-base`, `${name}-${form}`, [])] as const
              )
            ),
          ]),
          cuts: Object.fromEntries(
            cutKeys.map((key) => {
              const base = readCut("base", key);
              const candidate = readCut("candidate", key);
              const hostWidth = geometry(`base-${key}`).host.width;
              return [
                key,
                {
                  base,
                  candidate,
                  ellipsisColourDifference:
                    base.ellipsisColour === null || candidate.ellipsisColour === null
                      ? null
                      : Math.max(
                          ...base.ellipsisColour.map((value, channel) =>
                            Math.abs(value - (candidate.ellipsisColour?.[channel] ?? value))
                          )
                        ),
                  gap:
                    base.inkRight === null || candidate.inkRight === null
                      ? null
                      : candidate.inkRight - base.inkRight,
                  hostWidth,
                  withinHost: {
                    base: base.inkRight !== null && base.inkRight <= hostWidth + 1,
                    candidate:
                      candidate.inkRight !== null &&
                      candidate.inkRight <= geometry(`candidate-${key}`).host.width + 1,
                  },
                },
              ] as const;
            })
          ),
          wholeInk: Object.fromEntries(
            (["base", "candidate", "control"] as const).map((form) => {
              const { drawnLine, inkRight } = lineInk(form, "asked-wide");
              return [form, inkRight === null ? null : inkRight + drawnLine.line.left] as const;
            })
          ),
          wraps: Object.fromEntries(
            bylineCases
              .filter(({ cut }) => cut === "wraps")
              .map(({ key }) => {
                const base = geometry(`base-${key}`);
                const candidate = geometry(`candidate-${key}`);
                const sameCount = base.nameRects.length === candidate.nameRects.length;
                return [
                  key,
                  {
                    afterDifference:
                      base.after === null || candidate.after === null
                        ? null
                        : Math.max(
                            Math.abs(base.after.left - candidate.after.left),
                            Math.abs(base.after.top - candidate.after.top)
                          ),
                    largestRectDifference: sameCount
                      ? Math.max(
                          0,
                          ...base.nameRects.flatMap((rect, index) => {
                            const other = candidate.nameRects[index];
                            return [
                              Math.abs(rect.left - other.left),
                              Math.abs(rect.top - other.top),
                              Math.abs(rect.right - other.right),
                              Math.abs(rect.bottom - other.bottom),
                            ];
                          })
                        )
                      : null,
                    pieces: { base: base.nameRects.length, candidate: candidate.nameRects.length },
                  },
                ] as const;
              })
          ),
        };
      },
      {
        built,
        bylineCases: BYLINE_CASES,
        cases: CONTROL_CASES,
        contrast: INK_CONTRAST,
        cutKeys: CUT_KEYS,
        quoteKeys: QUOTE_KEYS,
        shots,
        slack: DIFFERING_PIXELS,
        tolerance: CHANNEL_TOLERANCE,
      }
    );
    const chromium = await report(testInfo, browser, "fact-5", { built, controlled, drawn, ruled });

    expectDecidable(chromium, "fact 5", {
      settled: { bylines: built.settled, ...controlled.settled },
      supported: built.supported,
    });
    expect(
      ruled.unreadableSheets,
      "these style sheets of the app's page could not be read, so fact 5 cannot tell whether the app's CSS draws every class it uses"
    ).toEqual([]);
    expect(
      ruled.missingClasses,
      "the app's style sheet has no rule for these classes, so fact 5 cannot draw its rows in the app's CSS"
    ).toEqual([]);
    for (const { cut, key } of BYLINE_CASES) {
      const base = built.bylines[`base-${key}`];
      if (cut === "name") {
        expect(
          base.nameEnd,
          `the ${key} line does not cut the long name in main's drawing (the name ends at x ${base.nameEnd}, the host at x ${base.host.right}), so fact 5 cannot compare a cut`
        ).toBeGreaterThan(base.host.right + 1);
        expect(
          base.nameStartsInHost,
          `the ${key} line cuts before the name in main's drawing (its first letter at x ${base.first.left}, the host's edge at x ${base.host.right}), so fact 5 cannot compare a cut inside it`
        ).toBe(true);
        expect(
          drawn.cuts[key].base.underlineRow,
          `main's drawing of the ${key} line shows no underline under the cut name, so fact 5 cannot read one`
        ).not.toBeNull();
      }
      if (cut === "tail") {
        expect(
          base.nameEnd,
          `the ${key} line cuts the name in main's drawing (the name ends at x ${base.nameEnd}, the host at x ${base.host.right}), so fact 5 cannot compare a cut after it`
        ).toBeLessThan(base.host.right - 1);
        expect(
          base.host.left + base.hostScrollWidth,
          `the ${key} line holds all its words in main's drawing, so fact 5 cannot compare a cut after the name`
        ).toBeGreaterThan(base.host.right + 1);
      }
      if (cut === "wraps") {
        expect(
          base.nameLines,
          `main's turn head holds the name on one line, so fact 5 cannot compare a name that wraps`
        ).toBeGreaterThanOrEqual(2);
      }
    }
    for (const key of QUOTE_KEYS) {
      expect(
        built.bylines[`candidate-${key}`].tailWidths.length,
        `the candidate's ${key} line holds its attribution and its words after the name in other than two tails, so fact 5 cannot read them`
      ).toBe(2);
      expect(
        drawn.comparisons[`hover-line-base-${key}`].matches,
        `main's ${key} line draws the same with the pointer on its name, so fact 5 cannot compare a hover`
      ).toBe(false);
    }
    for (const form of ["base", "candidate", "control"] as const) {
      const wide = built.bylines[`${form}-asked-wide`];
      expect(
        wide.nameEnd - wide.wordsClipRight,
        `the wide line cuts the long name in the ${form} drawing (the name ends at x ${wide.nameEnd}, the edge that clips it at x ${wide.wordsClipRight}), so fact 5 cannot compare a whole name`
      ).toBeLessThan(1);
      expect(
        drawn.wholeInk[form] ?? Number.NEGATIVE_INFINITY,
        `the ${form} drawing's ink at the wide width ends at x ${drawn.wholeInk[form]}, short of its host's right edge at x ${wide.host.right}, so it does not draw the whole name and fact 5 cannot compare one`
      ).toBeGreaterThanOrEqual(wide.host.right - 1);
    }

    for (const { forms, key } of BYLINE_CASES) {
      const base = built.bylines[`base-${key}`];
      const candidate = built.bylines[`candidate-${key}`];
      expect
        .soft(
          drawn.comparisons[`line-candidate-${key}`].matches,
          `the candidate's ${key} line does not draw as main's: ${JSON.stringify(drawn.comparisons[`line-candidate-${key}`])}`
        )
        .toBe(true);
      if (forms.includes("control")) {
        expect
          .soft(
            drawn.comparisons[`line-control-${key}`].matches,
            `the ${key} line whose name draws no underline of its own draws as main's, so the comparison cannot see an underline`
          )
          .toBe(false);
      }
      expect
        .soft(
          Math.abs(candidate.hostHeight - base.hostHeight),
          `the candidate's host is ${candidate.hostHeight} px tall in the ${key} line, main's ${base.hostHeight} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.inHost.baseline - base.inHost.baseline),
          `the candidate's name stands ${candidate.inHost.baseline} px below its host's top in the ${key} line, main's ${base.inHost.baseline} px (the bottom of each first letter's text box)`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.inHost.firstLeft - base.inHost.firstLeft),
          `the candidate's name starts ${candidate.inHost.firstLeft} px from its host's left in the ${key} line, main's ${base.inHost.firstLeft} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.inHost.markLeft - base.inHost.markLeft),
          `the candidate's state mark stands ${candidate.inHost.markLeft} px from its host's left in the ${key} line, main's ${base.inHost.markLeft} px`
        )
        .toBeLessThanOrEqual(0.5);
      expect
        .soft(
          Math.abs(candidate.inHost.markTop - base.inHost.markTop),
          `the candidate's state mark stands ${candidate.inHost.markTop} px below its host's top in the ${key} line, main's ${base.inHost.markTop} px`
        )
        .toBeLessThanOrEqual(0.5);
      expect
        .soft(
          built.names[key].nonEmpty,
          `Chromium ${chromium} made no entry with a non-empty intersection for the candidate's name in the ${key} line`
        )
        .toBeGreaterThan(0);
    }
    for (const { cut, key } of BYLINE_CASES.filter(({ key }) => CUT_KEYS.includes(key))) {
      const read = drawn.cuts[key];
      expect
        .soft(
          Math.abs(read.gap ?? Number.POSITIVE_INFINITY),
          `the candidate's ellipsis ends ${read.candidate.inkRight} px from its host's left in the ${key} line, main's ${read.base.inkRight} px; the host is ${read.hostWidth} px wide`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(read.withinHost, `an ellipsis passes its host's right edge in the ${key} line`)
        .toEqual({ base: true, candidate: true });
      expect
        .soft(
          read.ellipsisColourDifference ?? Number.POSITIVE_INFINITY,
          `the candidate's ellipsis in the ${key} line is drawn differently from main's: its strongest pixel is rgb(${read.candidate.ellipsisColour}), main's rgb(${read.base.ellipsisColour}), the host's ink being ${built.bylines[`base-${key}`].hostColor}`
        )
        .toBeLessThanOrEqual(CHANNEL_TOLERANCE);
      if (cut === "name") {
        expect
          .soft(
            built.bylines[`candidate-${key}`].cutsItsName,
            `the candidate's name box holds the whole long name in the ${key} line, so it cuts nothing`
          )
          .toBe(true);
        expect
          .soft(read.base.ellipsisUnderlineInk, `main's ellipsis in the ${key} line is underlined`)
          .toBe(0);
        expect
          .soft(
            read.candidate.underlineRow,
            `the candidate's cut name in the ${key} line draws no underline`
          )
          .not.toBeNull();
        expect
          .soft(
            read.candidate.ellipsisUnderlineInk,
            `the candidate's ellipsis in the ${key} line is underlined`
          )
          .toBe(0);
      }
    }
    expect
      .soft(
        built.bylines["candidate-quote-name"].visibleTails,
        `the reply quote's tails show inside its host where main cuts inside the name (each tail's width inside the host: ${JSON.stringify(built.bylines["candidate-quote-name"].tailWidths)})`
      )
      .toBe(0);
    for (const key of QUOTE_KEYS) {
      expect
        .soft(
          drawn.comparisons[`hover-line-candidate-${key}`].matches,
          `with the pointer on the name, the candidate's ${key} line does not draw as main's: ${JSON.stringify(drawn.comparisons[`hover-line-candidate-${key}`])}`
        )
        .toBe(true);
    }
    expect
      .soft(
        drawn.wraps.turn.pieces.candidate,
        `the candidate's turn head breaks the name into ${drawn.wraps.turn.pieces.candidate} pieces, main's into ${drawn.wraps.turn.pieces.base}`
      )
      .toBe(drawn.wraps.turn.pieces.base);
    expect
      .soft(
        drawn.wraps.turn.largestRectDifference ?? Number.POSITIVE_INFINITY,
        `the candidate's name pieces in the turn head stand apart from main's, from each host's top left: ${JSON.stringify(built.bylines["candidate-turn"].nameRects)} against ${JSON.stringify(built.bylines["base-turn"].nameRects)}`
      )
      .toBeLessThanOrEqual(0.5);
    expect
      .soft(
        drawn.wraps.turn.afterDifference ?? Number.POSITIVE_INFINITY,
        `the turn head's words after the name start at ${JSON.stringify(built.bylines["candidate-turn"].after)} from the candidate's host, at ${JSON.stringify(built.bylines["base-turn"].after)} from main's`
      )
      .toBeLessThanOrEqual(0.5);
    expect
      .soft(
        built.bylines["candidate-turn"].nameLayout,
        `the candidate's wrapping name is not an inline span positioned relative with no inset, stacking order, transform or layer hint: ${JSON.stringify(built.bylines["candidate-turn"].nameLayout)}`
      )
      .toEqual({
        display: "inline",
        insets: { bottom: "auto", left: "auto", right: "auto", top: "auto" },
        isolation: "auto",
        position: "relative",
        rotate: "none",
        scale: "none",
        transform: "none",
        translate: "none",
        willChange: "auto",
        zIndex: "auto",
      });

    for (const { name } of CONTROL_CASES) {
      const seen = controlled.controls[name];
      expect
        .soft(seen.first.length, `the first box in the ${name} control got no entry`)
        .toBeGreaterThan(0);
      expect
        .soft(
          seen.secondAfterSwap,
          `Chromium ${chromium} made no entry for the new box in the ${name} control after the swap`
        )
        .toBeGreaterThan(0);
      expect
        .soft(
          seen.newBoxPainted,
          `no entry of the ${name} control names the new box as its element`
        )
        .toBe(true);
      expect
        .soft(
          drawn.comparisons[`${name}-candidate`].matches,
          `the box in the ${name} control does not draw as the same words in the control do: ${JSON.stringify(drawn.comparisons[`${name}-candidate`])}`
        )
        .toBe(true);
    }
    for (const { name } of CONTROL_CASES.filter(({ control }) => control === "a")) {
      expect
        .soft(
          drawn.comparisons[`${name}-control`].matches,
          `the ${name} words drawn with no underline draw as the base form does, so the comparison cannot see an underline`
        )
        .toBe(false);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it signs in and loads the app's page for the app's own style sheet.
test("fact 5 under a coarse pointer: the candidate's byline lines keep main's height and baseline where the app pads an inline link", async ({
  browser,
}, testInfo) => {
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 720, width: 1024 },
  });
  try {
    const page = await context.newPage();
    await openAppStage(page);
    const coarse = await page.evaluate(
      () => matchMedia("(width < 80rem) and (any-pointer: coarse)").matches
    );
    const built = await page.evaluate(drawBylines, {
      candidate: CANDIDATE_BYLINE,
      cases: BYLINE_CASES,
      main: MAIN_BYLINE,
    });
    const ruled = await page.evaluate(unruledClasses);
    const chromium = await report(testInfo, browser, "fact-5-coarse", { built, coarse, ruled });

    expectDecidable(chromium, "fact 5 under a coarse pointer", {
      settled: { bylines: built.settled },
      supported: built.supported,
    });
    expect(
      coarse,
      "the page does not match (width < 80rem) and (any-pointer: coarse), so fact 5 cannot read the app's coarse-pointer layout"
    ).toBe(true);
    expect(
      ruled.missingClasses,
      "the app's style sheet has no rule for these classes, so fact 5 cannot draw its rows in the app's CSS"
    ).toEqual([]);
    for (const { key } of BYLINE_CASES) {
      const base = built.bylines[`base-${key}`];
      const candidate = built.bylines[`candidate-${key}`];
      expect
        .soft(
          Math.abs(candidate.hostHeight - base.hostHeight),
          `under a coarse pointer the candidate's host is ${candidate.hostHeight} px tall in the ${key} line, main's ${base.hostHeight} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.line.height - base.line.height),
          `under a coarse pointer the candidate's ${key} line is ${candidate.line.height} px tall, main's ${base.line.height} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.inHost.baseline - base.inHost.baseline),
          `under a coarse pointer the candidate's name stands ${candidate.inHost.baseline} px below its host's top in the ${key} line, main's ${base.inHost.baseline} px`
        )
        .toBeLessThanOrEqual(1);
    }
  } finally {
    await context.close();
  }
});

const FOLD_CASES = [
  { by: "border", key: "border-1", reach: 1 },
  { by: "border", key: "border-3", reach: 3 },
  { by: "text", key: "text-1", reach: 1 },
] as const;

const PLACED_WITHIN_PX = 0.1;

test("fact 6: a list item whose border box reaches 1 px into its scroller's view, with none of its text, gets an empty intersection, one whose text reaches in gets a non-empty one, and the in-view rule calls them out of view and in view", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "fact-6",
    [
      ".fold { position: absolute; top: 16px; width: 360px; height: 120px; overflow: auto;",
      "  font-size: 14px; line-height: 20px; }",
      ".fold ul { margin: 0; padding: 0; list-style: none; }",
      ".fold li { margin: 0; }",
    ].join("\n"),
    ""
  );
  const observed = await page.evaluate(
    async ({ cases, words }) => {
      const facts = window.__inboxOpenFacts;
      if (facts === undefined) throw new Error("the fact probe is not on the page");
      const stage = facts.byId("stage");
      facts.step = "attach";
      const drawn = cases.map(({ by, key, reach }, index) => {
        const scroller = facts.make("div", null, "", "fold");
        scroller.style.left = `${16 + index * 384}px`;
        const above = facts.make("div", null, "");
        const list = facts.make("ul", null, "");
        const item = facts.make("li", `fact6-${key}`, words);
        list.append(item);
        const below = facts.make("div", null, "");
        below.style.height = "200px";
        scroller.append(above, list, below);
        stage.append(scroller);
        return { above, by, item, key, reach, scroller };
      });
      const textOf = (item: HTMLElement): Range => {
        const range = document.createRange();
        range.selectNodeContents(item);
        return range;
      };
      for (const { above, by, item, reach, scroller } of drawn) {
        const textOffset = by === "text" ? facts.box(textOf(item)).top - facts.box(item).top : 0;
        above.style.height = `${facts.clip(scroller).height - reach - textOffset}px`;
      }
      facts.take();
      const painted = await facts.settle("fact6-paint");
      return {
        cases: Object.fromEntries(
          drawn.map(({ item, key, scroller }) => {
            const view = facts.clip(scroller);
            const box = facts.box(item);
            const text = [...textOf(item).getClientRects()].map((rect) => ({
              bottom: rect.bottom,
              height: rect.height,
              left: rect.left,
              right: rect.right,
              top: rect.top,
              width: rect.width,
            }));
            const paints = facts.paints(`fact6-${key}`);
            return [
              key,
              {
                borderReach: view.bottom - box.top,
                box,
                inView: facts.inView(item),
                nonEmpty: paints.filter((paint) => !facts.empty(paint)).length,
                paints,
                scrollTop: scroller.scrollTop,
                text,
                textReach: view.bottom - Math.min(...text.map((rect) => rect.top)),
                view,
              },
            ] as const;
          })
        ),
        settled: { painted },
        supported: facts.supported,
      };
    },
    { cases: FOLD_CASES, words: "An item at the scroller's fold" }
  );
  const chromium = await report(testInfo, browser, "fact-6", observed);
  expectDecidable(chromium, "fact 6", observed);
  const border1 = observed.cases["border-1"];
  const border3 = observed.cases["border-3"];
  const text1 = observed.cases["text-1"];
  expect
    .soft(
      Math.abs(border1.borderReach - 1),
      `the first item's border box reaches ${border1.borderReach} px into its view, not 1 px`
    )
    .toBeLessThanOrEqual(PLACED_WITHIN_PX);
  expect
    .soft(
      border1.textReach,
      `the first item's text reaches ${border1.textReach} px into its view, so a pixel of it shows`
    )
    .toBeLessThanOrEqual(0);
  expect
    .soft(
      Math.abs(border3.borderReach - 3),
      `the second item's border box reaches ${border3.borderReach} px into its view, not 3 px`
    )
    .toBeLessThanOrEqual(PLACED_WITHIN_PX);
  expect
    .soft(
      Math.abs(text1.textReach - 1),
      `the third item's text reaches ${text1.textReach} px into its view, not 1 px`
    )
    .toBeLessThanOrEqual(PLACED_WITHIN_PX);
  expect
    .soft(
      border1.nonEmpty,
      `Chromium ${chromium} gave the item whose border box, and none of its text, reaches 1 px into the view an entry with a non-empty intersection: ${JSON.stringify(border1.paints.map((paint) => paint.intersectionRect))}`
    )
    .toBe(0);
  expect
    .soft(
      text1.nonEmpty,
      `Chromium ${chromium} gave the item whose text reaches 1 px into the view no entry with a non-empty intersection (${text1.paints.length} entries)`
    )
    .toBeGreaterThan(0);
  expect
    .soft(
      border1.inView,
      "inboxOpenInView calls the item whose border box, and none of its text, reaches 1 px into the view in view"
    )
    .toBe(false);
  expect
    .soft(
      text1.inView,
      "inboxOpenInView calls the item whose text reaches 1 px into the view not in view"
    )
    .toBe(true);
});

const LAYER_CASES = [
  { name: "relative", style: "position: relative;" },
  { name: "relative-isolated", style: "position: relative; isolation: isolate;" },
  { name: "will-change", style: "will-change: transform;" },
  { name: "plain", style: "" },
] as const;

test("a positioned inline name in a turn head whose line wraps gets an entry of its own covering its words, which its block gives up; a plain or will-change name is recorded", async ({
  browser,
  page,
}, testInfo) => {
  await openFact(
    page,
    "wrapping-names",
    [
      ".head { position: absolute; left: 16px; width: 300px; margin: 0; display: flex;",
      "  flex-wrap: wrap; align-items: center; column-gap: 8px; font-size: 12px; line-height: 16px;",
      "  color: #45556c; }",
      ".mark { display: inline-block; width: 8px; height: 8px; margin-right: 4px;",
      "  border-radius: 9999px; vertical-align: middle; background: #00a86b; }",
      ".link { color: #1d4ed8; text-decoration-line: underline; }",
    ].join("\n"),
    ""
  );
  const observed = await page.evaluate(
    async ({ cases, name }) => {
      const facts = window.__inboxOpenFacts;
      if (facts === undefined) throw new Error("the fact probe is not on the page");
      facts.step = "build";
      const drawn = cases.map(({ name: label, style }, index) => {
        const head = facts.make("p", null, "", "head");
        head.style.top = `${16 + index * 72}px`;
        const run = facts.make("span", `observe-${label}-run`, "Answered in this thread by ");
        const link = facts.make("a", null, "", "link");
        link.setAttribute("href", `#observe-${label}`);
        const named = facts.make("span", `observe-${label}`, name);
        named.style.cssText = style;
        link.append(named);
        run.append(facts.make("span", null, "", "mark"), link, " · 5 minutes ago");
        head.append(run);
        facts.byId("stage").append(head);
        return { label, named };
      });
      facts.take();
      const painted = await facts.settle("observe-paint");
      return {
        cases: Object.fromEntries(
          drawn.map(({ label, named }) => {
            const rects = [...named.getClientRects()].map((rect) => ({
              bottom: rect.bottom,
              height: rect.height,
              left: rect.left,
              right: rect.right,
              top: rect.top,
              width: rect.width,
            }));
            const own = facts.paints(`observe-${label}`);
            const style = getComputedStyle(named);
            return [
              label,
              {
                blockEntries: facts.paints(`observe-${label}-run`),
                breaksAcrossLines: new Set(rects.map((rect) => Math.round(rect.top))).size > 1,
                clientRects: rects,
                computed: {
                  display: style.display,
                  isolation: style.isolation,
                  position: style.position,
                  willChange: style.willChange,
                },
                ownEntries: own,
                ownEntry: own.length > 0,
                ownIntersection: own[0]?.intersectionRect ?? null,
              },
            ] as const;
          })
        ),
        settled: { painted },
        supported: facts.supported,
      };
    },
    { cases: LAYER_CASES, name: "reviewer session with a long title" }
  );
  const chromium = await report(testInfo, browser, "wrapping-names", observed);
  expectDecidable(chromium, "the wrapping-name row", observed);
  expect(
    Object.keys(observed.cases).sort(),
    "the wrapping-name row did not record all four inline names"
  ).toEqual(LAYER_CASES.map(({ name }) => name).sort());
  const positioned = observed.cases.relative;
  const block = positioned.blockEntries[0]?.intersectionRect ?? null;
  const covers = (outer: typeof block, inner: (typeof positioned.clientRects)[number]) =>
    outer !== null &&
    outer.left <= inner.left + 1 &&
    outer.right >= inner.right - 1 &&
    outer.top <= inner.top + 1 &&
    outer.bottom >= inner.bottom - 1;
  expect(positioned.breaksAcrossLines, "cannot decide: the positioned name did not wrap").toBe(
    true
  );
  expect(block, "cannot decide: the name's run got no entry").not.toBeNull();
  expect(
    positioned.clientRects.every((rect) => covers(positioned.ownIntersection, rect)),
    "the positioned inline name got no entry of its own covering its words"
  ).toBe(true);
  expect(
    positioned.clientRects.every((rect) => covers(block, rect)),
    "the run's entry kept the positioned name's words"
  ).toBe(false);
});

interface CommandedFrame {
  readonly at: number;
  readonly index: number;
  readonly png: Buffer | null;
}

interface ControlledFactPage {
  readonly frames: CommandedFrame[];
  readonly page: Page;
  close(): Promise<void>;
  frame(capture?: boolean): Promise<CommandedFrame>;
  pump(): Promise<void>;
  wheel(x: number, y: number, deltaY: number): void;
}

async function controlledFactPage(browser: Browser): Promise<ControlledFactPage> {
  const root = await browser.newBrowserCDPSession();
  const context = await browser.newContext({ viewport: { height: 720, width: 1280 } });
  const temporary = await context.newPage();
  const { targetInfo } = await (await context.newCDPSession(temporary)).send(
    "Target.getTargetInfo"
  );
  const opened = context.waitForEvent("page", { timeout: 15_000 });
  await root.send("Target.createTarget", {
    browserContextId: targetInfo.browserContextId,
    enableBeginFrameControl: true,
    height: 720,
    url: "about:blank",
    width: 1280,
  });
  const page = await opened;
  await temporary.close();
  const cdp = await context.newCDPSession(page);
  await cdp.send("HeadlessExperimental.enable");
  await cdp.send("Performance.enable");
  const { metrics } = await cdp.send("Performance.getMetrics");
  const timestamp = metrics.find((metric) => metric.name === "Timestamp")?.value;
  if (timestamp === undefined) {
    throw new Error("Chromium gave no monotonic timestamp to command the row's frames from");
  }
  const startTicks = timestamp * 1_000;
  const frames: CommandedFrame[] = [];
  const unanswered: Promise<unknown>[] = [];
  let ticks = 0;
  const begin = (capture: boolean) => {
    ticks += 1;
    return cdp.send("HeadlessExperimental.beginFrame", {
      frameTimeTicks: startTicks + ticks * PAINT_FRAME_INTERVAL_MS,
      interval: PAINT_FRAME_INTERVAL_MS,
      noDisplayUpdates: false,
      ...(capture ? { screenshot: { format: "png" as const } } : {}),
    });
  };
  return {
    close: async () => {
      await context.close();
      await Promise.allSettled(unanswered);
    },
    frame: async (capture = false) => {
      const at = await page.evaluate(() => performance.now());
      const answer = await begin(capture);
      const frame = {
        at,
        index: frames.length + 1,
        png:
          answer.screenshotData === undefined ? null : Buffer.from(answer.screenshotData, "base64"),
      };
      frames.push(frame);
      return frame;
    },
    pump: async () => {
      await begin(false);
    },
    frames,
    page,
    wheel: (x, y, deltaY) => {
      unanswered.push(
        cdp.send("Input.dispatchMouseEvent", { deltaX: 0, deltaY, type: "mouseWheel", x, y })
      );
    },
  };
}

interface MovePaint {
  readonly deliveredAt: number;
  readonly element: string | null;
  readonly empty: boolean;
  readonly identifier: string;
  readonly paintTime: number | null;
  readonly renderTime: number;
}

interface MoveCrossing {
  readonly deliveredAt: number;
  readonly intersecting: boolean;
  readonly time: number;
}

interface MoveFacts {
  readonly crossings: MoveCrossing[];
  readonly entries: MovePaint[];
  readonly frameSamples: number[];
  readonly loads: number[];
  readonly scrolls: number[];
  readonly supported: boolean;
  readonly wheels: number[];
}

function installMoveProbe({ scrollTop }: { scrollTop: number }): void {
  const column = document.getElementById("column");
  const moved = document.getElementById("moved");
  if (column === null || moved === null)
    throw new Error("the fact's page has no #column or #moved");
  column.scrollTop = scrollTop;
  const facts: MoveFacts = {
    crossings: [],
    entries: [],
    frameSamples: [],
    loads: [],
    scrolls: [],
    supported: PerformanceObserver.supportedEntryTypes.includes("element"),
    wheels: [],
  };
  if (facts.supported) {
    new PerformanceObserver((list) => {
      const deliveredAt = performance.now();
      for (const entry of list.getEntries() as ElementTimingEntry[]) {
        facts.entries.push({
          deliveredAt,
          element: entry.element === null ? null : entry.element.id || entry.element.localName,
          empty: entry.intersectionRect.width <= 0 || entry.intersectionRect.height <= 0,
          identifier: entry.identifier,
          paintTime: entry.paintTime ?? null,
          renderTime: entry.renderTime,
        });
      }
    }).observe({ buffered: true, type: "element" });
  }
  new IntersectionObserver(
    (records) => {
      const deliveredAt = performance.now();
      for (const record of records) {
        facts.crossings.push({
          deliveredAt,
          intersecting: record.isIntersecting,
          time: record.time,
        });
      }
    },
    { root: column, threshold: 0 }
  ).observe(moved);
  column.addEventListener("scroll", () => facts.scrolls.push(performance.now()), { passive: true });
  column.addEventListener("wheel", () => facts.wheels.push(performance.now()), { passive: true });
  for (const picture of document.querySelectorAll("img")) {
    picture.addEventListener("load", () => facts.loads.push(performance.now()));
  }
  const sample = () => {
    facts.frameSamples.push(performance.now());
    requestAnimationFrame(sample);
  };
  requestAnimationFrame(sample);
  window.__moveFacts = facts;
}

const MOVED_FILL = [0, 160, 0] as const;

const MOVE_STYLE = [
  "#column { position: absolute; left: 0; top: 0; width: 600px; height: 300px;",
  "  overflow-y: auto; overflow-anchor: none; font: 16px/20px sans-serif; }",
  "#column > * { margin: 0; }",
  "pre { font: 16px/20px monospace; }",
  `#moved { height: 40px; background: rgb(${MOVED_FILL.join(", ")}); color: #fff; }`,
].join("\n");

const MOVED_REPLY = '<p id="moved" elementtiming="fact7-moved">The reply below</p>';

function codeLines(count: number): string {
  return Array.from({ length: count }, (_, line) => `line ${line + 1} of the source`).join("\n");
}

function solidPng(width: number, height: number, [red, green, blue]: readonly number[]): Buffer {
  const chunk = (kind: string, data: Buffer): Buffer => {
    const head = Buffer.alloc(8);
    head.writeUInt32BE(data.length, 0);
    head.write(kind, 4, "ascii");
    const sum = Buffer.alloc(4);
    sum.writeUInt32BE(crc32(Buffer.concat([head.subarray(4), data])) >>> 0, 0);
    return Buffer.concat([head, data, sum]);
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header.set([8, 2, 0, 0, 0], 8);
  const row = Buffer.alloc(1 + width * 3);
  for (let x = 0; x < width; x += 1) row.set([red, green, blue], 1 + x * 3);
  return Buffer.concat([
    Buffer.from("89504e470d0a1a0a", "hex"),
    chunk("IHDR", header),
    chunk("IDAT", deflateSync(Buffer.concat(Array.from({ length: height }, () => row)))),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

interface MoveCase {
  readonly body: string;
  readonly inserted: readonly string[];
  readonly move: (fact: ControlledFactPage, release: () => void) => Promise<void>;
  readonly name: string;
  readonly painted: readonly string[];
  readonly scrollTop?: number;
  readonly style?: string;
}

interface MoveObservation {
  readonly crossings: readonly (MoveCrossing & {
    readonly frame: number | null;
    readonly sampledFrame: number | null;
  })[];
  readonly enteredFrame: number | null;
  readonly enteredAt: number | null;
  readonly entriesAfter: readonly (MovePaint & {
    readonly frame: number | null;
    readonly sampledFrame: number | null;
  })[];
  readonly enteredSampledFrame: number | null;
  readonly frameSamples: readonly number[];
  readonly frames: readonly {
    readonly at: number;
    readonly drew: boolean;
    readonly index: number;
  }[];
  readonly inserted: readonly string[];
  readonly loadFrames: readonly (number | null)[];
  readonly movedAt: number;
  readonly movedBefore: readonly MovePaint[];
  readonly painted: boolean;
  readonly pumpedBeforeProbe: number;
  readonly scrollFrames: readonly (number | null)[];
  readonly shownWhenEntered: number | null;
  readonly supported: boolean;
  readonly wheelFrames: readonly (number | null)[];
}

function frameOf(frames: readonly CommandedFrame[], time: number): number | null {
  let found: number | null = null;
  for (const frame of frames) if (frame.at <= time) found = frame.index;
  return found;
}

function sampledFrameOf(samples: readonly number[], time: number): number | null {
  let found: number | null = null;
  for (const [index, sample] of samples.entries()) if (sample <= time) found = index;
  return found;
}

function pairedEntries(
  observed: MoveObservation,
  elements?: readonly string[]
): MoveObservation["entriesAfter"] {
  const { enteredAt, enteredSampledFrame } = observed;
  if (enteredAt === null || enteredSampledFrame === null) return [];
  return observed.entriesAfter.filter(
    (entry) =>
      entry.paintTime !== null &&
      entry.paintTime <= enteredAt &&
      entry.sampledFrame === enteredSampledFrame &&
      (elements === undefined || (entry.element !== null && elements.includes(entry.element)))
  );
}

function filledShare(
  image: PaintImage,
  box: { bottom: number; left: number; right: number; top: number }
): number {
  let filled = 0;
  let area = 0;
  for (
    let y = Math.max(0, Math.ceil(box.top));
    y < Math.min(image.height, Math.floor(box.bottom));
    y += 1
  ) {
    for (
      let x = Math.max(0, Math.ceil(box.left));
      x < Math.min(image.width, Math.floor(box.right));
      x += 1
    ) {
      area += 1;
      const at = (y * image.width + x) * image.channels;
      if (MOVED_FILL.every((value, channel) => Math.abs(image.pixels[at + channel] - value) <= 8)) {
        filled += 1;
      }
    }
  }
  return area === 0 ? 0 : filled / area;
}

async function observeMove(browser: Browser, moveCase: MoveCase): Promise<MoveObservation> {
  const fact = await controlledFactPage(browser);
  try {
    const { page } = fact;
    const held = Promise.withResolvers<void>();
    const picture = solidPng(200, 100, [200, 40, 40]);
    await page.route(`${FACT_ORIGIN}/fact7-picture.png`, async (route) => {
      await held.promise;
      await route.fulfill({ body: picture, contentType: "image/png" });
    });
    await page.route(`${FACT_ORIGIN}/fact7-held.png`, () => undefined);
    const html = [
      "<!doctype html>",
      '<html lang="en"><head><meta charset="utf-8"><title>Inbox open facts</title><style>',
      "html, body { margin: 0; } body { font-family: sans-serif; color: #111; background: #fff; }",
      MOVE_STYLE,
      moveCase.style ?? "",
      `</style></head><body><div id="column">${moveCase.body}</div></body></html>`,
    ].join("\n");
    await page.route(`${FACT_ORIGIN}/${moveCase.name}`, (route) =>
      route.fulfill({ body: html, contentType: "text/html; charset=utf-8" })
    );
    const navigated = page
      .goto(`${FACT_ORIGIN}/${moveCase.name}`, { waitUntil: "domcontentloaded" })
      .then(() => true);
    let pumpedBeforeProbe = 0;
    const after = (milliseconds: number) =>
      new Promise<false>((resolve) => setTimeout(() => resolve(false), milliseconds));
    while (!(await Promise.race([navigated, after(pumpedBeforeProbe === 0 ? 5_000 : 50)]))) {
      if (pumpedBeforeProbe >= 600)
        throw new Error("the fact's page did not navigate in 600 frames");
      await fact.pump();
      pumpedBeforeProbe += 1;
    }
    await page.evaluate(installMoveProbe, { scrollTop: moveCase.scrollTop ?? 0 });
    const readMoveFacts = () =>
      page.evaluate(() => {
        const recorded = window.__moveFacts;
        if (recorded === undefined) throw new Error("the seventh fact's probe is not on the page");
        return recorded;
      });
    let painted = false;
    for (let frame = 0; frame < 120 && !painted; frame += 1) {
      await fact.frame();
      const { entries } = await readMoveFacts();
      painted = moveCase.painted.every((id) => entries.some((entry) => entry.element === id));
    }
    for (let frame = 0; frame < 3; frame += 1) await fact.frame();
    const movedAt = await page.evaluate(() => performance.now());
    await moveCase.move(fact, () => held.resolve());
    for (let frame = 0; frame < 8; frame += 1) await fact.frame(true);
    for (let frame = 0; frame < 6; frame += 1) await fact.frame();
    const facts = await readMoveFacts();
    const box = await page.evaluate(() => {
      const rect = document.getElementById("moved")?.getBoundingClientRect();
      if (rect === undefined) throw new Error("the fact's page lost #moved");
      return { bottom: rect.bottom, left: rect.left, right: rect.right, top: rect.top };
    });
    const { frames } = fact;
    const crossings = facts.crossings.map((crossing) => ({
      ...crossing,
      frame: frameOf(frames, crossing.time),
      sampledFrame: sampledFrameOf(facts.frameSamples, crossing.time),
    }));
    const entered = crossings.find(
      (crossing) => crossing.intersecting && crossing.deliveredAt >= movedAt
    );
    const enteredFrame = entered?.frame ?? null;
    const enteredPng =
      enteredFrame === null
        ? null
        : (frames.find((frame) => frame.index === enteredFrame)?.png ?? null);
    return {
      crossings,
      enteredAt: entered?.time ?? null,
      enteredFrame,
      enteredSampledFrame: entered?.sampledFrame ?? null,
      entriesAfter: facts.entries
        .filter((entry) => entry.deliveredAt >= movedAt)
        .map((entry) => ({
          ...entry,
          frame: frameOf(frames, entry.paintTime ?? entry.renderTime),
          sampledFrame: sampledFrameOf(facts.frameSamples, entry.paintTime ?? entry.renderTime),
        })),
      frameSamples: facts.frameSamples,
      frames: frames.map(({ at, index, png }) => ({ at, drew: png !== null, index })),
      inserted: moveCase.inserted,
      loadFrames: facts.loads.map((at) => frameOf(frames, at)),
      movedAt,
      movedBefore: facts.entries.filter(
        (entry) => entry.element === "moved" && entry.deliveredAt < movedAt
      ),
      painted,
      pumpedBeforeProbe,
      scrollFrames: facts.scrolls.filter((at) => at >= movedAt).map((at) => frameOf(frames, at)),
      shownWhenEntered: enteredPng === null ? null : filledShare(decodePaintPNG(enteredPng), box),
      supported: facts.supported,
      wheelFrames: facts.wheels.map((at) => frameOf(frames, at)),
    };
  } finally {
    await fact.close();
  }
}

function replaceRaw(fact: ControlledFactPage, replacement: "formatted" | "picture"): Promise<void> {
  return fact.page.evaluate((replacement) => {
    const raw = document.getElementById("raw");
    if (raw === null) throw new Error("the fact's page has no #raw");
    if (replacement === "formatted") {
      const formatted = document.createElement("p");
      formatted.id = "formatted";
      formatted.setAttribute("elementtiming", "fact7-formatted");
      formatted.textContent = "The formatted body, shorter than its raw text.";
      raw.replaceWith(formatted);
      return;
    }
    const picture = document.createElement("img");
    picture.id = "picture";
    picture.alt = "";
    picture.style.display = "block";
    picture.setAttribute("elementtiming", "fact7-picture");
    picture.src = "/fact7-held.png";
    raw.replaceWith(picture);
  }, replacement);
}

const MOVE_CREDITED_CASES: readonly MoveCase[] = [
  {
    body: `<pre id="raw" elementtiming="fact7-raw">${codeLines(30)}</pre>${MOVED_REPLY}`,
    inserted: ["formatted"],
    move: (fact) => replaceRaw(fact, "formatted"),
    name: "fact7-format",
    painted: ["raw", "moved"],
  },
  {
    body: `<pre id="raw" elementtiming="fact7-code">${codeLines(40)}</pre>${MOVED_REPLY}`,
    inserted: ["summary"],
    move: (fact) =>
      fact.page.evaluate(() => {
        const code = document.getElementById("raw");
        if (code === null) throw new Error("the fact's page has no #raw");
        const figure = document.createElement("figure");
        const preview = document.createElement("div");
        preview.attachShadow({ mode: "open" }).innerHTML =
          '<svg width="400" height="80"><rect width="400" height="80" fill="#88f"/></svg>';
        figure.append(preview);
        const details = document.createElement("details");
        const summary = document.createElement("summary");
        summary.id = "summary";
        summary.textContent = "Mermaid source";
        summary.setAttribute("elementtiming", "fact7-code");
        code.replaceWith(figure);
        details.append(summary, code);
        figure.append(details);
      }),
    name: "fact7-mermaid",
    painted: ["raw", "moved"],
  },
];

const MOVE_CONTROL_CASES: readonly MoveCase[] = [
  {
    body: `<pre id="raw" elementtiming="fact7-raw">${codeLines(30)}</pre>${MOVED_REPLY}`,
    inserted: [],
    move: (fact) =>
      fact.page.evaluate(() => {
        const raw = document.getElementById("raw");
        if (raw === null) throw new Error("the fact's page has no #raw");
        raw.style.height = "20px";
        raw.style.overflow = "hidden";
      }),
    name: "fact7-shrink",
    painted: ["raw", "moved"],
  },
  {
    body: `<div style="height: 290px"></div><pre id="raw" elementtiming="fact7-words">The picture's caption</pre>${MOVED_REPLY}`,
    inserted: ["picture"],
    move: (fact) => replaceRaw(fact, "picture"),
    name: "fact7-picture-words",
    painted: ["raw", "moved"],
  },
  {
    body: `<pre id="raw" elementtiming="fact7-raw">${codeLines(30)}</pre>${MOVED_REPLY}`,
    inserted: [],
    move: async (fact) => {
      fact.wheel(300, 150, 400);
    },
    name: "fact7-reader-scroll",
    painted: ["raw", "moved"],
  },
];

function expectMovedIntoView(chromium: string, observed: MoveObservation, name: string): void {
  expect(
    observed.supported,
    `Chromium ${chromium} has no Element Timing, so ${name} cannot be decided`
  ).toBe(true);
  expect(
    observed.painted,
    `cannot decide ${name}: the page did not paint ${observed.inserted.join(", ")}'s neighbours before the move`
  ).toBe(true);
  expect(
    observed.movedBefore.length > 0 && observed.movedBefore.every((entry) => entry.empty),
    `cannot decide ${name}: the reply's paints before the move were not all out of view (${JSON.stringify(observed.movedBefore)})`
  ).toBe(true);
  expect(
    observed.enteredFrame,
    `cannot decide ${name}: the move did not bring the reply into view`
  ).not.toBeNull();
}

test("fact 7: an element painted out of view that the page's layout moves into view is presented in the frame its entering-view record falls in, which holds the paint of the element whose insertion moved it; a move whose frame paints no element, or a reader's scroll, leaves that frame no entry", async ({
  browser,
}, testInfo) => {
  const controlled = await chromium.launch(chromiumLaunch({ args: [...PAINT_BROWSER_FLAGS] }));
  try {
    const credited: Record<string, MoveObservation> = {};
    for (const moveCase of MOVE_CREDITED_CASES)
      credited[moveCase.name] = await observeMove(controlled, moveCase);
    const controls: Record<string, MoveObservation> = {};
    for (const moveCase of MOVE_CONTROL_CASES)
      controls[moveCase.name] = await observeMove(controlled, moveCase);
    const version = await report(testInfo, browser, "fact7", {
      controlled: controlled.version(),
      controls,
      credited,
    });
    for (const [name, observed] of Object.entries(credited)) {
      expectMovedIntoView(version, observed, name);
      const inFrame = observed.entriesAfter.filter(
        (entry) => entry.frame === observed.enteredFrame
      );
      expect(
        inFrame.filter(
          (entry) => entry.element !== null && observed.inserted.includes(entry.element)
        ),
        `${name}: no entry of ${observed.inserted.join(", ")}, the element whose insertion moved the reply into view, was painted in frame ${observed.enteredFrame}, the frame the reply's entering-view record falls in`
      ).not.toEqual([]);
      expect(
        pairedEntries(observed, observed.inserted),
        `${name}: no entry of ${observed.inserted.join(", ")} was painted in sampled frame ${observed.enteredSampledFrame} at or before the reply's entering-view record (${observed.enteredAt}), so a watcher that pairs the record with the paints of the frame it sampled cannot credit the reply`
      ).not.toEqual([]);
      expect(
        observed.shownWhenEntered ?? 0,
        `${name}: frame ${observed.enteredFrame}'s own picture does not show the reply in its box, so the reply is not presented in the frame whose entries the rule reads`
      ).toBeGreaterThan(0.5);
      expect
        .soft(
          observed.entriesAfter.filter((entry) => entry.element === "moved"),
          `${name}: Chromium made a new entry of the reply after the move`
        )
        .toEqual([]);
    }
    for (const [name, observed] of Object.entries(controls)) {
      expectMovedIntoView(version, observed, name);
      expect(
        observed.entriesAfter.filter((entry) => entry.frame === observed.enteredFrame),
        `${name}: frame ${observed.enteredFrame}, the frame the reply entered view in, has an entry of its own to read`
      ).toEqual([]);
      expect(
        pairedEntries(observed),
        `${name}: a watcher would pair the reply's entering-view record with an entry of sampled frame ${observed.enteredSampledFrame}`
      ).toEqual([]);
    }
    const scrolled = controls["fact7-reader-scroll"];
    expect(
      scrolled?.wheelFrames.some(
        (frame) => frame !== null && frame <= (scrolled.enteredFrame ?? 0)
      ),
      "the reader's wheel turn did not reach the page by the frame the reply entered view in"
    ).toBe(true);
    expect(
      scrolled?.scrollFrames,
      "the column's scroll event did not fire in the frame the reply entered view in"
    ).toContain(scrolled?.enteredFrame);
  } finally {
    await controlled.close();
  }
});

test("fact 7, a picture: a picture's load that moves an element painted above the column's view down into view paints in the frame of that element's entering-view record, with the column's scroll anchoring off as the Inbox's columns set it, and the element keeps its place with anchoring on", async ({
  browser,
}, testInfo) => {
  const controlled = await chromium.launch(chromiumLaunch({ args: [...PAINT_BROWSER_FLAGS] }));
  const load = (anchoring: "auto" | "none"): MoveCase => ({
    body: `<img id="picture" alt="" style="display: block" elementtiming="fact7-picture" src="/fact7-picture.png">${MOVED_REPLY}<div style="height: 1200px"></div>`,
    inserted: [],
    move: async (fact, release) => {
      release();
      await fact.page.evaluate(
        () =>
          new Promise<void>((resolve, reject) => {
            const picture = document.getElementById("picture");
            if (!(picture instanceof HTMLImageElement))
              throw new Error("the fact's page has no picture");
            if (picture.complete && picture.naturalWidth > 0) {
              resolve();
              return;
            }
            picture.addEventListener("load", () => resolve(), { once: true });
            setTimeout(() => reject(new Error("the picture did not load within 10 s")), 10_000);
          })
      );
    },
    name: `fact7-picture-load-${anchoring}`,
    painted: ["moved"],
    scrollTop: 60,
    style: `#column { overflow-anchor: ${anchoring}; }`,
  });
  try {
    const unanchored = await observeMove(controlled, load("none"));
    const anchored = await observeMove(controlled, load("auto"));
    const pictureFrames = unanchored.entriesAfter
      .filter((entry) => entry.element === "picture")
      .map((entry) => entry.frame);
    const observed = {
      anchored: { ...anchored, keptOutOfView: anchored.enteredFrame === null },
      controlled: controlled.version(),
      unanchored: {
        ...unanchored,
        pictureFrames,
        pairedInSampledFrame: pairedEntries(unanchored, ["picture"]).length > 0,
        sameFrame:
          unanchored.enteredFrame !== null && pictureFrames.includes(unanchored.enteredFrame),
      },
    };
    const version = await report(testInfo, browser, "fact7-picture", observed);
    expectMovedIntoView(version, unanchored, "the unanchored picture's case");
    expect(pictureFrames, "cannot decide: the loaded picture made no entry").not.toEqual([]);
    expect(
      unanchored.shownWhenEntered ?? 0,
      `frame ${unanchored.enteredFrame}'s own picture does not show the reply in its box`
    ).toBeGreaterThan(0.5);
    expect(
      observed.unanchored.sameFrame,
      `the picture's load entry (frames ${JSON.stringify(pictureFrames)}) is not in frame ${unanchored.enteredFrame}, the frame of the reply's entering-view record, so no paint of that frame witnesses the reply`
    ).toBe(true);
    expect(
      pairedEntries(unanchored, ["picture"]),
      `no entry of the picture was painted in sampled frame ${unanchored.enteredSampledFrame} at or before the reply's entering-view record (${unanchored.enteredAt})`
    ).not.toEqual([]);
    expect(
      observed.anchored.keptOutOfView,
      "with the column's scroll anchoring on, the picture's load moved the reply into view"
    ).toBe(true);
  } finally {
    await controlled.close();
  }
});
