/** @stack real two readers share one document's live room: one edits while the other's page
 *  reports where each block and mark of it stands to its margin, and each row reads that report */
// Where the blocks and marks of a document stand, as a reader's page reports them to its margin
// on each change, here another reader's. The editor measures only the top-level blocks a change
// touched and shifts the places below them, and measures every block only where it cannot follow
// the change (`createPlacementReader` in `packages/proof-editor/src/editor-placements.ts`). Each
// row opens the 1804-block document of `selection-in-view-cost.e2e.ts` (`big-document.ts`) in two
// readers' pages, and the page under test reports each placement to an init script through
// `window.__dispatchPlacementReport`, which a page without one never builds a report for.
//
// - `placement cost <mode>`, for a caret at the end of the first paragraph and for Mod+A: the
//   other reader types 20 characters at the end of the document, waiting for each change's
//   report before the next character. Chromium profiles each change separately (the CDP
//   `Profiler`, sampling every 100 us). The row writes `placement-<mode>-<character number>.cpuprofile`
//   files for a source-map profile reader, plus each report's time and full-read count.
//   It asserts no time: it asserts that the editor kept the caret or the selection, that each
//   character was reported, and that no report of it read every block.
// - `placements equal a full read`: with a comment, a suggestion and an ask anchored below the
//   edit, the other reader types a character, then text that wraps its paragraph onto more
//   lines, then a new block above the marks. The init script reads every block and mark afresh
//   inside each report, in the page and the layout the report was read in (`fullRead`, the
//   editor's `readPlacementsAfresh`, with no place kept), and each report must equal it: every
//   block and mark id in order, each with its position and top. After each change the margin's
//   last report must equal a full read made then, and hold the change: the character moves each
//   mark by one position, and the wrapped text and the new block move each mark down. The
//   character's report must have kept the places, and the first report of each of the other two
//   that moves the marks must equal its full read.
//
// The file is a wall-clock file (`clockSpecNames` in `e2e/configurations.ts`), so it runs in
// `chromium-alone` alone, the one engine with the CDP profiler, which a command names with its
// one worker:
//
//   bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 \
//     e2e/block-places.e2e.ts
import { writeFile } from "node:fs/promises";
import type { PlacementReport } from "../web/src/features/doc/LiveDocumentBody";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { documentEditor, expectMark, openSpec, placeCaret } from "./editor";
import { frameAndTask } from "./focus";
import { median } from "./shard-split";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The paragraph the other reader edits in the comparison row, above every mark. */
const EDITED = "Paragraph 10 with some words in it.";
/** Text typed at once into that paragraph, which wraps it onto more lines at any width. */
const GROWTH = ` It goes on${" and on".repeat(80)}.`;
const INSERTED = "A block inserted above the marks.";
/** The quotes the three anchored writes stand over: a paragraph, a list item and a nested list
 *  item, all below the edit. */
const COMMENTED = "Paragraph 300 with";
const SUGGESTED = "Item 301a";
const ASKED = "Child 302";

/** How many reports the page has made, which each row's init script counts. */
type CountWindow = { placementReportCount: number };

/** How many frames pass with no report before the reports are taken as done. */
const QUIET_FRAMES = 10;

/** Waits until the page has reported and then drawn `QUIET_FRAMES` frames, each with the task
 *  after it, with no report: what the editor's build and the layout around it moved has been
 *  reported, so a report after this is the next change's. It counts frames, not time, so a
 *  loaded machine stretches the wait rather than cutting it short. */
async function reportsSettled(page: Page): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(async (frames) => {
          const counted = window as unknown as CountWindow;
          const before = counted.placementReportCount;
          for (let frame = 0; frame < frames; frame += 1) {
            const { promise, resolve } = Promise.withResolvers<void>();
            requestAnimationFrame(() => setTimeout(resolve, 0));
            await promise;
          }
          return before > 0 && counted.placementReportCount === before;
        }, QUIET_FRAMES),
      { intervals: [0], message: "the page's reports went quiet", timeout: 60_000 }
    )
    .toBe(true);
}

/** One report's time and whether it read every block, in a profile row. */
type ReportCost = { ms: number; readBlocks: boolean };

/** The page's record of its reports in a profile row, which `recordCosts` keeps. */
type CostWindow = CountWindow & { placementCosts: ReportCost[] };

/** The profile rows' init script: it keeps each report's time and whether it read every block,
 *  and reads nothing of its own. */
