/** @stack real Pointer edits save to documents, tables sent from writing boxes are stored and
 *  drawn where readers open them, and stored tables keep their column widths and scroll behavior. */
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  listComments,
  seedAskWithQuestion,
} from "./api";
import { withPeer } from "./document-pages";
import { documentEditor, openSpec } from "./editor";
import { nextFrames } from "./frames";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import { COMMENT_TABLE_HEADERS, seedWideComment } from "./markdown-table-fixtures";
import { expectLayout, expectPixels, readTable, WIDTH_TOLERANCE } from "./markdown-table-layout";
import { POST_TABLE } from "./markdown-table-places";
import {
  keepReading,
  LONG_PROSE,
  markdownTable,
  readWideTable,
  SHORT_TABLE,
  WIDE_TABLES,
} from "./markdown-table-width-fixtures";
import { engineTables } from "./read-back";
import { isPhone } from "./reading-pane";
import {
  conversationTurn,
  expandedComment,
  expectIssueReference,
  type NamedIssue,
  referenceSession,
} from "./reference-surfaces";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { expectSent, load, openBox } from "./textarea-lists";
import { assertPageFits } from "./unclipped";
import { seedWritingBoxes } from "./writing-boxes";

const DESKTOP = { height: 900, width: 1652 };
const WIDE = { height: 900, width: 1440 };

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

const WIDE_PLACES = ["document", "ask", "comment"] as const;

async function openTableComment(page: Page, id: string): Promise<Locator> {
  if (!isPhone(page)) return expandedComment(page, id);
  await conversationTurn(page, "comment", id)
    .getByRole("button", { name: "Expand thread" })
    .click();
  return page.getByRole("dialog", { name: "Thread" });
}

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
  } else {
    const comment = await createComment(issue.key, { body: WIDE_TABLE });
    await page.goto(`/issues/${issue.key}/conversation`);
    scope = await openTableComment(page, comment.id);
  }
  const selector = place === "document" ? "table" : POST_TABLE;
  const table = scope.locator(selector).filter({ hasText: "Heading12" }).first();
  await expect(table).toBeVisible();
  await expect(table.locator("th")).toHaveText(WIDE_HEADINGS);
  return table;
}

interface OverflowReading {
  readonly frame: { readonly client: number; readonly scroll: number } | null;
  readonly headers: readonly {
    readonly header: string;
    readonly inner: number;
    readonly text: number;
  }[];
  readonly page: { readonly client: number; readonly inner: number; readonly scroll: number };
  readonly viewport: number | undefined;
}

