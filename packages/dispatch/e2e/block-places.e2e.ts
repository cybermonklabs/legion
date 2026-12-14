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
//   mark by one position, and the wrapped text and the new block move each mark down. The first
//   report of each change that moves the marks must not have read every block.
// - `placements equal a full read after each seeded step`: at 1440×900 and at 390×844, one
//   reader's page meets a seeded order of events that move places: an edit of its own, a fold
//   closed and opened, a picture that loads, a block with a picture that an agent's edit inserts
//   and whose picture then loads, a paragraph turned into a heading, the caret moving into one
//   open decision and then into another, a font face the row adds at runtime arriving, and in the
//   long document a diagram the worker redraws. After each event the page's reports settle, the
//   editor's box settles, and the reports settle again; then a full read must differ from the
//   one before the event (the event moved a place), and the last report must equal a full read
//   made in the same task. The short documents stay at the editor's minimum
//   height through every event, which the row asserts, so their events reach the reader with no
//   root resize; the caret's second move keeps the root's height too, which the row also asserts.
//   The pictures' answers and the face's file are held until their steps, so each load is an
//   event of its own. So are the decisions' asks, whose answer cards arrive a few frames after
//   the page's reports went quiet, while the row is settling the editor's box: the last report
//   and the full read are read in one task so that nothing lands between them.
//
// The file is a wall-clock file (`clockSpecNames` in `e2e/configurations.ts`), so it runs in
// `chromium-alone` alone, the one engine with the CDP profiler, which a command names with its
// one worker:
//
//   bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 \
//     e2e/block-places.e2e.ts
import { readFile, writeFile } from "node:fs/promises";
import type { PlacementReport } from "../web/src/features/doc/LiveDocumentBody";
import { createAsk, createComment, createIssue, createProject, editArtifact } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { blockControl, documentEditor, expectMark, openSpec, placeCaret } from "./editor";
import { frameAndTask } from "./focus";
import { settledValue } from "./settled";
import { median } from "./shard-split";
import { expect, type Locator, type Page, test } from "./test";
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
    /** Every block and mark place of the last report, or null before any. */
    places(): { blocks: Places; marks: Places } | null;
    /** The last report, read against a full read made at the call, or null before any. */
    last(): LastReport | null;
    /** Every block and mark place of a full read made at the call, or null before any report. */
    fresh(): { blocks: Places; marks: Places } | null;
  };
};