function recordCosts(): void {
  const costs: ReportCost[] = [];
  const recorded = window as unknown as CostWindow;
  recorded.placementCosts = costs;
  recorded.placementReportCount = 0;
  window.__dispatchPlacementReport = (report) => {
    costs.push({ ms: report.ms, readBlocks: report.readBlocks });
    recorded.placementReportCount += 1;
  };
}

/** Each place of a report, by id: its position in the document and its top below the editor. */
type Places = Record<string, { pos: number; top: number }>;

/** One report as the comparison row keeps it: whether it read every block, how many blocks it
 *  placed, where it placed each mark, and how it differs from the full read made inside it, or
 *  null where it does not. */
type CheckedReport = {
  blocks: number;
  marks: Places;
  mismatch: string | null;
  readBlocks: boolean;
};

/** The margin's last report against a full read made now. */
type LastReport = { blocks: number; marks: Places; mismatch: string | null };

/** The page's record in the comparison row, which `checkReports` keeps. */
type CheckWindow = CountWindow & {
  placementChecks: {
    checked: CheckedReport[];
    /** Every block id of the last report, in its order. */
    ids(): string[];
    /** The last report, read against a full read made at the call, or null before any. */
    last(): LastReport | null;
  };
};

/** The comparison row's init script: it reads every block and mark afresh inside each report and
 *  keeps how the report differs from that read. Playwright runs it before the page's own
 *  scripts. */
function checkReports(): void {
  const differs = (
    kind: string,
    reported: ReadonlyMap<string, { pos: number; top: number }>,
    read: ReadonlyMap<string, { pos: number; top: number }>
  ): string | null => {
    const given = [...reported];
    const fresh = [...read];
    if (given.length !== fresh.length) {
      return `${given.length} ${kind} placements where a full read has ${fresh.length}`;
    }
    for (const [index, [id, place]] of given.entries()) {
      const [freshId, freshPlace] = fresh[index];
      if (id !== freshId || place.pos !== freshPlace.pos || !Object.is(place.top, freshPlace.top)) {
        return `${kind} placement ${index}: ${id} at ${place.pos}, top ${place.top}, where a full read has ${freshId} at ${freshPlace.pos}, top ${freshPlace.top}`;
      }
    }
    return null;
  };
  const mismatch = (report: PlacementReport): string | null => {
    const read = report.fullRead();
    return (
      differs("block", report.blocks, read.blocks) ?? differs("mark", report.marks, read.marks)
    );
  };
  const checked: CheckedReport[] = [];
  let latest: PlacementReport | undefined;
  const recorded = window as unknown as CheckWindow;
  recorded.placementReportCount = 0;
  recorded.placementChecks = {
    checked,
    ids: () => (latest === undefined ? [] : [...latest.blocks.keys()]),
    last: () =>
      latest === undefined
        ? null
        : {
            blocks: latest.blocks.size,
            marks: Object.fromEntries(latest.marks),
            mismatch: mismatch(latest),
          },
  };
  window.__dispatchPlacementReport = (report) => {
    checked.push({
      blocks: report.blocks.size,
      marks: Object.fromEntries(report.marks),
      mismatch: mismatch(report),
      readBlocks: report.readBlocks,
    });
    latest = report;
    recorded.placementReportCount += 1;
  };
}

function checkedReports(page: Page): Promise<CheckedReport[]> {
  return page.evaluate(() => (window as unknown as CheckWindow).placementChecks.checked);
}

/** Waits until the margin's last report equals a full read of the page as it is and `holds`, and
 *  answers it. A report that never comes, or one that stays behind the page, fails the wait with
 *  what the last report then said. */
async function freshReport(
  page: Page,
  what: string,
  holds: (report: LastReport) => boolean
): Promise<LastReport> {
  const seen: { last: LastReport | null } = { last: null };
  await expect
    .poll(
      async () => {
        const last = await page.evaluate(() =>
          (window as unknown as CheckWindow).placementChecks.last()
        );
        seen.last = last;
        if (last === null) return "no report yet";
        return last.mismatch ?? (holds(last) ? "fresh" : "not this change yet");
      },
      { message: what, timeout: 60_000 }
    )
    .toBe("fresh");
  if (seen.last === null) throw new Error(`${what}: no report`);
  return seen.last;
}

