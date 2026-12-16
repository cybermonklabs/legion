/** The five Chromium facts the Inbox open's end rule rests on. Each row builds a page of its own,
 *  tags its text holders with `elementtiming` before their first paint, and reads Chromium's own
 *  Element Timing entries: (1) an element removed and inserted again, and one moved with
 *  `moveBefore`, each get a new entry and an insertion record; (2) an element painted below its
 *  scroller's fold gets an entry with an empty intersection, and none when scrolled into view;
 *  (3) a text holder attached whole gets one entry that covers all its lines; (4) a table cell
 *  outside its table's sideways scroller gets an empty entry or none, and the in-view rule calls
 *  it not in view; (5) a keyed inner text box in a focused link or button gets an entry of its
 *  own while the control keeps its element and focus, and draws the base's underline and cut.
 *  A row that cannot decide its fact fails and says why. Each row writes what it saw, with the
 *  Chromium version, to `<fact>.json` in its output directory and prints it.
 *
 *  @stack real Chromium's own paint entries, which no recording replays; no row reads the server,
 *  and each row's page is answered by a route. */
import { writeFileSync } from "node:fs";

import { inboxOpenInView } from "../web/src/lib/inbox-open-end";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";

test.describe.configure({ retries: 0 });
// The rows read no server, so the page's context stays signed out.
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
    element.style.cssText =
      "position: fixed; right: 8px; bottom: 8px; font-size: 12px; background: #fff;";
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

/** Each control a timed text box stands in, how the box lays out inside it, and the
 *  `text-decoration-line` both draw. A link's box carries an underline of its own, since a link's
 *  underline does not reach into an inline-block; a button draws none. */
const CONTROL_CASES = [
  {
    box: "box-inline-block underline",
    control: "a",
    decoration: "underline",
    name: "link-inline-block",
  },
  { box: "box-block underline", control: "a", decoration: "underline", name: "link-block" },
  { box: "box-inline-block", control: "button", decoration: "none", name: "button-inline-block" },
  { box: "box-block", control: "button", decoration: "none", name: "button-block" },
] as const;

/** A name too long for the byline's host at its width, so the host cuts it. */
const LONG_NAME = "reviewer session with a title much longer than the room the byline gives it";

