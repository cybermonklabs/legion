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
import {
  CAP_EM,
  DESKTOP,
  expectPixels,
  LONG_TOKEN,
  markdownTable,
  openCommentTable,
  openSpecTables,
  PLACE_HEADERS,
  PX_TOLERANCE,
  placeTable,
  SEEDED_HEADERS,
  SEEDED_ROW_COUNT,
  seedTableSpecAndComment,
  shortTable,
} from "./markdown-table-seed";
import { expectNoneOf } from "./none-of";
import { engineTables } from "./read-back";
import { isPhone, READING_PANE_WIDTH } from "./reading-pane";
import { expect, type Locator, test } from "./test";
import { assertPageFits } from "./unclipped";

async function expectWideColumns(table: Locator, place: string): Promise<void> {
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(SEEDED_ROW_COUNT + 1);
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${place}: header cells`
  ).toHaveText([...SEEDED_HEADERS]);
  // Wait for Dispatch references in the Reference column to settle their drawn status glyphs before
  // measuring the table's laid-out column widths.
  await expect(
    table.locator("a svg[data-status-glyph]").first(),
    `${place}: references have drawn their status glyphs`
  ).toBeVisible();
  // The full seeded rows and headers are drawn, and this read awaits the fonts before measuring.
  const measured = await table.evaluate(async (element, capEm) => {
    if (!(element instanceof HTMLTableElement)) throw new Error("expected a table");
    const scrollBox = element.closest("[data-markdown-table-scroll]");
    if (!(scrollBox instanceof HTMLElement)) {
      throw new Error("expected table inside [data-markdown-table-scroll]");
    }
    await document.fonts.ready;
    // Measure each cell's content on one line in its own font (including the header's weight,
    // controls, and their gap) without altering its actual paragraph or the table's layout.
    const probes = document.createElement("div");
    probes.style.cssText =
      "position:fixed;top:0;left:0;width:0;height:0;overflow:hidden;visibility:hidden";
    const rows = [...element.rows].map((row) =>
      [...row.cells].map((cell) => {
        const isHeader = cell.tagName === "TH";
        const paragraph = isHeader
          ? cell.querySelector("[data-markdown-table-header-text] > p")
          : cell.querySelector(":scope > p");
        if (!(paragraph instanceof HTMLParagraphElement)) {
          throw new Error(
            isHeader
              ? "header cell has no [data-markdown-table-header-text] > p"
              : "body cell has no paragraph"
          );
        }
        const style = getComputedStyle(paragraph);
        const box = getComputedStyle(cell);
        const probe = document.createElement("span");
        probe.style.cssText = "display:inline-block;width:max-content;white-space:nowrap";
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
        for (const child of paragraph.childNodes) {
          const clone = child.cloneNode(true);
          if (clone instanceof HTMLElement) {
            if (clone.classList.contains("dispatch-reference-text")) continue;
            for (const hidden of clone.querySelectorAll(".dispatch-reference-text")) {
              hidden.remove();
            }
          }
          probe.append(clone);
        }
        probes.append(probe);
        let extra = 0;
        if (isHeader) {
          const controls = cell.querySelector("[data-markdown-table-header-controls]");
          const inner = cell.querySelector(".dispatch-table-header-inner");
          if (!(controls instanceof HTMLElement) || !(inner instanceof HTMLElement)) {
            throw new Error("header cell has no controls slot");
          }
          const innerStyle = getComputedStyle(inner);
          const gap =
            Number.parseFloat(innerStyle.columnGap) || Number.parseFloat(innerStyle.gap) || 0;
          extra = controls.getBoundingClientRect().width + gap;
        }
        const cap = capEm * Number.parseFloat(style.fontSize);
        const edges = [box.paddingLeft, box.paddingRight, box.borderLeftWidth, box.borderRightWidth]
          .map((width) => Number.parseFloat(width))
          .reduce((sum, width) => sum + width, 0);
        return { cap, cell, edges, extra, paragraph, probe };
      })
    );
    const expected: number[] = [];
    const broken: { column: number; lines: number; row: number; word: string }[] = [];
    const range = document.createRange();
    let proseLines = 0;
    document.body.append(probes);
    try {
      for (const [row, cells] of rows.entries()) {
        for (const [column, { cap, edges, extra, paragraph, probe }] of cells.entries()) {
          const oneLine = probe.getBoundingClientRect().width;
          expected[column] = Math.max(
            expected[column] ?? 0,
            Math.min(cap, oneLine) + extra + edges
          );
          const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (!(node instanceof Text)) continue;
            const parent = node.parentElement;
            if (
              parent !== null &&
              (parent.closest(".dispatch-reference-text") !== null ||
                getComputedStyle(parent).display === "none")
            ) {
              continue;
            }
            for (const word of node.data.matchAll(/\S+/gu)) {
              range.setStart(node, word.index);
              range.setEnd(node, word.index + word[0].length);
              const lines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)))
                .size;
              if (lines !== 1) broken.push({ column, lines, row, word: word[0] });
            }
          }
          if (row === 1 && column === 3) {
            range.selectNodeContents(paragraph);
            proseLines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)))
              .size;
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
    const before = scrollBox.scrollLeft;
    const frameLeft = scrollBox.getBoundingClientRect().left + scrollBox.clientLeft;
    const frameRight = frameLeft + scrollBox.clientWidth;
    const lastRightBefore = lastCell.getBoundingClientRect().right;
    scrollBox.scrollLeft = scrollBox.scrollWidth;
    const last = lastCell.getBoundingClientRect();
    const scroll = {
      after: scrollBox.scrollLeft,
      before,
      client: scrollBox.clientWidth,
      frameLeft,
      frameRight,
      lastLeft: last.left,
      lastRight: last.right,
      lastRightBefore,
      overflow: getComputedStyle(scrollBox).overflowX,
      width: scrollBox.scrollWidth,
    };
    const token = rows[1]?.[5];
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

  expect(measured.columnsPerRow, `${place}: columns per row`).toEqual(
    Array(SEEDED_ROW_COUNT + 1).fill(SEEDED_HEADERS.length)
  );
  for (const [column, width] of measured.widths.entries()) {
    expectPixels(width, measured.expected[column], `${place}: width of ${SEEDED_HEADERS[column]}`);
  }
  expect(measured.broken, `${place}: only the 132-character token can break`).toEqual([
    { column: 5, lines: expect.any(Number), row: 1, word: LONG_TOKEN },
  ]);
  expect(measured.broken[0].lines, `${place}: long token wraps`).toBeGreaterThan(1);
  expect(measured.proseLines, `${place}: long prose wraps`).toBeGreaterThan(1);
  expectPixels(measured.tokenWidth, measured.tokenCap, `${place}: token paragraph cap`);
  const scroll = measured.scroll;
  expect(scroll.overflow, `${place}: table scroll box allows sideways scrolling`).toBe("auto");
  expect(scroll.width, `${place}: table content is wider than its frame`).toBeGreaterThan(
    scroll.client
  );
  expect(scroll.lastRightBefore, `${place}: last column ends beyond the frame`).toBeGreaterThan(
    scroll.frameRight
  );
  expect(scroll.after, `${place}: table scroll box actually scrolled`).toBeGreaterThan(
    scroll.before
  );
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
  const { comment, issue } = await seedTableSpecAndComment();
  const tables = await openSpecTables(page, issue.key);
  await expectWideColumns(tables.first(), "spec");
  const short = tables.last();
  await expect(short.locator("[data-markdown-table-header-text] > p")).toHaveText([
    "One",
    "Two",
    "Three",
  ]);
  const small = await short.evaluate((element) => {
    const scrollBox = element.closest("[data-markdown-table-scroll]");
    if (!(scrollBox instanceof HTMLElement)) {
      throw new Error("short table has no [data-markdown-table-scroll]");
    }
    const range = document.createRange();
    let columns = 0;
    let natural = 0;
    for (const heading of element.querySelectorAll("th")) {
      const words = heading.querySelector("[data-markdown-table-header-text] > p");
      const controls = heading.querySelector("[data-markdown-table-header-controls]");
      const inner = heading.querySelector(".dispatch-table-header-inner");
      if (words === null || controls === null || inner === null) {
        throw new Error("the short table's header lacks its text or controls slot");
      }
      range.selectNodeContents(words);
      const style = getComputedStyle(heading);
      const innerStyle = getComputedStyle(inner);
      const gap = Number.parseFloat(innerStyle.columnGap) || Number.parseFloat(innerStyle.gap) || 0;
      columns += heading.getBoundingClientRect().width;
      natural +=
        range.getBoundingClientRect().width +
        controls.getBoundingClientRect().width +
        gap +
        Number.parseFloat(style.paddingLeft) +
        Number.parseFloat(style.paddingRight) +
        // Collapsed adjacent borders contribute one half on either side of each cell.
        (Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.borderRightWidth)) / 2;
    }
    return {
      client: scrollBox.clientWidth,
      columns,
      frame: element.getBoundingClientRect().width,
      natural,
      scroll: scrollBox.scrollWidth,
    };
  });
  expect(small.scroll - small.client, "short table fits without a scrollbar").toBeLessThanOrEqual(
    1
  );
  expectPixels(small.frame, small.columns, "short table fits its columns");
  expectPixels(small.frame, small.natural, "short table does not stretch its columns");
  await expectWideColumns(await openCommentTable(page, issue.key, comment.id), "comment");
});

declare global {
  interface Window {
    /** Runs the idle callbacks the row below held (`a header is as wide and as tall ...`). */
    runHeldIdle?: () => void;
  }
}

/** Each header's width and height, rounded to a hundredth of a pixel. */
function headerBoxes(table: Locator): Promise<{ height: number; width: number }[]> {
  return table.evaluate((element) =>
    [...element.querySelectorAll("th")].map((cell) => {
      const box = cell.getBoundingClientRect();
      return {
        height: Math.round(box.height * 100) / 100,
        width: Math.round(box.width * 100) / 100,
      };
    })
  );
}

/** `table`'s headers, read with no sort control drawn, then once the held idle callbacks ran and
 *  every header holds its sort control: none of them is wider, narrower, taller or shorter. */
async function expectHeadersKeepTheirBoxes(table: Locator, place: string): Promise<void> {
  const sortControls = table.getByRole("button", { name: /^Sort by / });
  expect(await sortControls.count(), `${place}: a sort control before the idle callbacks ran`).toBe(
    0
  );
  const before = await headerBoxes(table);
  await table.page().evaluate(() => window.runHeldIdle?.());
  await expect(sortControls).toHaveCount(SEEDED_HEADERS.length);
  const after = await headerBoxes(table);
  expectNoneOf(
    after.map((box, index) => ({
      header: SEEDED_HEADERS[index],
      height: box.height - (before[index]?.height ?? 0),
      width: box.width - (before[index]?.width ?? 0),
    })),
    {
      amongAtLeast: SEEDED_HEADERS.length,
      are: (moved) => Math.abs(moved.width) > 0.5 || Math.abs(moved.height) > 0.5,
      matched: `${place}: headers whose box moved when their controls came`,
      measured: `${place}: headers read before and after their controls came`,
    }
  );
}

// SLOW(>=2s): stores a document and a comment, opens each with the page's idle callbacks held,
// and measures every header before and after its controls come.
test("a header is as wide and as tall before its controls come as after @phone", async ({
  page,
}) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  // A frame draws its header controls at an idle callback (`MarkdownTableFrame.tsx`,
  // `useFirstUse`): the page holds every one until the row runs them, so each header is read
  // first as a person sees it before the controls come.
  await page.addInitScript(() => {
    const held: (() => void)[] = [];
    window.requestIdleCallback = (callback) => {
      held.push(() => callback({ didTimeout: true, timeRemaining: () => 0 }));
      return held.length;
    };
    window.cancelIdleCallback = () => undefined;
    window.runHeldIdle = () => {
      for (const run of held.splice(0)) run();
    };
  });
  const { comment, issue } = await seedTableSpecAndComment();
  await expectHeadersKeepTheirBoxes((await openSpecTables(page, issue.key)).first(), "spec");
  await expectHeadersKeepTheirBoxes(await openCommentTable(page, issue.key, comment.id), "comment");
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
  const { comment, issue } = await seedTableSpecAndComment();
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
  // A framed header holds its words in its text slot; a body cell holds them itself.
  const headerWords = "[data-markdown-table-header-text] > p";
  await expect(replyTable.locator(headerWords)).toHaveText(["One", "Two", "Three"]);
  const specTable = editor.locator("table").first();
  await expect(specTable.locator(headerWords)).toHaveText(["One", "Two", "Three"]);
  for (const [place, table] of [
    ["spec", specTable],
    ["decision reply", replyTable],
  ] as const) {
    for (const [cell, words] of [
      ["th", headerWords],
      ["td", "td > p"],
    ] as const) {
      const paragraph = table.locator(words).first();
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
  const cells = table.locator("[data-markdown-table-header-text] > p, td");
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
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${place}: column headers`
  ).toHaveText([...PLACE_HEADERS]);
  const probe = { capEm: CAP_EM, place };
  const measured = await table.evaluate(async (element, { capEm, place }) => {
    await document.fonts.ready;
    const scrollBox = element.closest("[data-markdown-table-scroll]");
    if (!(scrollBox instanceof HTMLElement)) {
      throw new Error(`${place}: table has no [data-markdown-table-scroll]`);
    }
    // A framed header holds its words in its text slot; a body cell holds them itself.
    const cells = [
      ["header cell", "th:first-child", "[data-markdown-table-header-text] > p"],
      ["body cell", "td:nth-child(2)", ":scope > p"],
      ["right-aligned cell", "td:nth-child(3)", ":scope > p"],
    ] as const;
    const look: Record<string, string> = {};
    for (const [label, selector, words] of cells) {
      const cell = element.querySelector(selector);
      const paragraph = cell?.querySelector(words);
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
        client: scrollBox.clientWidth,
        expected:
          cap +
          Number.parseFloat(style.paddingLeft) +
          Number.parseFloat(style.paddingRight) +
          Number.parseFloat(style.borderLeftWidth) +
          Number.parseFloat(style.borderRightWidth),
        overflow: getComputedStyle(scrollBox).overflowX,
        scroll: scrollBox.scrollWidth,
        words: long.textContent?.trim().split(/\s+/u).length,
      },
    };
  }, probe);
  const { alignment, columns, look, width } = measured;
  expect(columns, `${place}: four columns in every row`).toEqual([4, 4, 4, 4, 4, 4]);
  expect(width.words, `${place}: a 60-word cell`).toBe(60);
  expectPixels(width.actual, width.expected, `${place}: capped column`);
  expect(width.overflow, `${place}: the scroll box allows sideways scrolling`).toBe("auto");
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

const placeGroups: Record<Exclude<TablePlaceGroup, "control-posts">, string> = {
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
          const look = await readPlaceTable(place, table);
          if (place === SPEC_TABLE_PLACE) {
            specLook = look;
            return;
          }
          if (specLook === undefined) throw new Error(`${place}: spec table was not read first`);
          for (const [property, value] of Object.entries(specLook)) {
            expect(look[property], `${place}: ${property}`).toBe(value);
          }
        }
      );
    });
  }
});
