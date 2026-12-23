/** @stack real two readers share one document's live room: one edits while the other's page
 *  reports where each block and mark of it stands to its margin, and the row reads that report */
import type { PlacementReport } from "../web/src/features/doc/block-places";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST } from "./big-document";
import { documentEditor, expectMark, openSpec, placeCaret } from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const EDITED = "Paragraph 10 with some words in it.";
const GROWTH = ` It goes on${" and on".repeat(80)}.`;
const INSERTED = "A block inserted above the marks.";
const COMMENTED = "Paragraph 300 with";
const SUGGESTED = "Item 301a";
const ASKED = "Child 302";

type CountWindow = { placementReportCount: number };

const QUIET_FRAMES = 10;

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

type Places = Record<string, { pos: number; top: number }>;

type CheckedReport = {
  blocks: number;
  marks: Places;
  mismatch: string | null;
  readBlocks: boolean;
};

type LastReport = { blocks: number; marks: Places; mismatch: string | null };

type CheckWindow = CountWindow & {
  placementChecks: {
    checked: CheckedReport[];
    ids(): string[];
    last(): LastReport | null;
  };
};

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

// SLOW(>=2s): two readers open a 1804-block document and compare each edit's report with a full read.
test(`placements equal a full read ${BLOCKS}`, async ({ browser, page }) => {
  test.setTimeout(240_000);
  await page.addInitScript(checkReports);
  await createProject({ key: "CORE", name: "CORE" });
  const issue = await createIssue({
    project: "CORE",
    spec: bigDocument(),
    title: "Placements",
  });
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
    await page.bringToFront();
    await expect
      .poll(() => page.evaluate(() => document.visibilityState), {
        message: "the observing reader has a visible layout",
      })
      .toBe("visible");
    await expect(editor.locator(".proof-mark-new"), "seed marks are stable").toHaveCount(0);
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
      expect(first?.readBlocks, "the wrapped paragraph's report read every block").toBe(true);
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
      expect(first?.readBlocks, "the inserted block's report read every block").toBe(true);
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