test("fact 5: a keyed inner text box in a focused link or button gets its own entry while the control keeps its element and focus, and draws the base's underline and cut", async ({
  browser,
  page,
}, testInfo) => {
  // The byline as `AskHeader.tsx` draws it: a flex line whose `TruncatedText` host (`truncate
  // min-w-0`, Tailwind's `truncate`) cuts the line, holding "Asked by " and the session's name
  // (`SessionName.tsx`: a state mark and the link `dispatch-inline-link underline`), then a `Dot`
  // and the time. Below 1280 px on a coarse pointer the app's sheet pads `dispatch-inline-link`;
  // on this desktop page it adds nothing.
  await openFact(
    page,
    "fact-5",
    [
      "#controls, #bylines { padding: 16px; }",
      "#controls p { margin: 0 0 12px; }",
      ".link { color: #1d4ed8; }",
      ".underline { text-decoration-line: underline; }",
      ".box-inline-block { display: inline-block; }",
      ".box-block { display: block; }",
      "button { font: inherit; padding: 4px 8px; }",
      ".row { display: flex; min-width: 0; align-items: baseline; column-gap: 8px; width: 320px;",
      "  margin: 0 0 12px; white-space: nowrap; }",
      ".truncate { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }",
      ".min-w-0 { min-width: 0; }",
      ".shrink-0 { flex-shrink: 0; }",
      ".agent { min-width: 0; overflow-wrap: anywhere; }",
      ".mark { margin-right: 4px; display: inline-block; height: 8px; width: 8px; flex-shrink: 0;",
      "  border-radius: 9999px; vertical-align: middle; background: #15803d; }",
      ".cut-box { display: inline-block; text-decoration-line: underline; overflow: hidden;",
      "  text-overflow: ellipsis; white-space: nowrap; max-width: 100%; }",
    ].join("\n"),
    '<div id="controls"></div><div id="bylines"></div>'
  );
  const observed = await page.evaluate(
    async ({ cases, name }) => {
      const facts = window.__inboxOpenFacts;
      if (facts === undefined) throw new Error("the fact probe is not on the page");

      facts.step = "build";
      for (const { box, control: tag, name: label } of cases) {
        const holder = document.createElement("p");
        const control = facts.make(tag, null, "", tag === "a" ? "link underline" : undefined);
        control.id = `fact5-${label}`;
        if (tag === "a") control.setAttribute("href", `#fact5-${label}`);
        else control.setAttribute("type", "button");
        control.append(facts.make("span", `fact5-${label}-1`, "Name shown first", box));
        holder.append(control);
        facts.byId("controls").append(holder);
      }
      const byline = (side: "base" | "candidate") => {
        const row = facts.make("div", null, "", "row");
        const host = facts.make("span", `fact5-cut-${side}-host`, "Asked by ", "truncate min-w-0");
        const agent = facts.make("span", null, "", "agent");
        const mark = facts.make("span", null, "", "mark");
        mark.setAttribute("role", "img");
        mark.setAttribute("aria-label", "Running");
        const link = facts.make("a", null, "", "link dispatch-inline-link underline");
        link.setAttribute("href", `#byline-${side}`);
        // The base draws the name as an inline span inside the underlined link; the candidate
        // draws it inside a box of its own that carries the underline and the cut.
        const shown =
          side === "base"
            ? facts.make("span", null, name)
            : facts.make("span", "fact5-cut-candidate", name, "cut-box");
        link.append(shown);
        agent.append(mark, link);
        host.append(agent);
        const dot = facts.make("span", null, "·", "shrink-0");
        dot.setAttribute("aria-hidden", "true");
        row.append(host, dot, facts.make("span", null, "5 minutes ago", "shrink-0"));
        facts.byId("bylines").append(row);
        return { host, link, shown };
      };
      const base = byline("base");
      const candidate = byline("candidate");
      facts.take();
      const built = await facts.settle("fact5-build");

      const replace = async ({ box, name: label }: (typeof cases)[number]) => {
        const control = facts.byId(`fact5-${label}`);
        const firstBox = control.firstElementChild;
        control.focus();
        const focusedBefore = document.activeElement === control;
        const next = facts.make(
          "span",
          `fact5-${label}-2`,
          "Name shown after its key changed",
          box
        );
        // A changed key makes React delete the old box and place the new one, in that order,
        // inside the link or button it keeps.
        facts.step = `replace ${label}`;
        const replacedAt = performance.now();
        firstBox?.remove();
        control.append(next);
        facts.take();
        const focusedAfterReplace = document.activeElement === control;
        const settled = await facts.settle(`fact5-${label}-replace`);
        const second = facts.paints(`fact5-${label}-2`);
        return {
          decoration: {
            box: getComputedStyle(next).textDecorationLine,
            control: getComputedStyle(control).textDecorationLine,
          },
          first: facts.paints(`fact5-${label}-1`),
          focusedAfterPaint: document.activeElement === control,
          focusedAfterReplace,
          focusedBefore,
          newBoxPainted: facts.paintedAs(`fact5-${label}-2`, next),
          replacedAt,
          sameControl: document.getElementById(`fact5-${label}`) === control && control.isConnected,
          second,
          secondAfterReplace: second.filter((paint) => paint.renderTime > replacedAt).length,
          settled,
        };
      };
      const replaced = [];
      for (const controlCase of cases) {
        replaced.push([controlCase.name, await replace(controlCase)] as const);
      }
      const controls = Object.fromEntries(replaced);

      const firstLetter = (shown: HTMLElement): Box => {
        const range = document.createRange();
        const text = shown.firstChild;
        if (text === null) throw new Error("the byline's name has no text");
        range.setStart(text, 0);
        range.setEnd(text, 1);
        return facts.box(range);
      };
      const baseHost = facts.clip(base.host);
      const candidateHost = facts.clip(candidate.host);
      const baseShown = facts.box(base.shown);
      const candidateClip = facts.clip(candidate.shown);
      const baseLetter = firstLetter(base.shown);
      const candidateLetter = firstLetter(candidate.shown);
      const candidatePaints = facts.paints("fact5-cut-candidate");
      return {
        controls,
        cut: {
          base: {
            decoration: {
              link: getComputedStyle(base.link).textDecorationLine,
              shown: getComputedStyle(base.shown).textDecorationLine,
            },
            firstLetter: baseLetter,
            host: baseHost,
            hostPaints: facts.paints("fact5-cut-base-host"),
            // The base's name is an inline span with nothing between it and the host that clips,
            // so the host cuts it where it passes the host's right edge.
            overflowsHost: baseShown.right > baseHost.right + 1,
            shown: baseShown,
          },
          candidate: {
            boxClip: candidateClip,
            boxClientWidth: candidate.shown.clientWidth,
            boxScrollWidth: candidate.shown.scrollWidth,
            cutsItsName: candidate.shown.scrollWidth > candidate.shown.clientWidth,
            decoration: {
              link: getComputedStyle(candidate.link).textDecorationLine,
              shown: getComputedStyle(candidate.shown).textDecorationLine,
            },
            firstLetter: candidateLetter,
            host: candidateHost,
            hostPaints: facts.paints("fact5-cut-candidate-host"),
            nonEmptyPaints: candidatePaints.filter((paint) => !facts.empty(paint)).length,
            paints: candidatePaints,
            shown: facts.box(candidate.shown),
            // What shows of the box where the host clips it as well: the cut on the reading in
            // which the host's edge, and not the box's own, decides it.
            visibleRight: Math.min(candidateClip.right, candidateHost.right),
          },
          // The candidate's box draws its own ellipsis at its own right edge; the base's host
          // draws one at the host's right edge.
          cutRightGap: candidateClip.right - baseHost.right,
          firstLetterGap: candidateLetter.left - baseLetter.left,
          hostRightGap: candidateHost.right - baseHost.right,
        },
        settled: {
          built,
          ...Object.fromEntries(
            Object.entries(controls).map(([label, seen]) => [label, seen.settled] as const)
          ),
        },
        supported: facts.supported,
        window: { height: innerHeight, width: innerWidth },
      };
    },
    { cases: CONTROL_CASES, name: LONG_NAME }
  );
  const chromium = await report(testInfo, browser, "fact-5", observed);
  expectDecidable(chromium, "fact 5", observed);
  for (const { decoration, name } of CONTROL_CASES) {
    const seen = observed.controls[name];
    expect
      .soft(seen.first.length, `the first box in the ${name} control got no entry`)
      .toBeGreaterThan(0);
    expect
      .soft(
        seen.secondAfterReplace,
        `Chromium ${chromium} made no entry for the new box in the ${name} control after it replaced the first`
      )
      .toBeGreaterThan(0);
    expect
      .soft(seen.newBoxPainted, `no entry of the ${name} control names the new box as its element`)
      .toBe(true);
    expect
      .soft(
        seen.sameControl,
        `the ${name} control is not the element it was before the replacement`
      )
      .toBe(true);
    expect
      .soft(
        [seen.focusedBefore, seen.focusedAfterReplace, seen.focusedAfterPaint],
        `the ${name} control did not keep focus (before, after the replacement, after its paint)`
      )
      .toEqual([true, true, true]);
    expect
      .soft(
        seen.decoration,
        `the box in the ${name} control does not draw the control's text-decoration-line`
      )
      .toEqual({ box: decoration, control: decoration });
  }
  const { base, candidate } = observed.cut;
  expect
    .soft(base.overflowsHost, "the long name does not pass the host's edge in the base drawing")
    .toBe(true);
  expect
    .soft(candidate.cutsItsName, "the candidate's box holds the whole long name, so cuts nothing")
    .toBe(true);
  expect
    .soft(
      Math.abs(observed.cut.hostRightGap),
      "the base's and the candidate's hosts do not end at the same x"
    )
    .toBeLessThanOrEqual(1);
  expect
    .soft(candidate.decoration, "the candidate's box does not draw its link's text-decoration-line")
    .toEqual({ link: "underline", shown: "underline" });
  expect
    .soft(
      Math.abs(observed.cut.cutRightGap),
      `the candidate's box cuts the name at x ${candidate.boxClip.right}, ${observed.cut.cutRightGap} px from the host's right edge at x ${base.host.right}, where the base drawing cuts it`
    )
    .toBeLessThanOrEqual(1);
  expect
    .soft(
      Math.abs(observed.cut.firstLetterGap),
      `the candidate shows the name's first letter at x ${candidate.firstLetter.left}, the base at x ${base.firstLetter.left}`
    )
    .toBeLessThanOrEqual(1);
  expect
    .soft(
      candidate.nonEmptyPaints,
      `Chromium ${chromium} made no entry with a non-empty intersection for the candidate's box, so its name may not have painted at all`
    )
    .toBeGreaterThan(0);
});
