/** @stack real
 * Dispatch stores the tables and reads them back through the document room, past versions,
 * Inbox selection, and the server-rendered records behind each post surface. */
import { createComment, createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { documentEditor, indexedBlockAsk } from "./editor";
import {
  POST_TABLE,
  SPEC_TABLE_PLACE,
  type TablePlaceGroup,
  visitTablePlaces,
} from "./markdown-table-places";
import { engineTables } from "./read-back";
import { isPhone, READING_PANE_WIDTH } from "./reading-pane";
import { conversationTurn, expandedComment } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";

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
const PLACE_HEADERS = ["A", "Words", "C", "D"];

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
// Three broad-glyph cells drive overflow alongside the 60-word cell. For a backlink,
// 12 glyphs apiece leave room for the citation within the server's 240-character excerpt.
function placeTable(citation?: string): string {
  const wideCell = "W".repeat(citation === undefined ? 32 : 12);
  return markdownTable(
    PLACE_HEADERS,
    [
      [wideCell, `${"m ".repeat(59)}m`, wideCell, wideCell],
      ["a", "b", "c", "d"],
      ["a", "b", "c", "d"],
      ["a", "b", "c", "d"],
      ["a", "b", "c", citation ?? "d"],
    ],
    { 2: "---:" }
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
    return page.getByRole("dialog", { name: "Thread" }).locator(POST_TABLE);
  }
  const turn = await expandedComment(page, id);
  return turn.locator(POST_TABLE);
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
  // The full seeded rows and headers are drawn, and this read awaits the fonts before measuring.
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
  expect(scroll.lastRightBefore, `${place}: last column ends beyond the frame`).toBeGreaterThan(
    scroll.frameRight
  );
  expect(scroll.after, `${place}: table actually scrolled`).toBeGreaterThan(scroll.before);
  expect(scroll.lastLeft, `${place}: last column starts inside the frame`).toBeGreaterThanOrEqual(
    scroll.frameLeft - PX_TOLERANCE
  );
  expect(scroll.lastRight, `${place}: last column ends inside the frame`).toBeLessThanOrEqual(
    scroll.frameRight + PX_TOLERANCE
  );
  await assertPageFits(table.page());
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

// SLOW(>=2s): stores a spec with a decision block and a reply, then opens the live document.
// A reply in a decision block's footer is drawn by MarkdownBody inside the footer's not-prose
// slot, where the footer's own paragraph spacing must not reach the paragraph in a table cell.
test("a table in a reply under a document's decision block keeps the document's cell spacing", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${shortTable}\n`,
    title: "A table in a decision reply",
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#naming urgency="low" multiple="false" state="open"}\nShould the CLI be called `legion` or `lg`?\n\n- legion\n- lg\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  const ask = await indexedBlockAsk(issue.key, "naming");
  await createComment(issue.key, { ask_id: ask.id, body: shortTable }, { as: "agent" });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  const block = editor.locator('[data-dispatch-ask-block="naming"]');
  const replyTable = block.getByTestId(`thread-${ask.id}`).locator(POST_TABLE);
  await expect(replyTable.locator("th")).toHaveText(["One", "Two", "Three"]);
  const specTable = editor.locator("table").first();
  await expect(specTable.locator("th")).toHaveText(["One", "Two", "Three"]);
  for (const [place, table] of [
    ["spec", specTable],
    ["decision reply", replyTable],
  ] as const) {
    for (const cell of ["th", "td"]) {
      const paragraph = table.locator(`${cell} > p`).first();
      await expect(paragraph, `${place}: ${cell} paragraph top margin`).toHaveCSS(
        "margin-top",
        "0px"
      );
      await expect(paragraph, `${place}: ${cell} paragraph bottom margin`).toHaveCSS(
        "margin-bottom",
        "0px"
      );
    }
  }
});

// SLOW(>=2s): opens a live spec, edits it through the browser, and waits for the saved text.
// @webkit @firefox: each engine must place the caret in the right cell after a pointer click.
test("a document table edits the clicked cells and saves their words @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const headings = ["ReleasePrerequisites", "Plan", "Note"];
  const prose = "Check the cache before opening the gate for traffic today. ".repeat(6).trim();
  const firstRow = ["yes", prose, ""];
  const secondRow = ["no", "Ready", "Seen"];
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: markdownTable(headings, [firstRow, secondRow]),
    title: "Edit table cells",
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const table = editor.locator("table");
  const cells = table.locator("th, td");
  await expect(cells).toHaveText([...headings, ...firstRow, ...secondRow]);

  const longWord = "walkthrough";
  const edits = [
    { column: 0, point: "short", text: " checkpoint" },
    { column: 2, point: "empty", text: "approved" },
    { column: 1, point: "end", text: ` ${longWord}` },
  ] as const;
  const expected = [...firstRow];
  for (const { column, point, text } of edits) {
    await test.step(`edit the ${point} cell (column ${column + 1})`, async () => {
      const cell = table.locator("td").nth(column);
      await cell.scrollIntoViewIfNeeded();
      // The cell is visible after scrolling, and this snapshot waits for the fonts.
      const { x, y } = await cell.evaluate(async (element, where) => {
        await document.fonts.ready;
        const bounds = element.getBoundingClientRect();
        const paragraph = element.querySelector(":scope > p");
        if (paragraph === null) throw new Error("the cell has no paragraph");
        const words = paragraph.getBoundingClientRect();
        const y = words.top + words.height / 2;
        if (where === "empty") return { x: bounds.left + bounds.width / 2, y };
        if (where === "short") {
          const style = getComputedStyle(element);
          const x =
            bounds.right -
            Number.parseFloat(style.paddingRight) -
            Number.parseFloat(style.borderRightWidth) -
            2;
          if (x <= words.right) throw new Error("the short cell has no room past its paragraph");
          return { x, y };
        }
        const last = paragraph.lastChild;
        if (!(last instanceof Text) || last.length === 0) {
          throw new Error("the long cell ends without text");
        }
        const range = document.createRange();
        range.setStart(last, last.length - 1);
        range.setEnd(last, last.length);
        const glyph = range.getBoundingClientRect();
        return {
          x: glyph.right - Math.min(1, glyph.width / 4),
          y: glyph.top + glyph.height / 2,
        };
      }, point);
      await page.mouse.click(x, y);
      await page.keyboard.type(text);
      expected[column] = firstRow[column] + text;
      // Read every cell, so an edit in the wrong cell or a duplicate cannot pass.
      await expect(cells).toHaveText([...headings, ...expected, ...secondRow]);
    });
  }

  let stored = "";
  await expect
    .poll(async () => {
      stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
      return stored;
    })
    .toContain(longWord);
  expect(engineTables(stored)).toEqual([[headings, expected, secondRow]]);
});

async function readPlaceTable(place: string, table: Locator): Promise<Record<string, string>> {
  await expect(table, `${place}: one table`).toHaveCount(1);
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(6);
  await expect(table.locator("th"), `${place}: column headers`).toHaveText(PLACE_HEADERS);
  const probe = { capEm: CAP_EM, place };
  const measured = await table.evaluate(async (element, { capEm, place }) => {
    await document.fonts.ready;
    const cells = [
      ["header cell", "th:first-child"],
      ["body cell", "td:nth-child(2)"],
      ["right-aligned cell", "td:nth-child(3)"],
    ] as const;
    const look: Record<string, string> = {};
    for (const [label, selector] of cells) {
      const cell = element.querySelector(selector);
      const paragraph = cell?.querySelector(":scope > p");
      if (cell == null || paragraph == null) {
        throw new Error(`${place}: no paragraph in ${label} (${selector})`);
      }
      const style = getComputedStyle(cell);
      const paragraphStyle = getComputedStyle(paragraph);
      for (const side of ["top", "right", "bottom", "left"]) {
        look[`${label} border-${side}-width`] = style.getPropertyValue(`border-${side}-width`);
        look[`${label} border-${side}-color`] = style.getPropertyValue(`border-${side}-color`);
        look[`${label} padding-${side}`] = style.getPropertyValue(`padding-${side}`);
        const margin = `margin-${side}`;
        look[`${label} paragraph ${margin}`] = paragraphStyle.getPropertyValue(margin);
      }
      if (label === "header cell") {
        look[`${label} font-weight`] = style.fontWeight;
        look[`${label} background-color`] = style.backgroundColor;
      }
      if (label === "right-aligned cell") look[`${label} text-align`] = style.textAlign;
    }
    // Count only body rows: the editor puts the header in the same tbody.
    const shortCell = element.querySelectorAll("tr > td:nth-child(3)")[1];
    const short = shortCell?.querySelector(":scope > p");
    if (shortCell == null || short == null) {
      throw new Error(`${place}: no paragraph in the short right-aligned cell`);
    }
    const range = document.createRange();
    range.selectNodeContents(short);
    const text = range.getBoundingClientRect();
    const bounds = shortCell.getBoundingClientRect();
    const shortStyle = getComputedStyle(shortCell);
    const header = element.querySelector("th:nth-child(2)");
    const long = element.querySelector("td:nth-child(2) > p");
    if (header === null || long === null) throw new Error(`${place}: no long column`);
    const style = getComputedStyle(header);
    const cap = capEm * Number.parseFloat(getComputedStyle(long).fontSize);
    return {
      alignment: {
        leftGap: text.left - bounds.left - Number.parseFloat(shortStyle.paddingLeft),
        rightGap: bounds.right - text.right - Number.parseFloat(shortStyle.paddingRight),
      },
      columns: Array.from(element.querySelectorAll("tr"), (row) => row.children.length),
      look,
      width: {
        actual: header.getBoundingClientRect().width,
        client: element.clientWidth,
        expected:
          cap +
          Number.parseFloat(style.paddingLeft) +
          Number.parseFloat(style.paddingRight) +
          Number.parseFloat(style.borderLeftWidth) +
          Number.parseFloat(style.borderRightWidth),
        overflow: getComputedStyle(element).overflowX,
        scroll: element.scrollWidth,
        words: long.textContent?.trim().split(/\s+/u).length,
      },
    };
  }, probe);
  const { alignment, columns, look, width } = measured;
  expect(columns, `${place}: four columns in every row`).toEqual([4, 4, 4, 4, 4, 4]);
  expect(width.words, `${place}: a 60-word cell`).toBe(60);
  expectPixels(width.actual, width.expected, `${place}: capped column`);
  expect(width.overflow, `${place}: the table itself allows sideways scrolling`).toBe("auto");
  expect(
    width.scroll,
    `${place}: table content exceeds its ${width.client}px frame`
  ).toBeGreaterThan(width.client);
  await test.step(`${place}: page does not scroll sideways`, () => assertPageFits(table.page()));
  expect(look["right-aligned cell text-align"], `${place}: right-aligned cell text-align`).toBe(
    "right"
  );
  expectPixels(alignment.rightGap, 0, `${place}: short text hugs the right edge`);
  expect(alignment.leftGap, `${place}: right-aligned text has room to move`).toBeGreaterThan(10);
  return look;
}

const placeGroups: Record<TablePlaceGroup, string> = {
  agents: "Agents rows, live turns, and broadcasts",
  conversation: "Activity, Conversation, and the new issue page's turns and handoffs",
  documents: "decision, review, margin, backlink, and component prose",
  editors: "the five editor mounts",
  inbox: "Inbox and Answers posts",
};

test.describe("the capped Markdown table scrolls inside its frame in each place that draws it", () => {
  for (const [group, title] of Object.entries(placeGroups)) {
    // SLOW(>=2s): opens the spec, then writes fixtures and visits the group's browser routes.
    // @webkit @firefox: each engine must keep the capped column inside each host's page.
    test(`${title} @phone @webkit @firefox`, async ({ browser, page }, testInfo) => {
      // At this desktop width the Inbox draws its split pane and wider hosts still overflow.
      if (!isPhone(page)) await page.setViewportSize({ ...DESKTOP, width: READING_PANE_WIDTH });
      let specLook: Record<string, string> | undefined;
      await visitTablePlaces(
        browser,
        page,
        testInfo.project.name,
        group as TablePlaceGroup,
        placeTable,
        async (place, table) => {
          const isMarginDecisionPassage = place === "margin-decision-passage";
          if (isMarginDecisionPassage) {
            await expect(table, `${place}: table is drawn before scrolling`).toBeVisible();
          }
          // The visibility wait above found the margin table drawn. Capture that exact node now
          // to measure whether a later draw keeps it attached with its scroll offset; waiting to
          // reacquire a settled table would lose the node identity this check observes.
          const retainedTable = isMarginDecisionPassage ? await table.elementHandle() : null;
          try {
            let scrollLeft = 0;
            if (isMarginDecisionPassage) {
              if (retainedTable === null) {
                throw new Error(`${place}: the drawn table did not produce an element handle`);
              }
              scrollLeft = await retainedTable.evaluate(async (element) => {
                await document.fonts.ready;
                element.scrollLeft = Math.min(40, (element.scrollWidth - element.clientWidth) / 2);
                return element.scrollLeft;
              });
              expect(
                scrollLeft,
                `${place}: table starts with a positive scroll offset`
              ).toBeGreaterThan(PX_TOLERANCE);
            }
            const look = await readPlaceTable(place, table);
            if (retainedTable !== null) {
              const retained = await retainedTable.evaluate((element) => ({
                connected: element.isConnected,
                scrollLeft: element.scrollLeft,
              }));
              expect(retained.connected, `${place}: the original table remains attached`).toBe(
                true
              );
              expectPixels(
                retained.scrollLeft,
                scrollLeft,
                `${place}: the table retains its scroll offset`
              );
            }
            if (place === SPEC_TABLE_PLACE) {
              specLook = look;
              return;
            }
            if (specLook === undefined) throw new Error(`${place}: spec table was not read first`);
            for (const [property, value] of Object.entries(specLook)) {
              expect(look[property], `${place}: ${property}`).toBe(value);
            }
          } finally {
            await retainedTable?.dispose();
          }
        }
      );
    });
  }
});
