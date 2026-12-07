/** @stack real two readers share one document's live room: one types while the other, with the
 *  editor focused, holds a selection, and each row reads what a remote character costs that
 *  reader */
// What another reader's typing costs a reader who holds a selection over a whole document, with
// the editor focused. On each remote change y-prosemirror's sync plugin asks its in-view
// test, `_isDomSelectionInView`, whether the reader's selection is in the viewport. Unpatched,
// that test measured the range from the anchor to the focus, so with Mod+A it laid out and
// measured the whole document for each character; patched
// (`patches/y-prosemirror@1.3.7.patch`), it measures the focus point alone.
//
// Each row opens a 1804-block document with no fold in two readers' pages at once. This reader
// puts the caret at the end of the first paragraph and, for `select-all`, presses Mod+A; the
// other reader types 20 characters at the end of the document. Each run is one of two kinds, and
// its `OBS` line names which:
//
// - A timing run, the default, prints the reader's busy time per remote character, from the
//   main-thread task time Chromium reports (the CDP `TaskDuration` metric). It adds nothing to
//   the page, so nothing of the reading is the measurement's own.
// - An audit run, `IN_VIEW_AUDIT=1`, prints every box the in-view test read and reports no time.
//   An init script wraps `Range.prototype.getClientRects`, `Range.prototype.getBoundingClientRect`
//   and `Element.prototype.getBoundingClientRect`, and records each call made from inside
//   `_isDomSelectionInView`, which it finds by name in the call's stack: its kind, the length of
//   the text it measured, and whether it reached beyond the focus's own node - the text node the
//   focus is in, or at an element boundary the node next to the focus. Taking a stack and a
//   range's text for each call costs the page time, which is why a timing run takes neither.
//
// The rows assert what makes a reading mean what it says - the editor focused, the selection held
// before and after the typing, and, in an audit, the in-view test run - and neither a time nor a
// box: the check compares these readings across two builds, the one with the patch and the same
// build without it, each row run alone in its page with a fresh stack, alternating over 12 pairs.
// The file is a wall-clock file (`clockSpecNames` in `e2e/configurations.ts`), so it runs in
// `chromium-alone` alone, which a command names with its one worker:
//
//   bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 \
//     e2e/selection-in-view-cost.e2e.ts -g 'S select-all 1804'
import { createIssue, createProject } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { type CDPSession, expect, type Page, test } from "./test";
import { asUser } from "./users";

const SECTIONS = 600;
/** The opening paragraph and heading, three blocks in each section, and the closing heading and
 *  paragraph. */
const BLOCKS = SECTIONS * 3 + 4;
const LAST = "Outside paragraph";
const TYPED = "abcdefghijklmnopqrst";
/** Whether this run audits the in-view test's boxes rather than timing the reader's page. */
const AUDIT = process.env.IN_VIEW_AUDIT === "1";
/** How long a window `quiet` reads the page's task time across. */
const QUIET_WINDOW_MS = 500;
/** The most task time, in seconds, a quiet window may hold: a tenth of the window. */
const QUIET_TASK_S = 0.05;

/** The caret each row starts from: collapsed at the end of the first paragraph, holding no text. */
const CARET_IN_INTRO = {
  collapsed: true,
  focusParagraph: expect.stringContaining("Intro paragraph"),
  text: "",
};
/** What the reader's selection holds in each row, before the other reader types and after: the
 *  caret, or what Mod+A leaves, every block from the first to the last. */
const HELD = {
  caret: { after: CARET_IN_INTRO, before: CARET_IN_INTRO },
  "select-all": {
    after: {
      collapsed: false,
      text: expect.stringMatching(new RegExp(`Intro paragraph[\\s\\S]*${LAST}${TYPED}`)),
    },
    before: {
      collapsed: false,
      text: expect.stringMatching(new RegExp(`Intro paragraph[\\s\\S]*${LAST}`)),
    },
  },
};

/** One box the in-view test read in an audit run: the call that read it, whether what it
 *  measured reaches beyond the focus's own node, and the length of the text it measured. */