for (const mode of ["caret", "select-all"] as const) {
  // SLOW(>=2s): two readers open a 1804-block document; each of twenty remote characters is
  // profiled separately and waits for its placement report before the next character.
  test(`placement cost ${mode} ${BLOCKS}`, async ({ browser, page }, testInfo) => {
    // Each page builds 1804 blocks and every remote character crosses the live room.
    test.setTimeout(240_000);
    await page.addInitScript(recordCosts);
    await createProject({ key: "CORE", name: "CORE" });
    const issue = await createIssue({
      project: "CORE",
      spec: bigDocument(),
      title: "Placement cost",
    });
    const editor = documentEditor(page);
    const bob = await asUser(browser, "bob");
    try {
      const other = await bob.newPage();
      await Promise.all([openSpec(page, issue.key, LAST), openSpec(other, issue.key, LAST)]);
      await expect(editor.locator(":scope > [data-block-id]")).toHaveCount(BLOCKS);
      expect(await editor.locator("[data-block-id]").count()).toBeGreaterThan(BLOCKS);
      await placeCaret(other, "after", LAST);
      await placeCaret(page, "after", FIRST);
      if (mode === "select-all") await page.keyboard.press("ControlOrMeta+a");
      const selection = () =>
        page.evaluate(() => {
          const held = window.getSelection();
          const focus = held?.focusNode;
          const element = focus instanceof Element ? focus : focus?.parentElement;
          return {
            collapsed: held?.isCollapsed,
            focusParagraph: element?.closest("p")?.textContent ?? null,
            text: held?.toString(),
          };
        });
      const held =
        mode === "caret"
          ? { collapsed: true, focusParagraph: FIRST, text: "" }
          : {
              collapsed: false,
              text: expect.stringMatching(new RegExp(`${FIRST}[\\s\\S]*${LAST}`)),
            };
      await expect.poll(selection).toMatchObject(held);
      await expect(editor).toBeFocused();
      // What the editor's build and the layout around it moved has been reported, in the fonts
      // the editor draws in, so the reports read below are the typing's own.
      await page.evaluate(async () => {
        await document.fonts.ready;
      });
      await reportsSettled(page);
      await page.evaluate(() => {
        (window as unknown as CostWindow).placementCosts.length = 0;
      });

      const cdp = await page.context().newCDPSession(page);
      await cdp.send("Profiler.enable");
      await cdp.send("Profiler.setSamplingInterval", { interval: 100 });
      const changes: { character: string; ms: number; profile: string; reports: ReportCost[] }[] =
        [];
      let typed = "";
      for (const character of TYPED) {
        const from = await page.evaluate(
          () => (window as unknown as CostWindow).placementCosts.length
        );
        await cdp.send("Profiler.start");
        await other.keyboard.type(character);
        typed += character;
        await expect(editor).toContainText(`${LAST}${typed}`, { timeout: 60_000 });
        await expect
          .poll(() => page.evaluate(() => (window as unknown as CostWindow).placementCosts.length))
          .toBeGreaterThan(from);
        // A report the character asked for is read in the next animation frame
        // (`LiveDocumentBody`), so by then it has run.
        await frameAndTask(page);
        const { profile } = await cdp.send("Profiler.stop");
        const reports = await page.evaluate(
          (from) => (window as unknown as CostWindow).placementCosts.slice(from),
          from
        );
        const path = testInfo.outputPath(`placement-${mode}-${typed.length}.cpuprofile`);
        await writeFile(path, JSON.stringify(profile));
        await testInfo.attach(`placement-${mode}-${typed.length}.cpuprofile`, {
          contentType: "application/json",
          path,
        });
        changes.push({
          character,
          ms: reports.reduce((sum, report) => sum + report.ms, 0),
          profile: path,
          reports,
        });
      }
      const costs = changes.flatMap((change) => change.reports);
      const times = changes.map((change) => change.ms).sort((a, b) => a - b);
      const reading = {
        changes,
        fullReads: costs.filter((cost) => cost.readBlocks).length,
        maxMs: times.at(-1) ?? 0,
        medianMs: median(times),
        msPerChar: times.reduce((sum, ms) => sum + ms, 0) / TYPED.length,
        reports: costs.length,
        run: "profile",
      };
      console.log(`OBS P.${mode}.${BLOCKS}.profile ${JSON.stringify(reading)}`);

      expect(costs.length, "the reports of the characters bob typed").toBeGreaterThan(0);
      expect(
        costs.filter((cost) => cost.readBlocks),
        "reports of bob's characters that read every block"
      ).toEqual([]);
      await expect(editor).toBeFocused();
      await expect.poll(selection).toMatchObject(held);
      if (mode === "select-all") {
        await expect.poll(selection).toMatchObject({
          text: expect.stringMatching(new RegExp(`${LAST}${TYPED}`)),
        });
      }
    } finally {
      await bob.close();
    }
  });
}

