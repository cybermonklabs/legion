/** The five Chromium facts the Inbox open's end rule rests on. Each row tags its text holders with
 *  `elementtiming` before their first paint and reads Chromium's own Element Timing entries:
 *  (1) an element removed and inserted again, and one moved with `moveBefore`, each get a new
 *  entry and an insertion record; (2) an element painted below its scroller's fold gets an entry
 *  with an empty intersection, and none when scrolled into view; (3) a text holder attached whole
 *  gets one entry that covers all its lines; (4) a table cell outside its table's sideways
 *  scroller gets an empty entry or none, and the in-view rule calls it not in view; (5) a keyed
 *  inner text box in a link or a button gets an entry of its own after a swap and draws as the
 *  words in the control do, and a byline whose host cuts it draws its row as main draws the line,
 *  read from element screenshots in the app's own CSS. A row that cannot decide its fact fails and
 *  says why. Each row writes what it saw, with the Chromium version, to `<fact>.json` in its
 *  output directory and prints it; the fifth also attaches its screenshots.
 *
 *  @stack real Chromium's own paint entries and drawing, which no recording replays. The first
 *  four rows' pages are answered by a route; the fifth signs in and draws over the app's own page,
 *  for the app's built style sheet. */
import { writeFileSync } from "node:fs";

import { inboxOpenInView } from "../web/src/lib/inbox-open-end";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

test.describe.configure({ retries: 0 });
// The first four rows read no server, so the page's context stays signed out; the fifth opens a
// signed-in context of its own.
test.use({ signedIn: false });

/** The longest a row waits for an entry it expects. Chromium reports a paint within a few frames,
 *  so the bound only ends a row whose entry never comes. */
const ENTRY_WAIT_MS = 5_000;

/** The origin each row's page is answered from, by a route, so no request leaves the browser. */
const FACT_ORIGIN = "http://inbox-open-facts.test";

/** The fields of a `PerformanceElementTiming` entry, which TypeScript's DOM library does not
 *  declare. `paintTime` and `presentationTime` exist only in a Chromium that has them. */
interface ElementTimingEntry extends PerformanceEntry {
  readonly element: Element | null;
  readonly identifier: string;
  readonly intersectionRect: DOMRectReadOnly;
  readonly paintTime?: number;
  readonly presentationTime?: number | null;
  readonly renderTime: number;
}

/** A rectangle in the window's coordinates. */
interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

/** One element entry as the page received it. */
interface Paint {
  readonly connected: boolean | null;
  readonly deliveredAt: number;
  /** The entry's element as `describe` names it, or null where the entry holds none. */
  readonly element: string | null;
  readonly identifier: string;
  readonly intersectionRect: Box;
  readonly paintTime: number | null;
  readonly presentationTime: number | null;
  readonly renderTime: number;
  readonly startTime: number;
}

/** One `childList` record of the stage's MutationObserver, under the step that made it. */
interface Insertion {
  readonly added: string[];
  readonly removed: string[];
  readonly step: string;
  readonly target: string;
}

/** What `installProbe` puts on each row's page. */
interface FactProbe {
  readonly supported: boolean;
  /** The step the next mutation records are filed under. */
  step: string;
  box(target: Element | Range): Box;
  byId(id: string): HTMLElement;
  /** The box a scroller or a clipping box shows its content in: its padding box. */
  clip(element: Element): Box;
  empty(paint: Paint): boolean;
  /** `inboxOpenInView`, built in the page from its source text. */
  inView(element: Element): boolean;
  inserted(element: Element, step: string): boolean;
  insertions(): Insertion[];
  make(tag: string, identifier: string | null, text: string, className?: string): HTMLElement;
  paintedAs(identifier: string, element: Element): boolean;
  paints(identifier: string): Paint[];
  /** Puts a tagged sentinel in view in the current task, waits for its entry, waits two frames and
   *  does the same again; false where either entry did not come within the entry wait. Every entry
   *  of the frame the current task's changes paint in, and of the two frames after it, has then
   *  been delivered, so an entry still missing is one Chromium did not make. */
  settle(name: string): Promise<boolean>;
  /** Files the observer's pending records under the current step. */
  take(): void;
}

declare global {
  interface Window {
    __inboxOpenFacts?: FactProbe;
  }
}