/** The comparison row's init script: it reads every block and mark afresh inside each report and
 *  keeps how the report differs from that read. Playwright runs it before the page's own
 *  scripts. Two tops are one place where they differ by at most half a pixel, as the reader's own
 *  comparisons allow. */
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
      const sameTop = Math.abs(place.top - freshPlace.top) <= 0.5;
      if (id !== freshId || place.pos !== freshPlace.pos || !sameTop) {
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
    places: () =>
      latest === undefined
        ? null
        : { blocks: Object.fromEntries(latest.blocks), marks: Object.fromEntries(latest.marks) },
    last: () =>
      latest === undefined
        ? null
        : {
            blocks: latest.blocks.size,
            marks: Object.fromEntries(latest.marks),
            mismatch: mismatch(latest),
          },
    fresh: () => {
      if (latest === undefined) return null;
      const read = latest.fullRead();
      return { blocks: Object.fromEntries(read.blocks), marks: Object.fromEntries(read.marks) };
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
      expect(first?.readBlocks, "the wrapped paragraph's report read every block").toBe(false);
      return last;
    });

    await test.step("a block inserted above the marks", async () => {
      await reportsSettled(page);
      const from = (await checkedReports(page)).length;
      const before = await page.evaluate(() =>
        (window as unknown as CheckWindow).placementChecks.ids()
      );
      // Another party inserts the block by an edit of the document, which moves no reader's
      // caret. The other reader's Enter would also take their caret out of the paragraph above:
      // that caret, held to the paragraph's last word, reflows its last lines when it goes, and a
      // read that takes the reflow with the insertion rightly reads every block.
      await editArtifact(
        issue.primary_artifact_id,
        { ops: [{ before: "heading:Section 11", markdown: INSERTED, op: "insert" }] },
        AGENT
      );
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
      expect(first?.readBlocks, "the inserted block's report read every block").toBe(false);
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

/** The seeds of the seeded comparison rows: a fixed list, so a failing order runs again as it was. */
const SEEDS = [11, 23, 37] as const;

/** The two widths the large-document cost row measures. */
const WIDTHS = [
  { label: "1440x900", viewport: { height: 900, width: 1440 } },
  { label: "390x844", viewport: { height: 844, width: 390 } },
] as const;

/** The agent whose edits insert a block, as `dispatch doc-edit` does. */
const AGENT = { actor: { id: "e2e-placements", kind: "session" as const }, as: "agent" as const };

/** `items` in an order drawn from `seed` (mulberry32), the same order for the same seed. */
function seededOrder<T>(items: readonly T[], seed: number): T[] {
  let state = seed >>> 0;
  const next = () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const order = [...items];
  for (let index = order.length - 1; index > 0; index -= 1) {
    const other = Math.floor(next() * (index + 1));
    [order[index], order[other]] = [order[other], order[index]];
  }
  return order;
}

/** A picture whose answer the page waits for until `release`: an SVG of a fixed size, so its load
 *  grows its block with no edit. */
async function heldPicture(page: Page, issueKey: string, slug: string) {
  const { promise, resolve } = Promise.withResolvers<void>();
  await page.route(`**/api/v1/issues/${issueKey}/artifacts/${slug}/versions/1*`, async (route) => {
    await promise;
    await route.fulfill({
      body: '<svg xmlns="http://www.w3.org/2000/svg" width="160" height="72"><rect width="160" height="72" fill="#888"/></svg>',
      contentType: "image/svg+xml",
      status: 200,
    });
  });
  return { release: resolve };
}

/** The issue's asks, from which the page draws each decision's answer card (`GET
 *  /api/v1/issues/<key>/asks`, `ownerAsksQueryOptions`), held until `release` and then handed on
 *  `QUIET_FRAMES + 1` frames later: after the page's reports went quiet, so the cards draw while
 *  the row settles the editor's box. A request the page makes after `release` goes on at once.
 *  `requested` counts the reads held. `drawn` waits until the page has what the release set off:
 *  each held read answered, the answer card of each of `decisions`, and each card's own read of
 *  its ask (`GET /api/v1/asks/<id>`, by the id the card carries in `data-ask-card`). */
async function heldAsks(page: Page, issueKey: string) {
  const { promise, resolve } = Promise.withResolvers<void>();
  let requested = 0;
  let answered = 0;
  let released = false;
  const askReads = new Set<string>();
  page.on("response", (response) => {
    const { pathname } = new URL(response.url());
    if (released && /^\/api\/v1\/asks\/[^/]+$/.test(pathname)) askReads.add(pathname);
  });
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${issueKey}/asks`,
    async (route) => {
      if (released || route.request().method() !== "GET") {
        await route.continue();
        return;
      }
      requested += 1;
      await promise;
      await page.evaluate(async (frames) => {
        for (let frame = 0; frame < frames; frame += 1) {
          const { promise, resolve } = Promise.withResolvers<void>();
          requestAnimationFrame(() => setTimeout(resolve, 0));
          await promise;
        }
      }, QUIET_FRAMES + 1);
      await route.continue();
      await route.request().response();
      answered += 1;
    }
  );
  return {
    release: () => {
      released = true;
      resolve();
    },
    requested: () => requested,
    drawn: async (decisions: readonly Locator[]) => {
      await expect
        .poll(() => answered, { message: "every held read of the asks was answered" })
        .toBe(requested);
      for (const decision of decisions) {
        const card = decision.locator("[data-ask-card]");
        await expect(card, "the decision's answer card").toBeVisible();
        const id = await card.getAttribute("data-ask-card");
        if (id === null) throw new Error("the answer card carries no ask id");
        await expect
          .poll(() => askReads.has(`/api/v1/asks/${id}`), { message: `card ${id} read its ask` })
          .toBe(true);
      }
    },
  };
}

/** How many places a full read after an event has that differ from the one before it: a place
 *  added, removed, or with another top. */
function movedPlaces(
  before: { blocks: Places; marks: Places },
  after: { blocks: Places; marks: Places }
): number {
  let moved = 0;
  for (const kind of ["blocks", "marks"] as const) {
    const ids = new Set([...Object.keys(before[kind]), ...Object.keys(after[kind])]);
    for (const id of ids) {
      const from = before[kind][id];
      const to = after[kind][id];
      if (from === undefined || to === undefined || Math.abs(from.top - to.top) > 0.5) moved += 1;
    }
  }
  return moved;
}

/** Two open decisions with the same options, a comment's words between them and one below:
 *  the caret moving from one into the other hides one option list and shows the other, which
 *  moves the words between them and leaves the root's height as it was. */
const DECISIONS = [
  ':::ask{#first urgency="med" multiple="false" state="open"}\nFirst question?\n\n- Yes\n- No\n:::',
  "Between the decisions",
  ':::ask{#second urgency="med" multiple="false" state="open"}\nSecond question?\n\n- Yes\n- No\n:::',
  "Below the decisions",
];

/** The face the font document's row adds, served under a file name of the row's own so that no
 *  other request of the page is held. Its ascent and descent overrides give it a taller box than
 *  the editor's own stack: a line's height is the line-height and stays, while a mark's box is its
 *  font's ascent and descent, so the swap moves each mark's top by a few pixels and leaves every
 *  block's box as it was. */
const ROW_FACE = "Placements Row Face";
const ROW_FACE_FILE = "placements-row-face.woff2";
const INTER = new URL("../web/src/fonts/inter/InterVariable-subset.woff2", import.meta.url);

/** Puts the row's face in front of the editor's own stack. The page requests the face's file at
 *  once, and until it arrives the text draws in the stack it had, so adding the face moves nothing. */
async function addRowFace(page: Page): Promise<void> {
  const stack = await documentEditor(page).evaluate(
    (editor) => getComputedStyle(editor).fontFamily
  );
  await page.addStyleTag({
    content: `@font-face { font-family: "${ROW_FACE}"; src: url("/${ROW_FACE_FILE}") format("woff2"); font-display: swap; ascent-override: 150%; descent-override: 50%; }
[role="textbox"][aria-label="Document editor"] { font-family: "${ROW_FACE}", ${stack}; }`,
  });
}

/** The documents of the seeded rows. Each `short` one stays at the editor's 24rem minimum height
 *  through all its events, so none of them resizes the root; `decisions` and `long` are taller.
 *  `last` is the text `openSpec` waits for. */
const DOCUMENTS = {
  "fold and edits": {
    blocks: [
      "## Folded",
      "Hidden one",
      "## Rest",
      "Local words",
      "Join me",
      "##Heading-to-be words",
      "Target words",
    ],
    last: "Target words",
    quotes: ["Target words"],
    short: true,
  },
  picture: {
    blocks: ["Target words", "Below the picture"],
    last: "Below the picture",
    quotes: ["Target words", "Below the picture"],
    short: true,
  },
  "inserted picture": {
    blocks: ["Peer anchor words", "Target words"],
    last: "Target words",
    quotes: ["Target words"],
    short: true,
  },
  decisions: {
    blocks: ["Intro words", ...DECISIONS],
    last: "Below the decisions",
    quotes: ["Between the decisions", "Below the decisions"],
    short: false,
  },
  // The row adds a face after the first report and holds its file: until the file arrives the
  // editor's text keeps its own stack (`font-display: swap`), and then it swaps into the face.
  font: {
    blocks: ["Target words", "Below words"],
    last: "Below words",
    quotes: ["Target words", "Below words"],
    short: true,
  },
  long: {
    blocks: [
      "```mermaid\ngraph LR\n  A --> B\n```",
      "Local words",
      "Join me",
      "Peer anchor words",
      "##Heading-to-be words",
      "Target words",
      ...DECISIONS,
      ...Array.from({ length: 30 }, (_, index) => `Filler paragraph ${index + 1}.`),
      "## Folded",
      "Hidden one",
      "## Rest",
      "Rest words",
    ],
    last: "Rest words",
    quotes: ["Target words", "Between the decisions", "Below the decisions"],
    short: false,
  },
} as const;

/** The places of a report that differ from a full read: a place missing from one of them, or
 *  with another position, or a top more than half a pixel away. Marks come first. */
function differences(
  reported: { blocks: Places; marks: Places },
  read: { blocks: Places; marks: Places }
): string[] {
  const found: string[] = [];
  for (const kind of ["marks", "blocks"] as const) {
    const ids = new Set([...Object.keys(reported[kind]), ...Object.keys(read[kind])]);
    for (const id of ids) {
      const given = reported[kind][id];
      const fresh = read[kind][id];
      if (given === undefined || fresh === undefined) {
        found.push(`${kind} ${id} ${given === undefined ? "missing" : "extra"}`);
      } else if (given.pos !== fresh.pos || Math.abs(given.top - fresh.top) > 0.5) {
        found.push(
          `${kind} ${id} at ${given.pos}, top ${given.top}, read ${fresh.pos}, top ${fresh.top}`
        );
      }
    }
  }
  return found;
}

for (const { label, viewport } of WIDTHS) {
  test.describe(`at ${label}`, () => {
    test.use({ viewport });
    for (const [shape, document] of Object.entries(DOCUMENTS)) {
      for (const seed of SEEDS) {
        // SLOW(>=2s): up to eleven events, each waiting for the reports and the box to settle.
        test(`placements equal a full read after each seeded step, ${shape} at ${label} (seed ${seed})`, async ({
          page,
        }) => {
          test.setTimeout(240_000);
          await page.addInitScript(checkReports);
          // The editor's handle, for the caret steps' report of a click that entered no decision.
          await page.addInitScript(() => {
            window.__dispatchEditorHandles = new WeakMap();
          });
          await createProject({ key: "CORE", name: "CORE" });
          const has = (text: string) => (document.blocks as readonly string[]).includes(text);
          const issue = await createIssue({
            project: "CORE",
            spec: document.blocks.join("\n\n"),
            title: "Placements",
          });
          const loads = await heldPicture(page, issue.key, "p1-png");
          const inserted = await heldPicture(page, issue.key, "p2-png");
          const decides = has("Between the decisions");
          const asks = decides ? await heldAsks(page, issue.key) : undefined;
          const font = Promise.withResolvers<void>();
          const fontRequested = Promise.withResolvers<void>();
          if (shape === "font") {
            await page.route(`**/${ROW_FACE_FILE}`, async (route) => {
              fontRequested.resolve();
              await font.promise;
              await route.fulfill({ body: await readFile(INTER), contentType: "font/woff2" });
            });
          }
          const pictured = shape === "picture" || shape === "long";
          if (pictured) {
            await editArtifact(
              issue.primary_artifact_id,
              {
                ops: [
                  {
                    after: "Target words",
                    markdown: `![p1](dispatch://${issue.key}/artifact/p1-png@v1)`,
                    op: "insert",
                  },
                ],
              },
              AGENT
            );
          }
          const marks: { id: string; quote: string }[] = [];
          for (const quote of document.quotes) {
            const comment = await createComment(issue.key, {
              anchor: { artifact: "spec", quote },
              body: "Does it follow its words?",
            });
            const id = comment.anchor?.mark_id;
            if (id === undefined) throw new Error(`the comment on "${quote}" holds no mark`);
            marks.push({ id, quote });
          }
          const editor = documentEditor(page);
          await openSpec(page, issue.key, document.last);
          for (const { id, quote } of marks) await expectMark(page, id, quote);
          if (pictured) await expect(editor.getByRole("img", { name: "p1" })).toHaveCount(1);
          await reportsSettled(page);
          if (shape === "font") {
            await addRowFace(page);
            await fontRequested.promise;
            await reportsSettled(page);
          }
          const minimum = await page.evaluate(
            () => 24 * Number.parseFloat(getComputedStyle(window.document.documentElement).fontSize)
          );
          const height = async () =>
            (await settledValue("editor box", () => editor.boundingBox()))?.height ?? Number.NaN;
          // One task reads the last report, a full read and the editor's height, so no change can
          // land between them. Retrying after the explicit settle could hide a missing publication.
          const readNow = async () => {
            const now = await editor.evaluate((element) => {
              const checks = (window as unknown as CheckWindow).placementChecks;
              return {
                fresh: checks.fresh(),
                places: checks.places(),
                root: element.getBoundingClientRect().height,
              };
            });
            const { fresh, places, root } = now;
            if (fresh === null || places === null) throw new Error("no report yet");
            return { fresh, places, root };
          };
          const loaded = (name: string) =>
            expect
              .poll(() =>
                editor
                  .getByRole("img", { name })
                  .evaluate((image: HTMLImageElement) => image.complete && image.naturalHeight)
              )
              .toBeGreaterThan(0);
          const folded = editor.locator("h2", { hasText: "Folded" });
          const hidden = editor.locator("p", { hasText: "Hidden one" });
          const decision = (id: string) => editor.locator(`[data-dispatch-ask-block="${id}"]`);
          const decisions = [decision("first"), decision("second")];
          // A click whose caret entered no decision fails with what the page and ProseMirror
          // hold, which tells a click ProseMirror never read from one it read and lost.
          const enterDecision = async (id: string, question: string) => {
            await decision(id).getByText(question).click();
            try {
              await expect(decision(id)).toHaveAttribute("data-dispatch-ask-editing", "true");
            } catch (error) {
              const held = await editor.evaluate((element) => {
                const describe = (node: Node | null | undefined) =>
                  node === null || node === undefined
                    ? null
                    : `${node.nodeName} ${node.textContent?.slice(0, 40) ?? ""}`;
                const selection = element.ownerDocument.getSelection();
                return {
                  active: describe(element.ownerDocument.activeElement),
                  page:
                    selection === null
                      ? null
                      : { node: describe(selection.focusNode), offset: selection.focusOffset },
                  proseMirror:
                    window.__dispatchEditorHandles?.get(element)?.view.state.selection.toJSON() ??
                    null,
                };
              });
              throw new Error(`the caret entered no ${id} decision: ${JSON.stringify(held)}`, {
                cause: error,
              });
            }
          };
          const every = {
            "an edit of its own joins two paragraphs": async () => {
              await placeCaret(page, "before", "Join me");
              await page.keyboard.press("Backspace");
              await expect(editor).toContainText("Local wordsJoin me");
            },
            "a fold closes": async () => {
              await (await blockControl(page, folded, "Fold block")).click();
              await expect(hidden).not.toBeVisible();
            },
            "the fold opens": async () => {
              await (await blockControl(page, folded, "Unfold block")).click();
              await expect(hidden).toBeVisible();
            },
            "a paragraph turns into a heading": async () => {
              // The paragraph's words begin with ##, and the space goes into the text that holds
              // them, so the input rule runs inside ProseMirror's read of that change. The caret
              // stays at the heading's start, on the page and in the editor.
              await placeCaret(page, "before", "Heading-to-be words");
              await page.keyboard.type(" ");
              await expect(editor.locator("h2", { hasText: "Heading-to-be words" })).toHaveCount(1);
              const caret = await editor.evaluate((element) => {
                const head =
                  window.__dispatchEditorHandles?.get(element)?.view.state.selection.$head;
                const page = element.ownerDocument.getSelection();
                const block = page?.focusNode?.parentElement?.closest("h2");
                const before = element.ownerDocument.createRange();
                if (page?.focusNode && block) {
                  before.setStart(block, 0);
                  before.setEnd(page.focusNode, page.focusOffset);
                }
                return {
                  editor: head && {
                    block: head.parent.textContent,
                    offset: head.parentOffset,
                    type: head.parent.type.name,
                  },
                  page: block ? { block: block.textContent, before: before.toString() } : null,
                };
              });
              expect(caret, "the caret is not at the heading's start").toEqual({
                editor: { block: "Heading-to-be words", offset: 0, type: "heading" },
                page: { block: "Heading-to-be words", before: "" },
              });
            },
            "a picture loads": async () => {
              loads.release();
              await loaded("p1");
            },
            "an agent's edit inserts a block with a picture": async () => {
              await editArtifact(
                issue.primary_artifact_id,
                {
                  ops: [
                    {
                      after: "Peer anchor words",
                      markdown: `![p2](dispatch://${issue.key}/artifact/p2-png@v1)`,
                      op: "insert",
                    },
                  ],
                },
                AGENT
              );
              await expect(editor.getByRole("img", { name: "p2" })).toHaveCount(1);
            },
            "the inserted block's picture loads": async () => {
              inserted.release();
              await loaded("p2");
            },
            "the caret moves into the first decision": async () => {
              if (asks === undefined) throw new Error("the document holds no decision");
              await asks.drawn(decisions);
              await reportsSettled(page);
              await enterDecision("first", "First question?");
            },
            "the caret moves into the second decision": async () => {
              await enterDecision("second", "Second question?");
              await expect(decision("first")).not.toHaveAttribute(
                "data-dispatch-ask-editing",
                "true"
              );
            },
            "each decision's ask arrives after the page's reports went quiet": async () => {
              if (asks === undefined) throw new Error("the document holds no decision");
              await expect
                .poll(asks.requested, { message: "the page asked for the issue's asks" })
                .toBeGreaterThan(0);
              asks.release();
              // The cards it lets in draw while the box settles, and the loop waits for them
              // before the last settle, so this step's checks judge the drawn cards.
              return () => asks.drawn(decisions);
            },
            "the worker redraws a diagram": async () => {
              const drawn = editor.getByRole("img", {
                exact: true,
                name: "Rendered Mermaid diagram",
              });
              const before = (await settledValue("diagram box", () => drawn.boundingBox()))?.height;
              await placeCaret(page, "after", "graph LR");
              await page.keyboard.press("Backspace");
              await page.keyboard.press("Backspace");
              await page.keyboard.type("TD");
              await expect
                .poll(
                  async () =>
                    Math.abs(
                      ((await settledValue("diagram box", () => drawn.boundingBox()))?.height ??
                        0) - (before ?? 0)
                    ),
                  { timeout: 15_000 }
                )
                .toBeGreaterThan(20);
            },
            "the page's font arrives": async () => {
              font.resolve();
              await page.waitForFunction(
                (family) =>
                  [...window.document.fonts].some(
                    (face) => face.family.includes(family) && face.status === "loaded"
                  ),
                ROW_FACE
              );
            },
          } satisfies Record<string, () => Promise<void | (() => Promise<void>)>>;
          type Step = keyof typeof every;
          // Each event runs where its document holds what it acts on.
          const holds: Record<Step, boolean> = {
            "an edit of its own joins two paragraphs": has("Join me"),
            "a fold closes": has("## Folded"),
            "the fold opens": has("## Folded"),
            "a paragraph turns into a heading": has("##Heading-to-be words"),
            "a picture loads": pictured,
            "an agent's edit inserts a block with a picture": has("Peer anchor words"),
            "the inserted block's picture loads": has("Peer anchor words"),
            "the caret moves into the first decision": decides,
            "the caret moves into the second decision": decides,
            "each decision's ask arrives after the page's reports went quiet": decides,
            "the worker redraws a diagram": shape === "long",
            "the page's font arrives": shape === "font",
          };
          const steps = Object.keys(every) as Step[];
          const order = seededOrder(
            steps.filter((name) => holds[name]),
            seed
          );
          // A step that needs another's result runs after it, wherever the seed put it.
          const needs: readonly (readonly [Step, Step])[] = [
            ["a fold closes", "the fold opens"],
            [
              "an agent's edit inserts a block with a picture",
              "the inserted block's picture loads",
            ],
            // The caret moves into decisions whose answer cards are drawn.
            [
              "each decision's ask arrives after the page's reports went quiet",
              "the caret moves into the first decision",
            ],
          ];
          for (const [first, then] of needs) {
            const a = order.indexOf(first);
            const b = order.indexOf(then);
            if (a >= 0 && b < a) [order[a], order[b]] = [order[b], order[a]];
          }
          // The caret's second move hides the first decision's options as it shows the second's
          // only when no other step took the caret out of the first decision in between.
          const second = order.indexOf("the caret moves into the second decision");
          if (second >= 0) {
            const [moved] = order.splice(second, 1);
            order.splice(order.indexOf("the caret moves into the first decision") + 1, 0, moved);
          }
          console.log(`placements: ${shape} ${label} seed=${seed} order: ${order.join(" | ")}`);
          for (const [index, name] of order.entries()) {
            const before = (await readNow()).fresh;
            const rootBefore = await height();
            const drawn = await every[name]();
            await reportsSettled(page);
            await height();
            // A step whose result draws while the box settles hands back its wait for it.
            await drawn?.();
            await reportsSettled(page);
            const { fresh: after, places, root: rootAfter } = await readNow();
            const differ = differences(places, after);
            const moved = movedPlaces(before, after);
            console.log(
              `placements: ${shape} ${label} seed=${seed} step ${index + 1} ${name}: root ${rootBefore} -> ${rootAfter} (minimum ${minimum}), ${moved} places moved, ${differ.length} differ${differ.length > 0 ? `: ${differ.slice(0, 4).join("; ")}` : ""}`
            );
            if (document.short) {
              expect(rootBefore, `the short document's root before ${name}`).toBeCloseTo(
                minimum,
                0
              );
              expect(rootAfter, `the short document's root after ${name}`).toBeCloseTo(minimum, 0);
            }
            if (name === "the caret moves into the second decision") {
              expect(rootAfter, `the root's height across ${name}`).toBeCloseTo(rootBefore, 0);
            }
            expect.soft(moved, `${name} moved a place`).toBeGreaterThan(0);
            expect.soft(differ, `${name}: the last report against a full read`).toEqual([]);
          }
        });
      }
    }
  });
}