type BoxRead = { beyond: boolean; kind: string; length: number };

/** The page's record of the in-view test's boxes, which `auditInViewBoxes` keeps. */
type AuditWindow = { inViewBoxes: BoxRead[] };

/** The document of the round-12 tester rows: an opening paragraph and heading, then 600 sections
 *  of a heading, a paragraph and a nested list each, then a closing heading and paragraph. */
function bigDocument(): string {
  const blocks = ["Intro paragraph", "# Top"];
  for (let i = 0; i < SECTIONS; i++) {
    blocks.push(
      `## Section ${i}`,
      `Paragraph ${i} with some words in it.`,
      `- Item ${i}a\n  - Child ${i}`
    );
  }
  blocks.push("# End", LAST);
  return `${blocks.join("\n\n")}\n`;
}

/** The audit's init script: it records each box y-prosemirror's in-view test reads, in
 *  `window.inViewBoxes`. Playwright runs it in the page before the page's own scripts, so it
 *  wraps the three methods before the editor is built. */
function auditInViewBoxes(): void {
  const boxes: BoxRead[] = [];
  (window as unknown as AuditWindow).inViewBoxes = boxes;
  const inView = () => (new Error().stack ?? "").includes("_isDomSelectionInView");
  // The focus's own node: the text node the focus is in or, at an element boundary, the node
  // next to the focus - the child at the focus offset, else the one before it.
  const ownNode = (): Node | null => {
    const selection = document.getSelection();
    const focus = selection?.focusNode ?? null;
    if (selection === null || focus === null) return null;
    if (focus.nodeType === Node.TEXT_NODE) return focus;
    const { childNodes } = focus;
    return childNodes[selection.focusOffset] ?? childNodes[selection.focusOffset - 1] ?? focus;
  };
  for (const name of ["getClientRects", "getBoundingClientRect"] as const) {
    const original = Range.prototype[name];
    Object.defineProperty(Range.prototype, name, {
      configurable: true,
      value(this: Range) {
        // This reads the stack of this very call, not the page, so one instant is the answer.
        if (inView()) {
          const own = ownNode();
          let beyond = true;
          if (own?.parentNode) {
            const around = document.createRange();
            around.selectNode(own);
            beyond =
              around.compareBoundaryPoints(Range.START_TO_START, this) > 0 ||
              around.compareBoundaryPoints(Range.END_TO_END, this) < 0;
          }
          boxes.push({ beyond, kind: `Range.${name}`, length: this.toString().length });
        }
        return Reflect.apply(original, this, []);
      },
      writable: true,
    });
  }
  const elementBox = Element.prototype.getBoundingClientRect;
  Object.defineProperty(Element.prototype, "getBoundingClientRect", {
    configurable: true,
    value(this: Element) {
      // This reads the stack of this very call, not the page, so one instant is the answer.
      if (inView()) {
        const length = (this.textContent ?? "").length;
        boxes.push({ beyond: this !== ownNode(), kind: "Element.getBoundingClientRect", length });
      }
      return Reflect.apply(elementBox, this, []);
    },
    writable: true,
  });
}

/** An audit's boxes for its `OBS` line: for each kind of call, how many read the focus's own
 *  node, how many reached beyond it and the widest text one measured; and over every call, how
 *  many reached beyond and the widest. */
function auditReading(boxes: BoxRead[]) {
  const reads: Record<string, { beyond: number; own: number; widest: number }> = {};
  for (const box of boxes) {
    reads[box.kind] ??= { beyond: 0, own: 0, widest: 0 };
    const read = reads[box.kind];
    if (box.beyond) read.beyond += 1;
    else read.own += 1;
    read.widest = Math.max(read.widest, box.length);
  }
  return {
    beyond: boxes.filter((box) => box.beyond).length,
    reads,
    run: "audit",
    widest: Math.max(0, ...boxes.map((box) => box.length)),
  };
}

/** The page's main-thread task time so far, in seconds, as Chromium reports it. */
async function taskSeconds(cdp: CDPSession): Promise<number> {
  const { metrics } = await cdp.send("Performance.getMetrics");
  return metrics.find((metric) => metric.name === "TaskDuration")?.value ?? 0;
}

