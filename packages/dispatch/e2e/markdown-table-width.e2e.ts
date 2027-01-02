/** @stack real Pointer edits in a document table save to the artifact, a table sent from a box is
 *  stored and drawn where it is read, and a stored wide table draws in each place that reads it. */
import {
  createComment,
  createIssue,
  createMessage,
  createProject,
  getArtifactText,
  listComments,
  seedAskWithQuestion,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { engineTables } from "./read-back";
import { conversationTurn, expandedComment } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { expectSent, load, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const DESKTOP = { height: 900, width: 1652 };

function markdownTable(headings: readonly string[], rows: readonly (readonly string[])[]): string {
  return [headings, headings.map(() => "---"), ...rows]
    .map((cells) => `|${cells.join("|")}|`)
    .join("\n");
}

// SLOW(>=2s): opens a live spec, edits it through the browser, and waits for the saved text.
// If this test fails because it is brittle, delete it.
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
      const { x, y } = await cell.evaluate(async (element, where) => {
        await document.fonts.ready;
        const bounds = element.getBoundingClientRect();
        const paragraph = element.querySelector(":scope > p");
        if (paragraph === null) throw new Error("the cell has no paragraph");
        const line = paragraph.getBoundingClientRect();
        const y = line.top + line.height / 2;
        if (where === "empty") return { x: bounds.left + bounds.width / 2, y };
        if (where === "short") {
          const style = getComputedStyle(element);
          const x =
            bounds.right -
            Number.parseFloat(style.paddingRight) -
            Number.parseFloat(style.borderRightWidth) -
            2;
          const words = document.createRange();
          words.selectNodeContents(paragraph);
          if (x <= words.getBoundingClientRect().right) {
            throw new Error("the short cell has no room past its words");
          }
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

const SMALL_TABLE = "| Alpha | Beta | Gamma |\n| --- | --- | --- |\n| one | two | three |";

for (const box of ["comment", "ask answer", "message"] as const) {
  // SLOW(>=2s): seeds the writing world, sends the table from the real box, and opens where it is read.
  test(`a three-column table sent from the ${box} draws as a table where it is read`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field, scope } = await openBox(page, world, box);
    if (box === "ask answer") {
      await scope.getByRole("radio", { exact: true, name: "Ship" }).check();
    }
    await load(field, SMALL_TABLE);
    await expectSent(page, world, box, field, SMALL_TABLE);
    let drawn = page.getByTestId("main-content");
    if (box === "ask answer") {
      await page.goto(`/issues/${world.host}/asks/${world.ask}`);
      drawn = drawn.getByTestId(`ask-${world.ask}`);
    } else if (box === "comment") {
      const comment = (await listComments(world.host)).find((each) => each.body === SMALL_TABLE);
      expect(comment, "the comment the box sent").toBeDefined();
      await page.goto(`/issues/${world.host}/conversation`);
      drawn = await expandedComment(page, comment?.id ?? "");
    }
    const table = drawn.locator("table").filter({ hasText: "Gamma" }).first();
    await expect(table).toBeVisible();
    await expect(table.locator("th")).toHaveText(["Alpha", "Beta", "Gamma"]);
    await expect(table.locator("td")).toHaveText(["one", "two", "three"]);
  });
}

const WIDE_HEADINGS = Array.from({ length: 12 }, (_, index) => `Heading${index + 1}`);
const LONG_CELL = "a long cell that holds many words so that it would wrap or crush its column";
const WIDE_TABLE = [
  `| ${WIDE_HEADINGS.join(" | ")} |`,
  `| ${WIDE_HEADINGS.map(() => "---").join(" | ")} |`,
  `| ${WIDE_HEADINGS.map((_, index) => `${LONG_CELL} ${index}`).join(" | ")} |`,
  `| ${WIDE_HEADINGS.map((_, index) => `short ${index}`).join(" | ")} |`,
].join("\n");

const WIDE_PLACES = ["document", "ask", "comment", "message"] as const;

async function openWideTable(page: Page, place: (typeof WIDE_PLACES)[number]): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Intro.\n\n${WIDE_TABLE}\n`,
    title: "Wide",
  });
  let scope: Locator;
  if (place === "document") {
    await openSpec(page, issue.key, "Intro.");
    scope = documentEditor(page);
  } else if (place === "ask") {
    const ask = await seedAskWithQuestion(issue.key, { question: `Which?\n\n${WIDE_TABLE}` });
    await page.goto(`/issues/${issue.key}/asks/${ask.id}`);
    scope = page.getByTestId("main-content").getByTestId(`ask-${ask.id}`);
  } else if (place === "comment") {
    const comment = await createComment(issue.key, { body: WIDE_TABLE });
    await page.goto(`/issues/${issue.key}/conversation`);
    if ((page.viewportSize()?.width ?? DESKTOP.width) >= 600) {
      scope = await expandedComment(page, comment.id);
    } else {
      await conversationTurn(page, "comment", comment.id)
        .getByRole("button", { name: "Expand thread" })
        .click();
      scope = page.getByRole("dialog", { name: "Thread" });
    }
  } else {
    const message = await createMessage(issue.key, { body: WIDE_TABLE });
    await page.goto(`/issues/${issue.key}/conversation`);
    scope = conversationTurn(page, "message", message.id);
  }
  const table = scope.locator("table").filter({ hasText: "Heading12" }).first();
  await expect(table).toBeVisible();
  await expect(table.locator("th")).toHaveText(WIDE_HEADINGS);
  return table;
}

interface WideTableReading {
  readonly frame: { readonly client: number; readonly scroll: number } | null;
  readonly headers: readonly {
    readonly header: string;
    readonly inner: number;
    readonly text: number;
  }[];
  readonly page: { readonly client: number; readonly inner: number; readonly scroll: number };
  readonly viewport: number | undefined;
}

async function readWideTable(table: Locator): Promise<WideTableReading> {
  const drawn = await table.evaluate(async (element) => {
    await document.fonts.ready;
    let frame: HTMLElement | null = element as HTMLElement;
    while (frame !== null) {
      const overflow = getComputedStyle(frame).overflowX;
      if (overflow === "auto" || overflow === "scroll") break;
      frame = frame.parentElement;
    }
    const headers = [...element.querySelectorAll("th")].map((th) => {
      const style = getComputedStyle(th);
      const probe = document.createElement("span");
      probe.textContent = th.textContent ?? "";
      probe.style.cssText = `position:absolute;visibility:hidden;white-space:nowrap;font:${style.font};letter-spacing:${style.letterSpacing}`;
      document.body.append(probe);
      const text = probe.getBoundingClientRect().width;
      probe.remove();
      const inner =
        th.getBoundingClientRect().width -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight) -
        Number.parseFloat(style.borderLeftWidth) -
        Number.parseFloat(style.borderRightWidth);
      return { header: th.textContent ?? "", inner, text };
    });
    const root = document.documentElement;
    return {
      frame: frame === null ? null : { client: frame.clientWidth, scroll: frame.scrollWidth },
      headers,
      page: { client: root.clientWidth, inner: window.innerWidth, scroll: root.scrollWidth },
    };
  });
  return { ...drawn, viewport: table.page().viewportSize()?.width };
}

const NO_FRAME = "no frame around the table scrolls sideways";
const PAGE_SCROLLS = "the page scrolls sideways";

function wideTableFaults(reading: WideTableReading): string[] {
  const faults: string[] = [];
  if (reading.frame === null) {
    faults.push(NO_FRAME);
  } else if (reading.frame.scroll <= reading.frame.client) {
    faults.push("the table's frame does not scroll sideways");
  }
  if (reading.page.inner !== reading.viewport) faults.push("the page zoomed out");
  if (reading.page.scroll > reading.page.client) faults.push(PAGE_SCROLLS);
  for (const { header, inner, text } of reading.headers) {
    if (inner + 1 < text) faults.push(`column ${header} is narrower than its header`);
  }
  return faults;
}

for (const viewport of [
  { height: 900, width: 1440 },
  { height: 844, width: 390 },
] as const) {
  for (const place of WIDE_PLACES) {
    // SLOW(>=2s): seeds an issue holding the table, opens the place that draws it, and measures it.
    test(`a 12-column table in a ${place} at ${viewport.width}px scrolls in its own frame and keeps each column as wide as its header`, async ({
      page,
    }) => {
      await page.setViewportSize(viewport);
      const reading = await readWideTable(await openWideTable(page, place));
      expect(wideTableFaults(reading), JSON.stringify(reading)).toEqual([]);
    });
  }
}

// SLOW(>=2s): seeds an issue holding the table, opens its comment, and measures it under two faults.
test("the wide-table reading names a table that spills onto the page and a table that crushes its columns", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const table = await openWideTable(page, "comment");
  expect(wideTableFaults(await readWideTable(table))).toEqual([]);
  const spill = await page.addStyleTag({
    content:
      "* { overflow: visible !important; } table { display: table !important; width: max-content !important; max-width: none !important; }",
  });
  const spilled = wideTableFaults(await readWideTable(table));
  expect(spilled).toContain(NO_FRAME);
  expect(spilled).toContain(PAGE_SCROLLS);
  await spill.evaluate((tag) => (tag as Element).remove());
  expect(wideTableFaults(await readWideTable(table))).toEqual([]);
  await page.addStyleTag({
    content:
      "table { display: table !important; table-layout: fixed !important; width: 100% !important; } th > p, td > p { min-width: 0 !important; }",
  });
  const crushed = wideTableFaults(await readWideTable(table));
  expect(
    crushed.filter((fault) => fault.startsWith("column ")),
    crushed.join("; ")
  ).not.toEqual([]);
});

const TWO_COLUMN_HEADINGS = ["Workstream", "What changed"];
const NARROW_HEADINGS = ["One", "Two", "Three"];
const FITTING_HEADINGS = ["Check", "Who holds it", "What the check found"];
const SPANNING_PROSE = "Read the release notes before sending the results to the reviewers. "
  .repeat(11)
  .trim();
const WIDE_TABLES = [
  {
    headings: TWO_COLUMN_HEADINGS,
    layout: "frame",
    rows: [
      ["**Dispatch**", SPANNING_PROSE],
      ["**Serving**", SPANNING_PROSE],
    ],
  },
  { headings: NARROW_HEADINGS, layout: "one line", rows: [["alpha", "beta", "gamma"]] },
  { headings: WIDE_HEADINGS, layout: "scroll", rows: [WIDE_HEADINGS.map(() => SPANNING_PROSE)] },
  {
    headings: FITTING_HEADINGS,
    layout: "frame",
    rows: [
      ["Cache", "The release team holds it", SPANNING_PROSE],
      ["Gate", "The gate keepers hold it", SPANNING_PROSE],
    ],
  },
] as const;

async function readDocumentTableLayout(table: Locator) {
  return table.evaluate(async (element) => {
    await document.fonts.ready;
    const scroller = element.closest<HTMLElement>("[data-markdown-table-scroll]");
    if (scroller === null) throw new Error("The table has no scroll box");
    const columns = Array.from(element.querySelectorAll("th"), (header, index) => {
      const cells = [header, ...element.querySelectorAll(`tr > td:nth-child(${index + 1})`)];
      const box = header.getBoundingClientRect();
      const contributions = cells.map((cell) => {
        const paragraph = cell.querySelector("p");
        if (paragraph === null) throw new Error("The column has a cell without a paragraph");
        const style = getComputedStyle(paragraph);
        const probe = paragraph.cloneNode(true) as HTMLElement;
        probe.style.cssText = `position:absolute;visibility:hidden;white-space:nowrap;font:${style.font};letter-spacing:${style.letterSpacing};word-spacing:${style.wordSpacing};width:max-content;min-width:0;max-width:none;`;
        document.body.append(probe);
        const text = probe.getBoundingClientRect().width;
        probe.remove();
        const limit = 24 * Number.parseFloat(style.fontSize);
        const control = cell.querySelector("[data-markdown-table-header-controls]");
        const controls =
          control === null
            ? 0
            : control.getBoundingClientRect().width +
              (Number.parseFloat(getComputedStyle(control.parentElement ?? cell).columnGap) || 0);
        const cellStyle = getComputedStyle(cell);
        const space =
          Number.parseFloat(cellStyle.paddingLeft) +
          Number.parseFloat(cellStyle.paddingRight) +
          (Number.parseFloat(cellStyle.borderLeftWidth) +
            Number.parseFloat(cellStyle.borderRightWidth)) /
            2;
        return { controls, limit, space, text };
      });
      return { contributions, width: box.width };
    });
    return {
      columns,
      frame: scroller.clientWidth,
      page: {
        client: document.documentElement.clientWidth,
        scroll: document.documentElement.scrollWidth,
      },
      scroll: scroller.scrollWidth,
      width: element.getBoundingClientRect().width,
    };
  });
}

// SLOW(>=2s): opens the four stored width fixtures and measures their laid-out columns and scroll boxes.
test("a document table keeps the four pane-filling layouts with header controls @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Table width cases.\n\n${WIDE_TABLES.map(({ headings, rows }) => markdownTable(headings, rows)).join("\n\n")}`,
    title: "Four table layouts",
  });
  await openSpec(page, issue.key, "Table width cases.");
  const tables = documentEditor(page).locator("table");
  await expect(tables).toHaveCount(WIDE_TABLES.length);
  for (const [index, fixture] of WIDE_TABLES.entries()) {
    const table = tables.nth(index);
    await expect(table.locator("th")).toHaveText(fixture.headings);
    const reading = await readDocumentTableLayout(table);
    const where = `document fixture ${index + 1}`;
    expect(reading.columns, where).toHaveLength(fixture.headings.length);
    expect(reading.page.scroll, where).toBeLessThanOrEqual(reading.page.client);
    const actual =
      reading.scroll > reading.frame + 1
        ? "scroll"
        : Math.abs(reading.width - reading.frame) <= 2
          ? "frame"
          : "one line";
    expect(actual, JSON.stringify(reading)).toBe(fixture.layout);
    for (const { contributions, width } of reading.columns) {
      expect(contributions.length, where).toBeGreaterThan(1);
      const minimum = Math.max(
        ...contributions.map(
          ({ limit, text, controls, space }) => Math.min(limit, text) + controls + space
        )
      );
      expect(width, where).toBeGreaterThanOrEqual(minimum - 2);
    }
    if (index === 0) {
      const [names, words] = reading.columns;
      const natural = Math.max(
        ...names.contributions.map(({ text, controls, space }) => text + controls + space)
      );
      expect(Math.abs(names.width - natural), where).toBeLessThanOrEqual(2);
      expect(words.width, where).toBeGreaterThan(
        words.contributions[1].limit + words.contributions[1].space
      );
    }
  }
});
