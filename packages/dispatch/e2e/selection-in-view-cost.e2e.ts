/** @stack real two readers share one document's live room: one types while the other, with the
 *  editor focused, holds a selection, and each row reads what a remote character costs that
 *  reader */
// What another reader's typing costs a reader who holds a selection over a whole document, with
// the editor focused (LINUX-2763 R11, dispatch://LINUX-2763/spec#b-r-selection-cost): step 2 of
// the check c-selection-cost. On each remote change y-prosemirror's sync plugin asks its in-view
// test, `_isDomSelectionInView`, whether the reader's selection is in the viewport. Unpatched,
// that test measured the range from the anchor to the focus, so with Mod+A it laid out and
// measured the whole document for each character; patched
// (`patches/y-prosemirror@1.3.7.patch`), it measures the focus point alone.
//
// Each row opens a 1804-block document with no fold for two readers. This reader puts the caret
// in the first paragraph and, for `select-all`, presses Mod+A; the other reader types 20
// characters at the end of the document. The row prints one `OBS` line: the reader's busy time
// per remote character, from the main-thread task time Chromium reports (the CDP `TaskDuration`
// metric), and the widest range the in-view test measured, as the length of its text. An init
// script counts those ranges: it wraps `Range.prototype.getClientRects` and
// `getBoundingClientRect` and records the text length of each range measured from inside
// `_isDomSelectionInView`, which it finds by name in the call's stack. In both rows the focus is
// in a text node, where the patched test reads the collapsed range at the focus and nothing else;
// its fallback for a focus with no rect, the box of an element, is no range and goes uncounted.
//
// The rows assert what makes a reading mean what it says - the editor focused, the selection held
// before and after the typing, and the in-view test run - and no time: the check compares these
// readings across two builds, the one with the patch and the same build without it, each row run
// alone in its page with a fresh stack, alternating over 12 pairs:
//
//   bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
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
/** How long a window `quiet` reads the page's task time across. */
const QUIET_WINDOW_MS = 500;
/** The most task time, in seconds, a quiet window may hold: a tenth of the window. */
const QUIET_TASK_S = 0.05;
/** The text of the selection Mod+A leaves, from the first block to the last, before the other
 *  reader types and after; and of a caret, which holds none. */
const WHOLE = new RegExp(`Intro paragraph[\\s\\S]*${LAST}`);
const WHOLE_TYPED = new RegExp(`Intro paragraph[\\s\\S]*${LAST}${TYPED}`);
const CARET = /^$/;

/** The page's record of the in-view test's reads, which `countInViewReads` keeps. */
type InViewWindow = { inViewReads: number[] };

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

/** The init script: it records the text length of each range y-prosemirror's in-view test
 *  measures, in `window.inViewReads`. Playwright runs it in the page before the page's own
 *  scripts, so it wraps the methods before the editor is built. */
function countInViewReads(): void {
  const lengths: number[] = [];
  (window as unknown as InViewWindow).inViewReads = lengths;
  for (const name of ["getClientRects", "getBoundingClientRect"] as const) {
    const original = Range.prototype[name];
    Object.defineProperty(Range.prototype, name, {
      configurable: true,
      value(this: Range) {
        if ((new Error().stack ?? "").includes("_isDomSelectionInView")) {
          lengths.push(this.toString().length);
        }
        return Reflect.apply(original, this, []);
      },
      writable: true,
    });
  }
}

/** The page's main-thread task time so far, in seconds, as Chromium reports it. */
async function taskSeconds(cdp: CDPSession): Promise<number> {
  const { metrics } = await cdp.send("Performance.getMetrics");
  return metrics.find((metric) => metric.name === "TaskDuration")?.value ?? 0;
}

/** Waits until the page's main thread is quiet: under `QUIET_TASK_S` of task time across one
 *  `QUIET_WINDOW_MS` window, so a reading starts and ends with none of the page's work in
 *  flight. */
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
      { timeout: 60_000 }
    )
    .toBeLessThan(QUIET_TASK_S);
}

/** The text of the page's selection. */
function selectionText(page: Page): Promise<string> {
  return page.evaluate(() => window.getSelection()?.toString() ?? "");
}

for (const mode of ["select-all", "caret"] as const) {
  // SLOW(>=2s): two readers open a 1804-block document, and one types 20 characters a tenth of a
  // second apart while the other's page applies each one, then waits for its page to go quiet.
  test(`S ${mode} ${BLOCKS}`, async ({ browser, page }) => {
    // Each page builds 1804 blocks, the typing takes two seconds and each remote character costs
    // the unpatched build's reader a quarter of a second or more; four times the default is room.
    test.setTimeout(240_000);
    await page.addInitScript(countInViewReads);
    await createProject({ key: "CORE", name: "CORE" });
    const issue = await createIssue({
      project: "CORE",
      spec: bigDocument(),
      title: "In-view cost",
    });
    await openSpec(page, issue.key, LAST);
    const editor = documentEditor(page);
    const bob = await asUser(browser, "bob");
    try {
      const other = await bob.newPage();
      await openSpec(other, issue.key, LAST);
      await placeCaret(other, "after", LAST);

      const [held, heldTyped] = mode === "select-all" ? [WHOLE, WHOLE_TYPED] : [CARET, CARET];
      await placeCaret(page, "after", "Intro paragraph");
      if (mode === "select-all") await page.keyboard.press("ControlOrMeta+a");
      await expect.poll(() => selectionText(page)).toMatch(held);
      await expect(editor).toBeFocused();

      const cdp = await page.context().newCDPSession(page);
      await cdp.send("Performance.enable");
      await quiet(page, cdp);
      await page.evaluate(() => {
        (window as unknown as InViewWindow).inViewReads.length = 0;
      });
      const before = await taskSeconds(cdp);

      await other.keyboard.type(TYPED, { delay: 100 });
      await expect(editor).toContainText(`${LAST}${TYPED}`, { timeout: 60_000 });
      await quiet(page, cdp);
      const after = await taskSeconds(cdp);

      const lengths = await page.evaluate(() => (window as unknown as InViewWindow).inViewReads);
      const reading = {
        busyPerChar: Math.round(((after - before) * 1000) / TYPED.length),
        inViewReads: lengths.length,
        widestInViewRange: Math.max(0, ...lengths),
      };
      console.log(`OBS S.${mode}.${BLOCKS} ${JSON.stringify(reading)}`);
      await expect(editor).toBeFocused();
      expect(lengths.length, "the in-view test's runs while bob typed").toBeGreaterThan(0);
      await expect.poll(() => selectionText(page)).toMatch(heldTyped);
    } finally {
      await bob.close();
    }
  });
}