async function readOverflow(table: Locator): Promise<OverflowReading> {
  const drawn = await table.evaluate(async (element) => {
    await document.fonts.ready;
    let frame: HTMLElement | null = element as HTMLElement;
    while (frame !== null) {
      const overflow = getComputedStyle(frame).overflowX;
      if (overflow === "auto" || overflow === "scroll") break;
      frame = frame.parentElement;
    }
    const headers = [...element.querySelectorAll("th")].map((th) => {
      const heading = th.querySelector("[data-markdown-table-header-text]") ?? th;
      const style = getComputedStyle(th);
      const textStyle = getComputedStyle(heading);
      const probe = document.createElement("span");
      probe.textContent = heading.textContent ?? "";
      probe.style.cssText = `position:absolute;visibility:hidden;white-space:nowrap;font:${textStyle.font};letter-spacing:${textStyle.letterSpacing}`;
      document.body.append(probe);
      const text = probe.getBoundingClientRect().width;
      probe.remove();
      const inner =
        th.getBoundingClientRect().width -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight) -
        Number.parseFloat(style.borderLeftWidth) -
        Number.parseFloat(style.borderRightWidth);
      return { header: heading.textContent ?? "", inner, text };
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

function wideTableFaults(reading: OverflowReading): string[] {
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
  const phoneTag = viewport.width === 390 ? " @phone" : "";
  for (const place of WIDE_PLACES) {
    // SLOW(>=2s): seeds an issue holding the table, opens the place that draws it, and measures it.
    test(`a 12-column table in a ${place} at ${viewport.width}px scrolls in its own frame and keeps each column as wide as its header${phoneTag}`, async ({
      page,
    }) => {
      await page.setViewportSize(viewport);
      const reading = await readOverflow(await openWideTable(page, place));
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
  expect(wideTableFaults(await readOverflow(table))).toEqual([]);
  const spill = await page.addStyleTag({
    content:
      "* { overflow: visible !important; } table { display: table !important; width: max-content !important; max-width: none !important; }",
  });
  const spilled = wideTableFaults(await readOverflow(table));
  expect(spilled).toContain(NO_FRAME);
  expect(spilled).toContain(PAGE_SCROLLS);
  await spill.evaluate((tag) => (tag as Element).remove());
  expect(wideTableFaults(await readOverflow(table))).toEqual([]);
  await page.addStyleTag({
    content:
      "table { display: table !important; table-layout: fixed !important; width: 100% !important; } :is(th, td, [data-markdown-table-header-text]) > p { min-width: 0 !important; }",
  });
  const crushed = wideTableFaults(await readOverflow(table));
  expect(
    crushed.filter((fault) => fault.startsWith("column ")),
    crushed.join("; ")
  ).not.toEqual([]);
});

const SHORT_TOKEN = "read".repeat(10);
const LONG_TOKEN = "read".repeat(33);
const LONG_NAME =
  "Release verification worksheet for the warehouse team with separate instructions for receiving parcels, checking storage capacity and confirming each afternoon shipment";
const AGENT = asSession(referenceSession);

const LOOK_HEADINGS = [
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
const lookTable = markdownTable(
  LOOK_HEADINGS,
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

const REFERENCE_HEADINGS = ["Step", "Note"];

async function seedSpecAndComment() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Intro.\n\n${lookTable}\n\n${SHORT_TABLE}\n`,
    title: "Markdown table columns",
  });
  const comment = await createComment(issue.key, { body: lookTable }, { login: "bob" });
  return { comment, issue };
}

async function seedWideComments() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Tables with long text" });
  const comments = await Promise.all(
    WIDE_TABLES.map(async ({ markdown }) => {
      const { id } = await createComment(issue.key, { body: markdown }, { login: "bob" });
      return id;
    })
  );
  return { comments, issue };
}

async function seedWideThreads() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Tables with long text" });
  return Promise.all(
    WIDE_TABLES.map(async ({ markdown }) => {
      const root = await createComment(issue.key, { body: "Report on the work." });
      const reply = await createComment(issue.key, { body: markdown, reply_to: root.id }, AGENT);
      return { reply: reply.id, root: root.id };
    })
  );
}

async function expectSeededWidths(
  where: string,
  table: Locator,
  references: readonly NamedIssue[],
  testInfo: TestInfo
): Promise<void> {
  const tag = COMMENT_TABLE_HEADERS.indexOf("Tag");
  const token = COMMENT_TABLE_HEADERS.indexOf("Token");
  const rows = table.locator("tr:visible:has(> td)");
  await expect(table, `${where}: one stored table`).toHaveCount(1);
  await expect(table.locator("th"), `${where}: the seeded headings`).toHaveText(
    COMMENT_TABLE_HEADERS
  );
  await expect(rows, `${where}: all 30 body rows`).toHaveCount(30);
  await expect(rows.first().locator("td").nth(tag)).toHaveText("yes");
  await expect(rows.first().locator("td").nth(token)).toHaveText(LONG_TOKEN);
  for (const reference of references) {
    const address = `dispatch://${reference.key}`;
    await expectIssueReference(
      rows.locator(`a[data-dispatch-ref="${address}"], a[data-dispatch-href="${address}"]`).first(),
      reference
    );
  }

  const reading = await readTable(where, table);
  await keepReading(where, reading, testInfo);
  expect(expectLayout(where, reading), `${where}: the table's layout`).toBe("scroll");
  expect(reading.columns[tag]?.lines.slice(1), `${where}: each short word stays whole`).toEqual(
    Array.from({ length: 30 }, () => 1)
  );
  expect(
    reading.columns[token]?.lines[1],
    `${where}: the 132-character token wraps`
  ).toBeGreaterThan(1);
  await assertPageFits(table.page());
}

// SLOW(>=2s): opens a stored spec and comment and measures all 30 rows in each.
test("the seeded 12-column table keeps its minimum widths and scrolls @phone @webkit @firefox", async ({
  page,
}, testInfo) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue, references } = await seedWideComment({ includeSpec: true });

  await openSpec(page, issue.key, COMMENT_TABLE_HEADERS[0]);
  await expectSeededWidths(
    "seeded spec",
    documentEditor(page).locator("table"),
    references,
    testInfo
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = await openTableComment(page, comment.id);
  await expectSeededWidths("seeded comment", turn.locator(POST_TABLE), references, testInfo);
});

// SLOW(>=2s): stores four tables, opens the live editor, and measures each table.
test("a Markdown table with long text takes the width of the spec page @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: WIDE_TABLES.map(({ markdown }) => markdown).join("\n\n"),
    title: "Tables with long text",
  });

  await pinFontFaces(page);
  await page.goto(`/issues/${issue.key}/spec`);
  await expectPinnedFaces(page);
  const specTables = documentEditor(page).locator("table");
  await expect(specTables, "the spec's tables").toHaveCount(WIDE_TABLES.length);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    await readWideTable(`spec (${wide.name})`, specTables.nth(at), wide, testInfo);
  }
});

// SLOW(>=2s): opens the live editor, resolves two references, and measures the full and displayed titles.
test("a document table with long references fits its document column @webkit @firefox", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const named = await createIssue({ project: "CORE", title: LONG_NAME });
  const { artifact } = await createIssueArtifact(named.key, {
    content: "# Worksheet\n\nCheck the parcels before loading.\n",
    name: LONG_NAME,
  });
  const reference = `dispatch://${named.key}/artifact/${artifact.slug}`;
  const issue = await createIssue({
    project: "CORE",
    spec: markdownTable(REFERENCE_HEADINGS, [
      ["one", `${LONG_PROSE} See ${reference} for the list.`],
      ["two", named.key],
    ]),
    title: "A document that cites a release worksheet",
  });
  const where = "spec (e)";
  await page.setViewportSize({ height: 900, width: 1572 });
  await pinFontFaces(page);
  await page.goto(`/issues/${issue.key}/spec`);
  await expectPinnedFaces(page);
  const cited = documentEditor(page).locator("table");
  await expect(cited.locator("th")).toHaveText(REFERENCE_HEADINGS);
  const link = cited.locator(`a.dispatch-reference[data-dispatch-href="${reference}"]`);
  await expect(link, `${where}: the cited document's title is visible`).toBeVisible();
  await expect(link, `${where}: the cited document is drawn by its name`).toContainText(LONG_NAME);
  await expectIssueReference(
    cited.locator(`a.dispatch-reference[data-dispatch-href="dispatch://${named.key}"]`),
    named
  );
  const cites = await readTable(where, cited);
  await keepReading(where, cites, testInfo);
  const note = cites.columns[1];
  const title = cites.reference;
  if (note === undefined || title === undefined) {
    throw new Error(`${where}: no second column or no reference`);
  }
  expect(title.whole, `${where}: the whole title is wider than 24em`).toBeGreaterThan(
    title.em24 + WIDTH_TOLERANCE
  );
  expect(title.width, `${where}: the displayed title is capped at 24em`).toBeLessThanOrEqual(
    title.em24 + WIDTH_TOLERANCE
  );
  expect(expectLayout(where, cites), `${where}: the table's layout`).toBe("frame");
  expect(note.content, `${where}: the second column is wider than 24em`).toBeGreaterThan(note.em24);
  expect(cites.client, `${where}: the document column is 900px wide`).toBe(900);
  expect(cites.tableWidth, `${where}: the native table fits its scroll box`).toBeLessThanOrEqual(
    cites.client + WIDTH_TOLERANCE
  );
  await assertPageFits(page);
});