/** Waits until the page's main thread is quiet: under `QUIET_TASK_S` of task time across one
 *  `QUIET_WINDOW_MS` window, so a reading starts and ends with none of the page's work in
 *  flight. Each attempt spends its own window, so the next one starts at once. */
async function quiet(page: Page, cdp: CDPSession): Promise<void> {
  await expect
    .poll(
      async () => {
        const start = await taskSeconds(cdp);
        // The window is the measure itself: the task time the page spends across it is what says
        // that the page's own work, its build or the last remote character, has finished.
        await page.waitForTimeout(QUIET_WINDOW_MS);
        return (await taskSeconds(cdp)) - start;
      },
      { intervals: [0], timeout: 60_000 }
    )
    .toBeLessThan(QUIET_TASK_S);
}

/** The page's selection, or null when it holds none: whether it is collapsed, its text, and the
 *  text of the paragraph its focus is in. */
function selectionOf(page: Page) {
  return page.evaluate(() => {
    const selection = window.getSelection();
    if (selection === null || selection.rangeCount === 0) return null;
    const focus = selection.focusNode;
    const element = focus instanceof Element ? focus : focus?.parentElement;
    return {
      collapsed: selection.isCollapsed,
      focusParagraph: element?.closest("p")?.textContent ?? null,
      text: selection.toString(),
    };
  });
}

for (const mode of ["select-all", "caret"] as const) {
  // SLOW(>=2s): two readers open a 1804-block document, and one types 20 characters a tenth of a
  // second apart while the other's page applies each one, then waits for its page to go quiet.
  test(`S ${mode} ${BLOCKS}`, async ({ browser, page }) => {
    // Each page builds 1804 blocks, the typing takes two seconds and each remote character costs
    // the unpatched build's reader a quarter of a second or more; four times the default is room.
    test.setTimeout(240_000);
    if (AUDIT) await page.addInitScript(auditInViewBoxes);
    await createProject({ key: "CORE", name: "CORE" });
    const issue = await createIssue({
      project: "CORE",
      spec: bigDocument(),
      title: "In-view cost",
    });
    const editor = documentEditor(page);
    const bob = await asUser(browser, "bob");
    try {
      const other = await bob.newPage();
      await Promise.all([openSpec(page, issue.key, LAST), openSpec(other, issue.key, LAST)]);
      await placeCaret(other, "after", LAST);

      await placeCaret(page, "after", "Intro paragraph");
      if (mode === "select-all") await page.keyboard.press("ControlOrMeta+a");
      await expect.poll(() => selectionOf(page)).toMatchObject(HELD[mode].before);
      await expect(editor).toBeFocused();

      const cdp = await page.context().newCDPSession(page);
      await cdp.send("Performance.enable");
      await quiet(page, cdp);
      if (AUDIT) {
        await page.evaluate(() => {
          (window as unknown as AuditWindow).inViewBoxes.length = 0;
        });
      }
      const before = await taskSeconds(cdp);

      await other.keyboard.type(TYPED, { delay: 100 });
      await expect(editor).toContainText(`${LAST}${TYPED}`, { timeout: 60_000 });
      await quiet(page, cdp);
      const after = await taskSeconds(cdp);

      if (AUDIT) {
        const boxes = await page.evaluate(() => (window as unknown as AuditWindow).inViewBoxes);
        console.log(`OBS S.${mode}.${BLOCKS}.audit ${JSON.stringify(auditReading(boxes))}`);
        expect(boxes.length, "the boxes the in-view test read while bob typed").toBeGreaterThan(0);
      } else {
        const busyPerChar = Math.round(((after - before) * 1000) / TYPED.length);
        const reading = { busyPerChar, run: "timing" };
        console.log(`OBS S.${mode}.${BLOCKS}.timing ${JSON.stringify(reading)}`);
      }
      await expect(editor).toBeFocused();
      await expect.poll(() => selectionOf(page)).toMatchObject(HELD[mode].after);
    } finally {
      await bob.close();
    }
  });
}