/** Runs in the page, so it refers to nothing outside its own body. */
function installProbe({ inViewSource, waitMs }: { inViewSource: string; waitMs: number }): void {
  // A copy, because a DOMRect's fields are getters, which the answer of `page.evaluate` drops.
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
    // This runs in the page: the DOM's own read of a node already recorded, not a Playwright probe.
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
  // Observing from before the first insertion, as the application's watcher observes from the
  // press, so every insertion of a tagged element has a record.
  const watcher = new MutationObserver((records) => {
    for (const record of records) log.push({ record, step: probe.step });
  });
  watcher.observe(stage, { childList: true, subtree: true });
  const paints = (identifier: string): Paint[] =>
    painted.filter((paint) => paint.identifier === identifier);
  // Polls once a frame pair, until `holds` or the entry wait has passed.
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
  // Outside the observed stage, so a sentinel makes no record of the fact's own.
  const sentinel = async (identifier: string): Promise<boolean> => {
    const element = make("div", identifier, identifier);
    // Above fact 5's stage, which covers the app's page.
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

/** Opens a row's page, its style and its body inside the `#stage` the probe observes, and puts
 *  the probe on it before any tagged element exists. The page is a navigation of its own, as the
 *  app's document is, rather than `page.setContent`, which writes into the page's first blank
 *  document. */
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

/** Writes what a row saw, with the Chromium version, to the row's output, attaches it and prints
 *  it, before the row asserts anything; answers the version for the row's messages. */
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

/** The two fails every row starts with: Chromium has no Element Timing, or a sentinel's entry did
 *  not come, so no entry the row waits for can be told from one Chromium did not make. */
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
    // Each move is made twice: on the tagged element itself, and on an untagged host holding a
    // tagged body, as `moveThreadHost` (PaneDocument.tsx) moves a thread's host with its bodies.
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
      // Wholly below the scroller's view and wholly inside the window, so only the scroller's
      // clip can empty its intersection.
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
  // No line-height of its own: at `normal` a line box is close to its text's own height, so an
  // entry that covers every line of a holder comes within 2 px of the holder's box.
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

/** How far the table's own scroller is scrolled before the table's first paint. */
const FACT_4_SCROLL_LEFT = 600;

test("fact 4: a table cell outside its table's sideways scroller gets an entry with an empty intersection or none, and the in-view rule calls it not in view", async ({
  browser,
  page,
}, testInfo) => {
  // The scroller shows window x 800 to 1120. Scrolled by 600, the second cell (table x 200 to 400)
  // stands at window x 400 to 600, outside it and inside the window; the fourth (table x 600 to
  // 800) stands at window x 800 to 1000, inside it.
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

/** The classes `AskHeader.tsx` and `SessionName.tsx` draw a byline with: the line, the host
 *  (`TruncatedText`'s `truncate` and `min-w-0`, and on the cut row `CUT_LINE_HOST`), the host's own
 *  words on the cut row (`CUT_LINE_WORDS`), the session's root (`AGENT_SPAN_CLASS`), its state mark
 *  (`MARK_CLASS` and a running session's colour), its link (`LINK_CLASS` and an inline link's
 *  `dispatch-inline-link underline`) and the name's box. The header's own type and colour wrap
 *  them. They are the app's classes, so the app's style sheet draws them. */
const BYLINE_CLASSES = {
  agent: "min-w-0 [overflow-wrap:anywhere]",
  baseHost: "truncate min-w-0",
  cutHost:
    "truncate min-w-0 flex items-center [&>[data-agent-name]]:flex [&>[data-agent-name]]:items-center [&>[data-agent-name]>a]:min-w-0",
  cutWords: "shrink-0 whitespace-pre",
  line: "flex min-w-0 items-baseline gap-x-2",
  link: "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline",
  mark: "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success",
  plainLink:
    "rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link",
  text: "text-sm text-ink-muted-strong",
  textBox: "inline-block max-w-full overflow-hidden text-ellipsis align-top",
} as const;

/** The widths, in px, of the line a byline stands in: one that cuts the long name, and one that
 *  holds it whole. */
const BYLINE_WIDTHS = { narrow: 260, wide: 900 } as const;
const WIDTHS = ["narrow", "wide"] as const;

/** A name with no descender, so its underline runs unbroken (an underline skips a descender's
 *  ink), and long enough that the narrow line cuts it. */
const LONG_NAME = "reviewer session whose title is much more than the header has room to show";

/** Each control an owner's inner text box stands in, and the box it draws there: a link's box
 *  carries its own underline (`SessionName.tsx`), a button's draws its words plain
 *  (`ApprovalRequestReview.tsx`, `MentionComposer.tsx`). */
const CONTROL_CASES = [
  { box: BYLINE_CLASSES.textBox, control: "a", name: "link-inline-block" },
  { box: "block", control: "a", name: "link-block" },
  { box: BYLINE_CLASSES.textBox, control: "button", name: "button-inline-block" },
  { box: "block", control: "button", name: "button-block" },
] as const;
const CONTROL_WORDS = "Approve the plan and its two documents";

/** The element screenshots fact 5 takes: each byline's line, in its base, candidate and control
 *  form at both widths, and each control's holder in its base and candidate form, and for a link
 *  in its no-underline form. A button draws no underline, so it has no such form. */
const SHOT_IDS = [
  ...WIDTHS.flatMap((width) =>
    (["base", "candidate", "control"] as const).map((form) => `line-${form}-${width}`)
  ),
  ...CONTROL_CASES.flatMap(({ control, name }) =>
    (control === "a" ? ["base", "candidate", "control"] : ["base", "candidate"]).map(
      (form) => `${name}-${form}`
    )
  ),
];

/** How two shots are read. A pixel differs where one of its channels differs by more than
 *  `CHANNEL_TOLERANCE` of 255, and two shots draw the same where they have one size and no more
 *  than `DIFFERING_PIXELS` pixels differ. One Chromium draws the same words at the same place
 *  identically; layout places a box to 1/64 px, which moves an edge's coverage by about 4 of 255,
 *  so the tolerance leaves room for that, and the slack for a few such edge pixels. A missing
 *  underline differs in a pixel for each column of the name, and an 8 px state mark moved by 1 px
 *  in about 16. */
const CHANNEL_TOLERANCE = 32;
const DIFFERING_PIXELS = 8;
/** A pixel is ink where one of its channels differs from its shot's background by this much. */
const INK_CONTRAST = 64;

// SLOW(>=2s): it signs in and loads the app's page for the app's own style sheet, and takes and
// reads sixteen element screenshots.
test("fact 5: a keyed inner text box in a link or a button gets an entry of its own and draws as the base form does, and the cut byline's row draws as main's, in the app's own CSS", async ({
  browser,
}, testInfo) => {
  const context = await asUser(browser, "alice", { viewport: { height: 720, width: 1280 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    // The rows stand over the app in its own document, so its style sheet draws their classes.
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
    const built = await page.evaluate(
      async ({ cases, classes, name, widths, words }) => {
        const facts = window.__inboxOpenFacts;
        if (facts === undefined) throw new Error("the fact probe is not on the page");
        const stage = facts.byId("stage");
        const placed = (left: number, top: number, width: number): HTMLElement => {
          const holder = facts.make("div", null, "", classes.text);
          holder.style.cssText = `position: absolute; left: ${left}px; top: ${top}px; width: ${width}px;`;
          stage.append(holder);
          return holder;
        };

        // The base is the byline as main draws it; the candidate is the cut row; the control is
        // the cut row whose box holds the name with no underline of its own.
        const byline = (form: "base" | "candidate" | "control", width: "narrow" | "wide") => {
          const line = facts.make("span", null, "", classes.line);
          line.id = `fact5-line-${form}-${width}`;
          line.setAttribute("data-dispatch-ask-asked", "");
          const host = facts.make(
            "span",
            null,
            "",
            form === "base" ? classes.baseHost : classes.cutHost
          );
          host.title = name;
          host.append(
            form === "base" ? "Asked by " : facts.make("span", null, "Asked by ", classes.cutWords)
          );
          const agent = facts.make("span", null, "", classes.agent);
          agent.setAttribute("data-agent-name", "fact5-session");
          agent.setAttribute("data-agent-state", "running");
          const mark = facts.make("span", null, "", classes.mark);
          mark.setAttribute("role", "img");
          mark.setAttribute("aria-label", "Running");
          const link = facts.make("a", null, "", classes.link);
          link.setAttribute("href", "#fact5-session");
          const text = document.createTextNode(name);
          let textBox: HTMLElement | null = null;
          if (form === "base") {
            link.append(text);
          } else {
            textBox = facts.make(
              "span",
              form === "candidate" ? `fact5-cut-${width}` : null,
              "",
              classes.textBox
            );
            textBox.setAttribute("data-inbox-open-text", "");
            if (form === "candidate") {
              const underlined = facts.make("span", null, "", "underline");
              underlined.append(text);
              textBox.append(underlined);
            } else {
              textBox.append(text);
            }
            link.append(textBox);
          }
          agent.append(mark, link);
          host.append(agent);
          const dot = facts.make("span", null, "·", "shrink-0");
          dot.setAttribute("aria-hidden", "true");
          line.append(host, dot, facts.make("span", null, "5 minutes ago", "shrink-0"));
          return { form, host, line, mark, text, textBox, width };
        };
        const boxOf = (tag: string, box: string, identifier: string): HTMLElement => {
          const element = facts.make("span", identifier, "", box);
          element.setAttribute("data-inbox-open-text", "");
          element.append(tag === "a" ? facts.make("span", null, words, "underline") : words);
          return element;
        };
        const controlOf = (tag: string, label: string, underlined: boolean): HTMLElement => {
          const control = facts.make(tag, null, "");
          if (tag === "a") {
            control.className = underlined ? classes.link : classes.plainLink;
            control.setAttribute("href", `#fact5-${label}`);
          } else {
            control.setAttribute("type", "button");
          }
          return control;
        };

        facts.step = "build";
        const drawnBylines = (["narrow", "wide"] as const).flatMap((width, widthIndex) =>
          (["base", "candidate", "control"] as const).map((form, formIndex) => {
            const drawn = byline(form, width);
            placed(16, 16 + (widthIndex * 3 + formIndex) * 40, widths[width]).append(drawn.line);
            return drawn;
          })
        );
        // The base form is the words drawn in the control itself, as main draws them.
        for (const [index, { box, control: tag, name: label }] of cases.entries()) {
          const top = 280 + index * 48;
          const base = controlOf(tag, label, true);
          base.append(words);
          const candidate = controlOf(tag, label, true);
          candidate.append(boxOf(tag, box, `fact5-${label}-1`));
          const forms: [string, number, HTMLElement][] = [
            ["base", 16, base],
            ["candidate", 360, candidate],
          ];
          if (tag === "a") {
            const plain = controlOf(tag, label, false);
            plain.append(facts.make("span", null, words, box));
            forms.push(["control", 704, plain]);
          }
          for (const [form, left, control] of forms) {
            const holder = placed(left, top, 320);
            holder.id = `fact5-${label}-${form}`;
            holder.append(control);
          }
        }
        facts.take();
        await document.fonts.ready;
        const builtSettled = await facts.settle("fact5-build");

        // A changed key makes React delete the old box and place a new one in the control it
        // keeps. The new box holds the same words, so it still draws as the base form does.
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

        const measure = ({ host, line, mark, text, textBox }: (typeof drawnBylines)[number]) => {
          const holder = text.parentElement;
          if (holder === null) throw new Error("the byline's name stands in no element");
          const first = document.createRange();
          first.setStart(text, 0);
          first.setEnd(text, 1);
          const whole = document.createRange();
          whole.selectNodeContents(text);
          const ruler = new OffscreenCanvas(1, 1).getContext("2d");
          if (ruler === null) throw new Error("no 2d context to measure an ellipsis");
          const style = getComputedStyle(holder);
          ruler.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
          return {
            cutsItsName: textBox !== null && textBox.scrollWidth > textBox.clientWidth,
            ellipsisAdvance: ruler.measureText("…").width,
            first: facts.box(first),
            host: facts.clip(host),
            hostHeight: facts.box(host).height,
            line: facts.box(line),
            mark: facts.box(mark),
            nameEnd: facts.box(whole).right,
            textBox:
              textBox === null
                ? null
                : {
                    clientWidth: textBox.clientWidth,
                    clip: facts.clip(textBox),
                    scrollWidth: textBox.scrollWidth,
                  },
          };
        };

        // A class no style rule names draws nothing, and the drawing would not be the app's.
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
        const cutPaints = (width: "narrow" | "wide") => {
          const paints = facts.paints(`fact5-cut-${width}`);
          return { nonEmpty: paints.filter((paint) => !facts.empty(paint)).length, paints };
        };
        return {
          bylines: Object.fromEntries(
            drawnBylines.map((drawn) => [`${drawn.form}-${drawn.width}`, measure(drawn)] as const)
          ),
          controls: Object.fromEntries(controls),
          cut: { narrow: cutPaints("narrow"), wide: cutPaints("wide") },
          missingClasses: [...tokens]
            .filter((token) => !ruled.includes(`.${CSS.escape(token)}`))
            .sort(),
          settled: {
            build: builtSettled,
            ...Object.fromEntries(controls.map(([label, seen]) => [label, seen.settled] as const)),
          },
          supported: facts.supported,
          unreadableSheets,
          window: { height: innerHeight, width: innerWidth },
        };
      },
      {
        cases: CONTROL_CASES,
        classes: BYLINE_CLASSES,
        name: LONG_NAME,
        widths: BYLINE_WIDTHS,
        words: CONTROL_WORDS,
      }
    );

    // Off every row, so no shot draws a hover.
    await page.mouse.move(1272, 712);
    const shots: Record<string, string> = {};
    for (const id of SHOT_IDS) {
      const shot = await page.locator(`#fact5-${id}`).screenshot({ animations: "disabled" });
      const path = testInfo.outputPath(`fact-5-${id}.png`);
      writeFileSync(path, shot);
      await testInfo.attach(`fact-5-${id}`, { contentType: "image/png", path });
      shots[id] = shot.toString("base64");
    }
    const drawn = await page.evaluate(
      async ({ built, cases, contrast, shots, slack, tolerance }) => {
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
        // The stretches of a byline's shot, by the base's boxes: the host's own words, the state
        // mark, the name with its ellipsis, and what follows the host.
        const regionsOf = (width: "narrow" | "wide"): Region[] => {
          const base = geometry(`base-${width}`);
          const left = base.line.left;
          return [
            { from: 0, name: "words", to: base.mark.left - left },
            { from: base.mark.left - left, name: "mark", to: base.first.left - left },
            { from: base.first.left - left, name: "name", to: base.host.right - left },
            { from: base.host.right - left, name: "after", to: base.line.width },
          ];
        };

        // Where the cut line's ink ends inside its host, which is the ellipsis' right edge, and
        // whether the underline under the name reaches under the ellipsis. The background is the
        // median of the shot's top row, which stands above the words.
        const readCut = (form: "base" | "candidate" | "control") => {
          const drawnLine = geometry(`${form}-narrow`);
          const shot = image(`line-${form}-narrow`);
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
          if (inkRight === null) {
            return {
              background,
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
          let ellipsisUnderlineInk: number | null = null;
          if (underlineRow !== null) {
            ellipsisUnderlineInk = 0;
            for (
              let x = Math.round(inkRight - 0.75 * drawnLine.ellipsisAdvance);
              x < inkRight;
              x += 1
            ) {
              if (ink(x, underlineRow)) ellipsisUnderlineInk += 1;
            }
          }
          return {
            background,
            ellipsisUnderlineInk,
            inkRight: inkRight + drawnLine.line.left,
            underlineCoverage: coverage,
            underlineRow,
          };
        };

        const base = readCut("base");
        const candidate = readCut("candidate");
        const hostRight = geometry("base-narrow").host.right;
        return {
          comparisons: Object.fromEntries([
            ...(["narrow", "wide"] as const).flatMap((width) =>
              (["candidate", "control"] as const).map(
                (form) =>
                  [
                    `line-${form}-${width}`,
                    compare(`line-base-${width}`, `line-${form}-${width}`, regionsOf(width)),
                  ] as const
              )
            ),
            ...cases.flatMap(({ control, name }) =>
              (control === "a" ? ["candidate", "control"] : ["candidate"]).map(
                (form) =>
                  [`${name}-${form}`, compare(`${name}-base`, `${name}-${form}`, [])] as const
              )
            ),
          ]),
          cuts: {
            base,
            candidate,
            control: readCut("control"),
            // The candidate's ink end against the base's, and each against its host's right edge.
            gap:
              base.inkRight === null || candidate.inkRight === null
                ? null
                : candidate.inkRight - base.inkRight,
            hostRight,
            withinHost: {
              base: base.inkRight !== null && base.inkRight <= hostRight + 1,
              candidate:
                candidate.inkRight !== null &&
                candidate.inkRight <= geometry("candidate-narrow").host.right + 1,
            },
          },
        };
      },
      {
        built,
        cases: CONTROL_CASES,
        contrast: INK_CONTRAST,
        shots,
        slack: DIFFERING_PIXELS,
        tolerance: CHANNEL_TOLERANCE,
      }
    );
    const chromium = await report(testInfo, browser, "fact-5", { built, drawn });

    expectDecidable(chromium, "fact 5", built);
    expect(
      built.unreadableSheets,
      "these style sheets of the app's page could not be read, so fact 5 cannot tell whether the app's CSS draws every class it uses"
    ).toEqual([]);
    expect(
      built.missingClasses,
      "the app's style sheet has no rule for these classes, so fact 5 cannot draw the bylines in the app's CSS"
    ).toEqual([]);
    const baseNarrow = built.bylines["base-narrow"];
    const baseWide = built.bylines["base-wide"];
    expect(
      baseNarrow.nameEnd,
      `the narrow line does not cut the long name in the base drawing (the name ends at x ${baseNarrow.nameEnd}, the host at x ${baseNarrow.host.right}), so fact 5 cannot compare a cut`
    ).toBeGreaterThan(baseNarrow.host.right + 1);
    expect(
      baseWide.nameEnd,
      `the wide line cuts the long name in the base drawing (the name ends at x ${baseWide.nameEnd}, the host at x ${baseWide.host.right}), so fact 5 cannot compare a whole name`
    ).toBeLessThanOrEqual(baseWide.host.right);
    expect(
      drawn.cuts.base.underlineRow,
      "the base drawing's shot shows no underline under the cut name, so fact 5 cannot read one"
    ).not.toBeNull();

    for (const width of WIDTHS) {
      const base = built.bylines[`base-${width}`];
      const candidate = built.bylines[`candidate-${width}`];
      expect
        .soft(
          drawn.comparisons[`line-candidate-${width}`].matches,
          `the candidate byline does not draw as the base at the ${width} width: ${JSON.stringify(drawn.comparisons[`line-candidate-${width}`])}`
        )
        .toBe(true);
      expect
        .soft(
          drawn.comparisons[`line-control-${width}`].matches,
          `the byline whose box draws no underline of its own draws as the base at the ${width} width, so the comparison cannot see an underline`
        )
        .toBe(false);
      expect
        .soft(
          Math.abs(candidate.hostHeight - base.hostHeight),
          `the candidate's host is ${candidate.hostHeight} px tall at the ${width} width, the base's ${base.hostHeight} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.first.bottom - base.first.bottom),
          `the candidate's name stands on y ${candidate.first.bottom} at the ${width} width, the base's on y ${base.first.bottom} (the bottom of each first letter's text box)`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          Math.abs(candidate.first.left - base.first.left),
          `the candidate's name starts at x ${candidate.first.left} at the ${width} width, the base's at x ${base.first.left}`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          built.cut[width].nonEmpty,
          `Chromium ${chromium} made no entry with a non-empty intersection for the candidate's name box at the ${width} width`
        )
        .toBeGreaterThan(0);
    }
    expect
      .soft(
        built.bylines["candidate-narrow"].cutsItsName,
        "the candidate's box holds the whole long name at the narrow width, so it cuts nothing"
      )
      .toBe(true);
    expect
      .soft(
        Math.abs(drawn.cuts.gap ?? Number.POSITIVE_INFINITY),
        `the candidate's cut ends its ink at x ${drawn.cuts.candidate.inkRight}, the base's at x ${drawn.cuts.base.inkRight}; the host ends at x ${drawn.cuts.hostRight}`
      )
      .toBeLessThanOrEqual(1);
    expect
      .soft(drawn.cuts.withinHost, `a cut's ink passes its host's right edge`)
      .toEqual({ base: true, candidate: true });
    expect
      .soft(drawn.cuts.base.ellipsisUnderlineInk, "the base drawing's ellipsis is underlined")
      .toBe(0);
    expect
      .soft(drawn.cuts.candidate.underlineRow, "the candidate's cut name draws no underline")
      .not.toBeNull();
    expect
      .soft(drawn.cuts.candidate.ellipsisUnderlineInk, "the candidate's ellipsis is underlined")
      .toBe(0);

    for (const { name } of CONTROL_CASES) {
      const seen = built.controls[name];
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