// SLOW(>=2s): stores four comments and measures them in the Conversation tab.
test("a Markdown table with long text takes the width of the Conversation tab @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  const { comments, issue } = await seedWideComments();

  await pinFontFaces(page);
  await page.goto(`/issues/${issue.key}/conversation`);
  await expectPinnedFaces(page);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    const comment = comments[at];
    if (comment === undefined) throw new Error(`no comment holds table (${wide.name})`);
    const turn = await openTableComment(page, comment);
    await readWideTable(`Conversation (${wide.name})`, turn.locator(POST_TABLE), wide, testInfo);
  }
});

// SLOW(>=2s): opens the same 51-row table in a spec and a comment and changes the shown page.
test("a table uses its widest cell on every page @webkit @firefox", async ({ page }) => {
  const markdown = markdownTable(
    ["Note", "Rank"],
    [...Array.from({ length: 50 }, () => ["ok", "A"]), [LONG_PROSE, "Z"]]
  );
  await page.setViewportSize(DESKTOP);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Intro.\n\n${markdown}\n`,
    title: "Paged table widths",
  });
  const comment = await createComment(issue.key, { body: markdown }, { login: "bob" });
  await pinFontFaces(page);

  for (const where of ["spec", "comment"] as const) {
    await test.step(where, async () => {
      let table: Locator;
      if (where === "spec") {
        await openSpec(page, issue.key, "Intro.");
        table = documentEditor(page).locator("table");
      } else {
        await page.goto(`/issues/${issue.key}/conversation`);
        table = (await openTableComment(page, comment.id)).locator(POST_TABLE);
      }
      await expectPinnedFaces(page);
      const frame = table.locator("xpath=ancestor::*[@data-markdown-table-frame][1]");
      const pager = frame.locator("[data-markdown-table-pager]");
      const shown = table.locator("tr:visible > td:first-child");
      const heading = table.getByRole("columnheader", { name: /^Note\b/ });
      const width = () =>
        settledValue(`${where} Note width`, () =>
          heading.evaluate((cell) => cell.getBoundingClientRect().width)
        );

      await expect(pager.getByText("Page 1 of 2", { exact: true })).toBeVisible();
      await expect(shown).toHaveCount(50);
      await expect(shown.last()).toHaveText("ok");
      await expect
        .configure({ soft: true })
        .poll(
          () =>
            table.evaluate((element) =>
              Math.abs(
                element.getBoundingClientRect().width - (element.parentElement?.clientWidth ?? 0)
              )
            ),
          { message: `${where} page one fills the scroller` }
        )
        .toBeLessThanOrEqual(WIDTH_TOLERANCE);
      const first = await width();

      await pager.getByRole("button", { name: /Next/ }).click();
      await expect(shown).toHaveText([LONG_PROSE]);
      const second = await width();
      const { cap, room, tableWidth } = await shown.first().evaluate((cell) => ({
        cap: 24 * Number.parseFloat(getComputedStyle(cell.querySelector("p") ?? cell).fontSize),
        room: cell.closest("[data-markdown-table-scroll]")?.clientWidth ?? 0,
        tableWidth: cell.closest("table")?.getBoundingClientRect().width ?? 0,
      }));
      expect(second, `${where} page two grows the long column past its text cap`).toBeGreaterThan(
        cap
      );
      expectPixels(tableWidth, room, `${where} page two fills the scroller`);
      expect
        .soft(Math.abs(first - second), `${where} page one width ${first}, page two ${second}`)
        .toBeLessThanOrEqual(WIDTH_TOLERANCE);

      await table.getByRole("button", { name: "Sort by Rank", exact: true }).click();
      await expect(shown).toHaveCount(50);
      await expect(shown.last()).toHaveText("ok");
      const sorted = await width();
      expect
        .soft(Math.abs(sorted - second), `${where} sorted page one ${sorted}, page two ${second}`)
        .toBeLessThanOrEqual(WIDTH_TOLERANCE);
    });
  }
});

// SLOW(>=2s): a second browser saves two edits to a paged comment.
test("a paged comment keeps its natural widths through repaint @webkit @firefox", async ({
  browser,
  page,
}, info) => {
  const headings = ["Note", "Rank"];
  const medium = "A medium line of several words";
  const shortened = "This edited text is still the widest cell";
  const body = (count: number, first: string, last: string) => {
    const rows = Array.from({ length: count }, () => ["ok", "A"]);
    rows[0] = [first, "A"];
    if (count > 51) rows[50] = [medium, "A"];
    rows[count - 1] = [last, "Z"];
    return markdownTable(headings, rows);
  };
  await page.setViewportSize(DESKTOP);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Paged comment repaint" });
  const reference = await createComment(issue.key, {
    body: markdownTable(headings, [
      ["now", "A"],
      [medium, "A"],
      [shortened, "Z"],
    ]),
  });
  const url = `/issues/${issue.key}/conversation`;
  const note = (table: Locator) => table.getByRole("columnheader", { name: /^Note\b/ });
  const width = (cell: Locator) =>
    cell.evaluate((element) => element.getBoundingClientRect().width);
  await pinFontFaces(page);
  await page.goto(url);
  await expectPinnedFaces(page);
  const referenceTable = (await openTableComment(page, reference.id)).locator(POST_TABLE);
  expect(
    expectLayout("shortened reference", await readTable("shortened reference", referenceTable))
  ).toBe("one line");
  const shortenedWidth = await width(note(referenceTable));
  for (const count of [51, 500]) {
    await test.step(`${count} rows`, async () => {
      const comment = await createComment(
        issue.key,
        { body: body(count, "ok", LONG_PROSE) },
        { login: "bob" }
      );
      await page.reload();
      const table = (await openTableComment(page, comment.id)).locator(POST_TABLE);
      const first = table.locator("tr:visible > td:first-child").first();
      const heading = note(table);
      await expect.poll(() => width(heading)).toBeGreaterThan(700);
      const start = await width(heading);
      await withPeer(browser, async (peer) => {
        await peer.goto(url);
        const card = await openTableComment(peer, comment.id);
        const edit = async (label: string, last: string, expected: number) => {
          await card.getByRole("button", { name: "Edit", exact: true }).click();
          await card
            .getByRole("textbox", { name: "Edit comment", exact: true })
            .fill(body(count, label, last));
          const old = await table.elementHandle();
          const monitor = await old.evaluateHandle((original) => {
            const root = original.closest(".dispatch-markdown");
            const samples: { width: number; hint: string; hidden: boolean }[] = [];
            let id: number;
            function sample() {
              const current = root?.querySelector("table");
              const header = current?.querySelector("th");
              const lastRow = current?.querySelector(
                "[data-markdown-table-content] > tr:last-child"
              );
              if (current !== original && header != null && lastRow != null) {
                samples.push({
                  width: header.getBoundingClientRect().width,
                  hint: header.style.getPropertyValue("--proof-column-line"),
                  hidden: getComputedStyle(lastRow).display === "none",
                });
              }
              id = requestAnimationFrame(sample);
            }
            id = requestAnimationFrame(sample);
            return {
              stop() {
                cancelAnimationFrame(id);
                return { detached: !original.isConnected, samples };
              },
            };
          });
          let trace: {
            detached: boolean;
            samples: { width: number; hint: string; hidden: boolean }[];
          };
          let settled: number;
          try {
            const saved = peer.waitForResponse(
              (response) =>
                response.request().method() === "PUT" &&
                response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
            );
            await card.getByRole("button", { name: "Save", exact: true }).click();
            expect((await saved).ok()).toBe(true);
            await expect(first).toHaveText(label);
            await expect
              .poll(async () => Math.abs((await width(heading)) - expected))
              .toBeLessThanOrEqual(WIDTH_TOLERANCE);
            await nextFrames(page);
            settled = await width(heading);
          } finally {
            trace = await monitor.evaluate((reading) => reading.stop());
            await monitor.dispose();
            await old.dispose();
          }
          const { detached, samples } = trace;
          const reading = { start, expected, settled, ...trace };
          console.log(
            `PAGED REPAINT ${info.project.name} ${count} ${label} ${JSON.stringify(reading)}`
          );
          await info.attach(`paged-${count}-${label}`, {
            body: JSON.stringify(reading),
            contentType: "application/json",
          });
          expect(detached).toBe(true);
          expect(samples.length).toBeGreaterThan(1);
          expect(samples.every(({ hidden }) => hidden)).toBe(true);
          expectPixels(settled, expected, `${count} rows after ${label}`, WIDTH_TOLERANCE);
          expectPixels(samples[0].width, start, "first replacement frame", WIDTH_TOLERANCE);
          expectPixels(
            samples[samples.length - 1].width,
            expected,
            "last replacement frame",
            WIDTH_TOLERANCE
          );
          const deviations = samples.map(({ width }) =>
            Math.min(Math.abs(width - start), Math.abs(width - expected))
          );
          expect.soft(Math.max(...deviations)).toBeLessThanOrEqual(WIDTH_TOLERANCE);
        };
        await edit("yes", LONG_PROSE, start);
        if (count === 500) {
          expect(shortenedWidth).toBeLessThan(start - 300);
          await edit("now", shortened, shortenedWidth);
        }
      });
    });
  }
});

// SLOW(>=2s): stores four Inbox threads and measures them in the reading pane.
test("a Markdown table with long text takes the width of the Inbox's reading pane @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  const threads = await seedWideThreads();

  await pinFontFaces(page);
  await page.goto("/");
  await expectPinnedFaces(page);
  const first = threads[0];
  if (first === undefined) throw new Error("no first Inbox thread");
  await selectRow(page, replyRowId(first.root));
  const divider = page.getByRole("separator", { name: "Resize the list" });
  await expect(divider).toBeVisible();
  const listWidth = async () =>
    Number.parseFloat((await divider.getAttribute("aria-valuenow")) ?? "");
  const originalListWidth = await listWidth();
  expect(originalListWidth).toBeGreaterThan(0);
  const originalPaneWidth = (await inboxPane(page).boundingBox())?.width;
  if (originalPaneWidth === undefined) throw new Error("no visible Inbox pane");
  await divider.press("ArrowLeft");
  await expect.poll(listWidth).toBeLessThan(originalListWidth);
  const narrowerListWidth = await listWidth();
  await divider.press("ArrowLeft");
  await expect.poll(listWidth).toBeLessThan(narrowerListWidth);
  await expect
    .poll(async () => (await inboxPane(page).boundingBox())?.width)
    .toBeGreaterThan(originalPaneWidth);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    const thread = threads[at];
    if (thread === undefined) throw new Error(`no thread holds table (${wide.name})`);
    await selectRow(page, replyRowId(thread.root));
    const turn = inboxPane(page).locator(`[data-inbox-thread-turn="${thread.reply}"]`);
    await readWideTable(`Inbox (${wide.name})`, turn.locator(POST_TABLE), wide, testInfo);
  }
});

async function tableLook(where: string, table: Locator) {
  await expect(table).toBeVisible();
  await expect(table.locator("th")).toHaveText(LOOK_HEADINGS);
  await expect(
    table.page().locator("[data-markdown-pending]"),
    `${where}: no body on the page still owes its formatting`
  ).toHaveCount(0);
  await table.evaluate(() => document.fonts.ready.then(() => undefined));
  await nextFrames(table.page());
  return settledValue(`${where}: the table's look`, () =>
    table.evaluate((element) => {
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
      const textRange = document.createRange();
      const wrapping = [3, 4, 5].map((column) => {
        const text = cell(`td:nth-child(${column}) > p`).firstChild;
        if (!(text instanceof Text)) throw new Error(`column ${column} has no plain text`);
        textRange.selectNodeContents(text);
        const lines = new Set(Array.from(textRange.getClientRects(), (rect) => rect.top)).size;
        const splitWords: string[] = [];
        for (const word of text.data.matchAll(/\S+/gu)) {
          textRange.setStart(text, word.index);
          textRange.setEnd(text, word.index + word[0].length);
          const wordLines = new Set(Array.from(textRange.getClientRects(), (rect) => rect.top));
          if (wordLines.size > 1) splitWords.push(word[0]);
        }
        return { lines, splitWords };
      });
      const header = cell("th");
      const style = getComputedStyle(header);
      return {
        body: skin(cell("td")),
        center: alignment(cell("td:nth-child(11)")),
        header: skin(header),
        right: alignment(cell("td:nth-child(12)")),
        shade: style.backgroundColor,
        weight: Number.parseFloat(style.fontWeight),
        wrapping,
      };
    })
  );
}