// SLOW(>=2s): two readers open a 1804-block document with three anchored writes, and each report
// of the three changes reads every block and mark a second time to compare.
test(`placements equal a full read ${BLOCKS}`, async ({ browser, page }) => {
  // Each page builds 1804 blocks, and each report the comparison makes reads them all again.
  test.setTimeout(240_000);
  await page.addInitScript(checkReports);
  await createProject({ key: "CORE", name: "CORE" });
  const issue = await createIssue({
    project: "CORE",
    spec: bigDocument(),
    title: "Placements",
  });
  // Anchored writes are seeded one at a time: each holds its transaction across the document
  // work that stamps its mark.
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: COMMENTED },
    body: "Is this where it stands?",
  });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: SUGGESTED },
    body: "Name the item.",
    suggestion: { replace_with: "Item renamed" },
  });
  const ask = await createAsk(issue.key, {
    anchor: { artifact: "spec", quote: ASKED },
    question: "Does this item stay?",
  });
  const marks = [
    { id: comment.anchor?.mark_id, quote: COMMENTED },
    { id: suggestion.anchor?.mark_id, quote: SUGGESTED },
    { id: ask.anchor?.mark_id, quote: ASKED },
  ].map(({ id, quote }) => {
    if (id === undefined) throw new Error(`the write on "${quote}" holds no mark`);
    return { id, quote };
  });
  const ids = marks.map((mark) => mark.id);
  const editor = documentEditor(page);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await Promise.all([openSpec(page, issue.key, LAST), openSpec(other, issue.key, LAST)]);
    await Promise.all(marks.map(({ id, quote }) => expectMark(page, id, quote)));
    await placeCaret(page, "after", FIRST);
    await placeCaret(other, "after", EDITED);
    await reportsSettled(page);
    const loaded = await freshReport(page, "the report of the opened document", (report) =>
      ids.every((id) => id in report.marks)
    );

    const typed = await test.step("a character, which resizes no block", async () => {
      await reportsSettled(page);
      const from = (await checkedReports(page)).length;
      await other.keyboard.type("x");
      await expect(editor).toContainText(`${EDITED}x`);
      const moved = (report: { marks: Places }) =>
        ids.every((id) => report.marks[id]?.pos === loaded.marks[id].pos + 1);
      const last = await freshReport(page, "the report of the character", moved);
      expect(ids.map((id) => last.marks[id].top)).toEqual(ids.map((id) => loaded.marks[id].top));
      const first = (await checkedReports(page)).slice(from).find(moved);
      expect(first?.readBlocks, "the character's report read every block").toBe(false);
      return last;
    });

    const grown = await test.step("text that wraps its paragraph onto more lines", async () => {
      await reportsSettled(page);
      const from = (await checkedReports(page)).length;
      await other.keyboard.insertText(GROWTH);
      await expect(editor).toContainText(`${EDITED}x${GROWTH}`);
      const moved = (report: { marks: Places }) =>
        ids.every((id) => (report.marks[id]?.top ?? 0) > typed.marks[id].top);
      const last = await freshReport(page, "the report of the wrapped paragraph", moved);
      const first = (await checkedReports(page)).slice(from).find(moved);
      expect(first?.mismatch, "the wrapped paragraph's report equals a full read").toBeNull();
      return last;
    });

    await test.step("a block inserted above the marks", async () => {
      await reportsSettled(page);
      const from = (await checkedReports(page)).length;
      const before = await page.evaluate(() =>
        (window as unknown as CheckWindow).placementChecks.ids()
      );
      await other.keyboard.press("Enter");
      await other.keyboard.insertText(INSERTED);
      await expect(editor).toContainText(INSERTED);
      const moved = (report: { blocks: number; marks: Places }) =>
        report.blocks > grown.blocks &&
        ids.every((id) => (report.marks[id]?.top ?? 0) > grown.marks[id].top);
      await freshReport(page, "the report of the inserted block", moved);
      const after = await page.evaluate(() =>
        (window as unknown as CheckWindow).placementChecks.ids()
      );
      expect(
        after.filter((id) => !before.includes(id)),
        "the inserted block's id"
      ).toHaveLength(1);
      const first = (await checkedReports(page)).slice(from).find(moved);
      expect(first?.mismatch, "the inserted block's report equals a full read").toBeNull();
    });

    const checked = await checkedReports(page);
    expect(
      checked.flatMap((report) => (report.mismatch === null ? [] : [report.mismatch])),
      "reports that differ from the full read made inside them"
    ).toEqual([]);
  } finally {
    await bob.close();
  }
});
