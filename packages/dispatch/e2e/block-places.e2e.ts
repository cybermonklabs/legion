/** @stack real two readers share one document's live room: one edits while the other's page
 *  reports where each block and mark of it stands to its margin, and each row reads that report */
import { writeFile } from "node:fs/promises";
import type { PlacementReport } from "../web/src/features/doc/block-places";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { documentEditor, expectMark, openSpec, placeCaret } from "./editor";
import { frameAndTask } from "./focus";
import { median } from "./shard-split";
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

type ReportCost = { ms: number; readBlocks: boolean };

type CostWindow = CountWindow & { placementCosts: ReportCost[] };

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

for (const mode of ["caret", "select-all"] as const) {
  // SLOW(>=2s): two readers open a 1804-block document; each of twenty remote characters is
  test(`placement cost ${mode} ${BLOCKS}`, async ({ browser, page }, testInfo) => {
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