// SLOW(>=2s): loads a spec and a comment and measures both in light and dark.
test("a Markdown table in a comment looks like the table in a document @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedSpecAndComment();
  await pinFontFaces(page);
  const looks = async (place: string, table: Locator) => {
    await page.emulateMedia({ colorScheme: "light" });
    const light = await tableLook(`light ${place}`, table);
    await page.emulateMedia({ colorScheme: "dark" });
    return { dark: await tableLook(`dark ${place}`, table), light };
  };
  await openSpec(page, issue.key, "Intro.");
  await expectPinnedFaces(page);
  const specTables = documentEditor(page).locator("table");
  await expect(specTables).toHaveCount(2);
  const spec = await looks("spec", specTables.first());
  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = await openTableComment(page, comment.id);
  const post = await looks("comment", turn.locator(POST_TABLE));
  for (const theme of ["light", "dark"] as const) {
    const { center, right, wrapping: _wrapping, ...skin } = spec[theme];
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
      const [prose, short, long] = look.wrapping;
      if (prose === undefined || short === undefined || long === undefined) {
        throw new Error(`${theme} ${place}: missing word-wrapping cells`);
      }
      expect(prose.lines, `${theme} ${place}: prose wraps at spaces`).toBeGreaterThan(1);
      expect(prose.splitWords, `${theme} ${place}: prose has no split words`).toEqual([]);
      expect(short.lines, `${theme} ${place}: the short token stays on one line`).toBe(1);
      expect(long.splitWords, `${theme} ${place}: only the oversized token breaks`).toEqual([
        LONG_TOKEN,
      ]);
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
