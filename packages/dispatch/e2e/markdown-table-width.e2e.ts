/** Dispatch stores the tables and reads them back through the document room, past versions,
 * Inbox selection, and the server-rendered records behind each post surface. */
import { createComment, createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { type TablePlaceGroup, visitTablePlaces } from "./markdown-table-places";
import { isPhone } from "./reading-pane";
import { conversationTurn, expandedComment } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";

const DESKTOP = { height: 900, width: 1652 };
const PX_TOLERANCE = 2;
const CAP_EM = 24;
const SHORT_TOKEN = "read".repeat(10);
const LONG_TOKEN = "read".repeat(33);
const LONG_PROSE =
  "Check the cache before opening the gate for traffic. ".repeat(8).trim() +
  " Then read the logs now again today slowly.";
const HEADERS = [
  "Recommendation",
  "Tag",
  "Plan",
  "Sample",
  "Token",
  "Stage",
  "Owner",
  "Result",
  "Note",
  "Next step",
  "Center",
  "Sum",
];

/** GFM's existing table shape, with text chosen to exercise column geometry rather than parsing. */
function markdownTable(
  headings: readonly string[],
  rows: readonly (readonly string[])[],
  aligns: Readonly<Record<number, string>> = {}
): string {
  return [headings, headings.map((_, column) => aligns[column] ?? "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

const wideTable = markdownTable(
  HEADERS,
  Array.from({ length: 19 }, (_, row) => [
    "Ready",
    "yes",
    LONG_PROSE,
    row === 0 ? SHORT_TOKEN : "seen",
    row === 0 ? LONG_TOKEN : "none",
    "Preflight checks",
    "Release team",
    "Under review",
    "No change today",
    "Wait for approval",
    row === 0 ? "mid" : "Middle of row",
    row === 0 ? "edge" : "Right aligned total",
  ]),
  { 10: ":---:", 11: "---:" }
);
const shortTable = markdownTable(["One", "Two", "Three"], [["a", "b", "c"]]);
// Keep the whole six-row table small enough for the server's 240-character backlink excerpt.
function placeTable(lastCell = "d"): string {
  return markdownTable(
    ["A", "Words", "C", "D"],
    Array.from({ length: 5 }, (_, row) => [
      "a",
      row === 0 ? `${"m ".repeat(59)}m` : "b",
      "c",
      row === 4 ? lastCell : "d",
    ])
  );
}

async function seedSpecAndComment() {
  await createProject({ key: "CORE", name: "Core" });
  const spec = `${wideTable}\n\n${shortTable}\n`;
  const issue = await createIssue({ project: "CORE", spec, title: "Markdown table columns" });
  const comment = await createComment(issue.key, { body: wideTable }, { login: "bob" });
  return { comment, issue };
}

async function openSpecTables(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/spec`);
  const tables = documentEditor(page).locator("table");
  await expect(tables).toHaveCount(2);
  return tables;
}

async function openCommentTable(page: Page, key: string, id: string): Promise<Locator> {
  await page.goto(`/issues/${key}/conversation`);
  if (isPhone(page)) {
    const comment = conversationTurn(page, "comment", id);
    await comment.getByRole("button", { name: "Expand thread" }).click();
    return page.getByRole("dialog", { name: "Thread" }).locator("div.dispatch-markdown table");
  }
  const turn = await expandedComment(page, id);
  return turn.locator("div.dispatch-markdown table");
}

async function expectPageFits(page: Page, place: string): Promise<void> {
  const width = await page.evaluate(() => ({
    page: document.documentElement.scrollWidth,
    viewport: window.innerWidth,
  }));
  expect(width.page, `${place}: page scrolls sideways`).toBeLessThanOrEqual(width.viewport);
}

function expectPixels(actual: number, expected: number, message: string): void {
  expect(
    Math.abs(actual - expected),
    `${message}: ${actual}px, expected ${expected}px`
  ).toBeLessThanOrEqual(PX_TOLERANCE);
}

async function expectWideColumns(table: Locator, place: string): Promise<void> {
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(20);
  await expect(table.locator("th"), `${place}: header cells`).toHaveText(HEADERS);
  const measured = await table.evaluate(async (element, capEm) => {
    if (!(element instanceof HTMLTableElement)) throw new Error("expected a table");
    await document.fonts.ready;
    // Measure each cell's text with its own font (including the header's weight) without
    // altering its actual paragraph or the table's layout.
    const probes = document.createElement("div");
    probes.style.cssText =
      "position:fixed;top:0;left:0;width:0;height:0;overflow:hidden;visibility:hidden";
    const rows = [...element.rows].map((row) =>
      [...row.cells].map((cell) => {
        const paragraph = cell.firstElementChild;
        if (!(paragraph instanceof HTMLParagraphElement)) throw new Error("cell has no paragraph");
        const style = getComputedStyle(paragraph);
        const box = getComputedStyle(cell);
        const text = paragraph.textContent ?? "";
        const probe = document.createElement("span");
        probe.style.cssText = "display:block;width:max-content;white-space:nowrap";
        for (const property of [
          "font-family",
          "font-size",
          "font-style",
          "font-weight",
          "font-stretch",
          "font-variant",
          "font-kerning",
          "font-feature-settings",
          "font-variation-settings",
          "letter-spacing",
          "word-spacing",
          "text-transform",
        ]) {
          probe.style.setProperty(property, style.getPropertyValue(property));
        }
        probe.textContent = text;
        probes.append(probe);
        const cap = capEm * Number.parseFloat(style.fontSize);
        const edges = [box.paddingLeft, box.paddingRight, box.borderLeftWidth, box.borderRightWidth]
          .map((width) => Number.parseFloat(width))
          .reduce((sum, width) => sum + width, 0);
        return { cap, cell, edges, paragraph, probe, text };
      })
    );
    const expected: number[] = [];
    const broken: { column: number; lines: number; row: number; word: string }[] = [];
    const range = document.createRange();
    let proseLines = 0;
    document.body.append(probes);
    try {
      for (const [row, cells] of rows.entries()) {
        for (const [column, { cap, edges, paragraph, probe, text }] of cells.entries()) {
          const oneLine = probe.getBoundingClientRect().width;
          expected[column] = Math.max(expected[column] ?? 0, Math.min(cap, oneLine) + edges);
          // This fixture contains plain text only; each word's rectangles must lie on one line
          // unless the word itself is longer than the cap.
          const node = paragraph.firstChild;
          if (!(node instanceof Text) || node.data !== text) {
            throw new Error("expected plain cell text");
          }
          for (const word of text.matchAll(/\S+/gu)) {
            range.setStart(node, word.index);
            range.setEnd(node, word.index + word[0].length);
            const lines = new Set([...range.getClientRects()].map((rect) => rect.top)).size;
            if (lines !== 1) broken.push({ column, lines, row, word: word[0] });
          }
          if (row === 1 && column === 2) {
            range.selectNodeContents(node);
            proseLines = new Set([...range.getClientRects()].map((rect) => rect.top)).size;
          }
        }
      }
    } finally {
      probes.remove();
    }
    const header = rows[0] ?? [];
    const lastCell = header.at(-1)?.cell;
    if (lastCell === undefined) throw new Error("table has no rightmost cell");
    const widths = header.map(({ cell }) => cell.getBoundingClientRect().width);
    const before = element.scrollLeft;
    const frameLeft = element.getBoundingClientRect().left + element.clientLeft;
    const frameRight = frameLeft + element.clientWidth;
    const lastRightBefore = lastCell.getBoundingClientRect().right;
    element.scrollLeft = element.scrollWidth;
    const last = lastCell.getBoundingClientRect();
    const scroll = {
      after: element.scrollLeft,
      before,
      client: element.clientWidth,
      frameLeft,
      frameRight,
      lastLeft: last.left,
      lastRight: last.right,
      lastRightBefore,
      overflow: getComputedStyle(element).overflowX,
      width: element.scrollWidth,
    };
    const token = rows[1]?.[4];
    if (token === undefined) throw new Error("table has no token cell");
    return {
      broken,
      columnsPerRow: rows.map((cells) => cells.length),
      expected,
      proseLines,
      scroll,
      tokenCap: token.cap,
      tokenWidth: token.paragraph.getBoundingClientRect().width,
      widths,
    };
  }, CAP_EM);

  expect(measured.columnsPerRow, `${place}: columns per row`).toEqual(Array(20).fill(12));
  for (const [column, width] of measured.widths.entries()) {
    expectPixels(width, measured.expected[column], `${place}: width of ${HEADERS[column]}`);
  }
  expect(measured.broken, `${place}: only the 132-character token can break`).toEqual([
    { column: 4, lines: expect.any(Number), row: 1, word: LONG_TOKEN },
  ]);
  expect(measured.broken[0].lines, `${place}: long token wraps`).toBeGreaterThan(1);
  expect(measured.proseLines, `${place}: long prose wraps`).toBeGreaterThan(1);
  expectPixels(measured.tokenWidth, measured.tokenCap, `${place}: token paragraph cap`);
  const scroll = measured.scroll;
  expect(scroll.overflow, `${place}: table can be scrolled by the reader`).toBe("auto");
  expect(scroll.width, `${place}: table content is wider than its frame`).toBeGreaterThan(
    scroll.client
  );
  expect(scroll.lastRightBefore, `${place}: last column starts beyond the frame`).toBeGreaterThan(
    scroll.frameRight
  );
  expect(scroll.after, `${place}: table actually scrolled`).toBeGreaterThan(scroll.before);
  expect(scroll.lastLeft, `${place}: last column starts inside the frame`).toBeGreaterThanOrEqual(
    scroll.frameLeft - PX_TOLERANCE
  );
  expect(scroll.lastRight, `${place}: last column ends inside the frame`).toBeLessThanOrEqual(
    scroll.frameRight + PX_TOLERANCE
  );
  await expectPageFits(table.page(), place);
}

// SLOW(>=2s): stores a document and comment, opens both, and measures their cells after layout.
// @webkit @firefox: each engine must use the capped paragraph's intrinsic width for auto table layout.
test("wide Markdown tables size every column before scrolling in their own frame @phone @webkit @firefox", async ({
  page,
}) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedSpecAndComment();
  const tables = await openSpecTables(page, issue.key);
  await expectWideColumns(tables.first(), "spec");
  const short = tables.last();
  await expect(short.locator("th")).toHaveText(["One", "Two", "Three"]);
  const small = await short.evaluate((element) => {
    const range = document.createRange();
    let columns = 0;
    let natural = 0;
    for (const heading of element.querySelectorAll("th")) {
      const words = heading.querySelector("p");
      if (words === null) throw new Error("the short table's header has no paragraph");
      range.selectNodeContents(words);
      const style = getComputedStyle(heading);
      columns += heading.getBoundingClientRect().width;
      natural +=
        range.getBoundingClientRect().width +
        Number.parseFloat(style.paddingLeft) +
        Number.parseFloat(style.paddingRight) +
        // Collapsed adjacent borders contribute one half on either side of each cell.
        (Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.borderRightWidth)) / 2;
    }
    return {
      client: element.clientWidth,
      columns,
      frame: element.getBoundingClientRect().width,
      natural,
      scroll: element.scrollWidth,
    };
  });
  expect(small.scroll - small.client, "short table fits without a scrollbar").toBeLessThanOrEqual(
    1
  );
  expectPixels(small.frame, small.columns, "short table fits its columns");
  expectPixels(small.frame, small.natural, "short table does not stretch its columns");
  await expectWideColumns(await openCommentTable(page, issue.key, comment.id), "comment");
});

async function tableLook(table: Locator) {
  await expect(table).toBeVisible();
  await expect(table.locator("th")).toHaveCount(12);
  return table.evaluate((element) => {
    const cell = (selector: string) => {
      const node = element.querySelector(selector);
      if (node === null) throw new Error(`table has no ${selector}`);
      return node;
    };
    const skin = (node: Element) => {
      const style = getComputedStyle(node);
      return {
        borderColors: [
          style.borderTopColor,
          style.borderRightColor,
          style.borderBottomColor,
          style.borderLeftColor,
        ],
        borderWidths: [
          style.borderTopWidth,
          style.borderRightWidth,
          style.borderBottomWidth,
          style.borderLeftWidth,
        ],
        padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft],
      };
    };
    const alignment = (node: Element) => {
      const paragraph = node.querySelector(":scope > p");
      if (paragraph === null) throw new Error("cell has no paragraph");
      const range = document.createRange();
      range.selectNodeContents(paragraph);
      const text = range.getBoundingClientRect();
      const bounds = node.getBoundingClientRect();
      const style = getComputedStyle(node);
      const leftGap = text.left - bounds.left - Number.parseFloat(style.paddingLeft);
      const rightGap = bounds.right - text.right - Number.parseFloat(style.paddingRight);
      return { align: style.textAlign, leftGap, rightGap };
    };
    const header = cell("th");
    const style = getComputedStyle(header);
    return {
      body: skin(cell("td")),
      center: alignment(cell("td:nth-child(11)")),
      header: skin(header),
      right: alignment(cell("td:nth-child(12)")),
      shade: style.backgroundColor,
      weight: Number.parseFloat(style.fontWeight),
    };
  });
}

// SLOW(>=2s): loads a spec and a comment and measures both in light and dark.
// @webkit @firefox: collapsed borders and auto margins in table cells must match in each engine.
test("a Markdown table in a comment looks like the table in a document @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedSpecAndComment();
  const looks = async (table: Locator) => {
    await page.emulateMedia({ colorScheme: "light" });
    const light = await tableLook(table);
    await page.emulateMedia({ colorScheme: "dark" });
    return { dark: await tableLook(table), light };
  };
  const spec = await looks((await openSpecTables(page, issue.key)).first());
  const post = await looks(await openCommentTable(page, issue.key, comment.id));
  for (const theme of ["light", "dark"] as const) {
    const { center, right, ...skin } = spec[theme];
    expect(post[theme], `${theme}: comment matches the document`).toMatchObject({
      ...skin,
      center: { align: center.align },
      right: { align: right.align },
    });
    expect(skin.weight, `${theme}: header weight`).toBeGreaterThanOrEqual(600);
    for (const [place, look] of [
      ["spec", spec[theme]],
      ["comment", post[theme]],
    ] as const) {
      expect(look.right.align, `${theme} ${place}: right-aligned column`).toBe("right");
      expect(
        look.right.leftGap,
        `${theme} ${place}: right-aligned text has room to move`
      ).toBeGreaterThan(10);
      expectPixels(look.right.rightGap, 0, `${theme} ${place}: short text hugs the right edge`);
      expect(look.center.align, `${theme} ${place}: center-aligned column`).toBe("center");
      expect(
        look.center.leftGap,
        `${theme} ${place}: centered text has room to move`
      ).toBeGreaterThan(10);
      expectPixels(
        look.center.leftGap,
        look.center.rightGap,
        `${theme} ${place}: short text is centered`
      );
    }
  }
  expect(post.dark.shade, "dark mode changes the header shade").not.toBe(post.light.shade);
  expect(post.dark.header.borderColors, "dark mode changes the border color").not.toEqual(
    post.light.header.borderColors
  );
});

async function expectPlaceTable(place: string, table: Locator): Promise<void> {
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(6);
  await expect(table.locator("th"), `${place}: column headers`).toHaveText([
    "A",
    "Words",
    "C",
    "D",
  ]);
  const width = await table
    .locator("th")
    .nth(1)
    .evaluate(async (header, capEm) => {
      await document.fonts.ready;
      const long = header.closest("table")?.querySelector("td:nth-child(2) > p");
      if (long === null || long === undefined) {
        throw new Error("table has no long cell's paragraph");
      }
      const style = getComputedStyle(header);
      const cap = capEm * Number.parseFloat(getComputedStyle(long).fontSize);
      return {
        actual: header.getBoundingClientRect().width,
        expected:
          cap +
          Number.parseFloat(style.paddingLeft) +
          Number.parseFloat(style.paddingRight) +
          Number.parseFloat(style.borderLeftWidth) +
          Number.parseFloat(style.borderRightWidth),
        words: long.textContent?.trim().split(/\s+/u).length,
      };
    }, CAP_EM);
  expect(width.words, `${place}: a 60-word cell`).toBe(60);
  expectPixels(width.actual, width.expected, `${place}: capped column`);
  await expectPageFits(table.page(), place);
}

const placeGroups: Record<TablePlaceGroup, string> = {
  agents: "Agents rows and broadcast replies",
  conversation: "Activity, Conversation, and the new issue page's rendered turns",
  documents: "decision, review, margin, and backlink posts",
  editors: "the five editor mounts",
  inbox: "Inbox and Answers posts",
};

test.describe("the capped Markdown table fits the page in each place that draws it", () => {
  for (const [group, title] of Object.entries(placeGroups)) {
    // SLOW(>=2s): seeds real records and visits the browser routes in one group.
    // @webkit @firefox: each engine must keep the capped column inside each host's page.
    test(`${title} @webkit @firefox`, async ({ browser, page }, testInfo) => {
      await page.setViewportSize(DESKTOP);
      await visitTablePlaces(
        browser,
        page,
        testInfo.project.name,
        group as TablePlaceGroup,
        placeTable,
        expectPlaceTable
      );
    });
  }
});
