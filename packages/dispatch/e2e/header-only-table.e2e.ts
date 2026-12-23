/** @stack real the browser's editor syncs the document the server's live room holds (`/ws/doc`),
 *  and the stored text and versions a write would change are the server's */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { SAVE_AFTER_MS } from "../web/src/features/priorities/InPlaceField";
import {
  createIssue,
  createPriority,
  createProject,
  editArtifact,
  getArtifactText,
  getArtifactVersion,
  latestVersion,
  listPriorities,
} from "./api";
import { watchDocumentWrites } from "./document-writes";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { sql } from "./psql";
import { engineTables } from "./read-back";
import { spendPageClock } from "./round-trips";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";
import { asUser } from "./users";

const entry = fixture("table-header-only");

const paragraphs = fixture("paragraphs");

async function seedSpec(spec: string, title: string) {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec, title });
}

async function seedTableThenParagraphs() {
  const issue = await seedSpec(entry.markdown, "Header-only table before paragraphs");
  const id = issue.primary_artifact_id;
  await editArtifact(
    id,
    { ops: [{ after: "end", markdown: paragraphs.markdown, op: "insert" }] },
    { as: "agent" }
  );
  const stored = (await getArtifactText(id)).markdown;
  const version = await latestVersion(id);
  expect(
    stored.startsWith(entry.markdown),
    `the stored document does not start with the corpus's table: ${JSON.stringify(stored)}`
  ).toBe(true);
  expect(
    stored.split("\n").filter((line) => /^\|(?:[ \t]*\|)+[ \t]*$/.test(line)),
    "the stored table holds a body row of empty cells, so it is not a header row alone"
  ).toEqual([]);
  const afterTheTable = stored.slice(entry.markdown.length);
  expect(afterTheTable, "no paragraph follows the stored table").toContain(
    paragraphs.reading.paragraphs[1].text
  );
  return { afterTheTable, id, issue, stored, version };
}

async function storedTableAndParagraphs(id: string, afterTheTable: string) {
  const stored = (await getArtifactText(id)).markdown;
  return { paragraphsKept: stored.endsWith(afterTheTable), tables: engineTables(stored) };
}

async function expectSettled(id: string): Promise<void> {
  const owed = `select count(*) from doc_settlements_pending where artifact_id = ${sqlLiteral(id)}`;
  await expect
    .poll(() => sql(owed), { message: "the server never settled the document" })
    .toBe("0");
}

async function dragAcrossCells(page: Page, editor: Locator, from: string, to: string) {
  const middle = async (text: string) => {
    const cell = editor.locator("th, td").filter({ hasText: new RegExp(`^${text}$`) });
    await expect(cell, `the editor draws no one cell holding ${text}`).toHaveCount(1);
    await expect(cell, `the cell holding ${text} is not drawn`).toBeVisible();
    // The wait above drew the cell, and a drawn element has a box, so its box is there.
    const box = await cell.boundingBox();
    if (box === null) throw new Error(`the cell holding ${text} has no layout`);
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  };
  const start = await middle(from);
  const end = await middle(to);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x, end.y, { steps: 10 });
  await page.mouse.up();
}

test.describe("opening a document whose table has a header row alone", () => {
  // SLOW(>=2s): two opens of the live document, the first held until every frame it sent its
  test("writes no version at the open, and the reader's first edit inside it still repairs the table", async ({
    browser,
  }) => {
    const issue = await seedSpec(entry.markdown, "Header-only table");
    const id = issue.primary_artifact_id;
    const text = (await getArtifactText(id)).markdown;
    const version = await latestVersion(id);
    expect(text, "the server stored the corpus document otherwise than its bytes").toBe(
      entry.markdown
    );

    const opened = await asUser(browser, "alice");
    try {
      const page = await opened.newPage();
      const sent = await watchDocumentWrites(page);
      await openSpec(page, issue.key, "h1");
      await placeCaret(page, "after", "h1");
      await sent.heard();
      expect(sent.writes, "the open or the caret move sent its document a write").toEqual([]);
    } finally {
      await opened.close();
    }
    await expectSettled(id);
    expect(
      (await getArtifactText(id)).markdown,
      "opening the document changed its stored text"
    ).toBe(text);
    expect(await latestVersion(id), "opening the document wrote a version").toBe(version);

    const editing = await asUser(browser, "alice");
    try {
      const page = await editing.newPage();
      await openSpec(page, issue.key, "h1");
      await placeCaret(page, "after", "h1");
      await page.keyboard.type("x");
      await expect
        .poll(async () => (await getArtifactText(id)).markdown)
        .toBe("| h1x | h2 |\n| --- | --- |\n|  |  |\n");
    } finally {
      await editing.close();
    }
  });
});

test.describe("another writer's change that brings a table with a header row alone to an open document", () => {
  test("writes no version from the open editor and leaves the stored text as that change made it", async ({
    browser,
  }) => {
    const issue = await seedSpec(paragraphs.markdown, "Paragraphs");
    const id = issue.primary_artifact_id;

    const context = await asUser(browser, "alice");
    let written: { text: string; version: number };
    try {
      const page = await context.newPage();
      const sent = await watchDocumentWrites(page);
      await openSpec(page, issue.key, paragraphs.reading.paragraphs[1].text);
      const before = await latestVersion(id);
      await editArtifact(
        id,
        { ops: [{ after: "end", markdown: entry.markdown, op: "insert" }] },
        { as: "agent" }
      );
      const version = await latestVersion(id);
      expect(version, "the other writer's change wrote no version of its own").toBe(before + 1);
      written = { text: (await getArtifactVersion(id, version)).markdown, version };
      expect(
        written.text.endsWith(entry.markdown),
        `the other writer's version does not end with the corpus's table, a header row alone with no body row under it: ${JSON.stringify(written.text)}`
      ).toBe(true);
      await expect(documentEditor(page).locator("table")).toHaveCount(1);
      await placeCaret(page, "after", paragraphs.reading.paragraphs[1].text);
      await sent.heard();
      expect(sent.writes, "the open editor sent its document a write").toEqual([]);
    } finally {
      await context.close();
    }
    await expectSettled(id);
    expect(
      (await getArtifactText(id)).markdown,
      "the open editor changed the stored text the other writer's change made"
    ).toBe(written.text);
    expect(await latestVersion(id), "the open editor wrote a version").toBe(written.version);
  });
});

test.describe("the arrow keys and a drag in a table with a header row alone that an open editor holds unrepaired", () => {
  for (const { does, edit, cells } of [
    {
      cells: [
        ["", "h2"],
        ["", ""],
      ],
      does: "Backspace empties that cell alone",
      edit: (page: Page) => page.keyboard.press("Backspace"),
    },
    {
      cells: [
        ["y", "h2"],
        ["", ""],
      ],
      does: "a typed character replaces that cell's text alone",
      edit: (page: Page) => page.keyboard.type("y"),
    },
  ]) {
    // SLOW(>=2s): one open of the live document, the caret move and the arrow key held until every
    test(`Shift+ArrowDown from h1 selects that cell alone and writes no version, and ${does}`, async ({
      browser,
    }) => {
      const { afterTheTable, id, issue, stored, version } = await seedTableThenParagraphs();

      const context = await asUser(browser, "alice");
      try {
        const page = await context.newPage();
        const sent = await watchDocumentWrites(page);
        await openSpec(page, issue.key, "h1");
        await placeCaret(page, "after", "h1");
        await page.keyboard.press("Shift+ArrowDown");
        await expect(
          documentEditor(page).locator(".selectedCell"),
          "Shift+ArrowDown selected another thing than the one header cell"
        ).toHaveCount(1);
        await sent.heard();
        expect(
          sent.writes,
          "the caret move or the arrow key, neither of them an edit, sent the document a write"
        ).toEqual([]);
        await expectSettled(id);
        expect(
          await latestVersion(id),
          "the caret move or the arrow key, neither of them an edit, wrote a version"
        ).toBe(version);
        expect(
          (await getArtifactText(id)).markdown,
          "the caret move or the arrow key changed the stored text"
        ).toBe(stored);

        await edit(page);

        await expect
          .poll(() => storedTableAndParagraphs(id, afterTheTable))
          .toEqual({ paragraphsKept: true, tables: [cells] });
      } finally {
        await context.close();
      }
    });
  }

  // SLOW(>=2s): one open of the live document, a mouse drag held until every frame the page sent
  test("a drag from h1 to h2 selects those two cells alone and writes no version, and Backspace empties them alone", async ({
    browser,
  }) => {
    const { afterTheTable, id, issue, stored, version } = await seedTableThenParagraphs();

    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const sent = await watchDocumentWrites(page);
      await openSpec(page, issue.key, "h1");
      const editor = documentEditor(page);
      await dragAcrossCells(page, editor, "h1", "h2");
      await expect(
        editor.locator(".selectedCell"),
        "the drag selected other cells than h1 and h2"
      ).toHaveCount(2);
      await sent.heard();
      expect(sent.writes, "the drag, which is no edit, sent the document a write").toEqual([]);
      await expectSettled(id);
      expect(await latestVersion(id), "the drag, which is no edit, wrote a version").toBe(version);
      expect((await getArtifactText(id)).markdown, "the drag changed the stored text").toBe(stored);

      await page.keyboard.press("Backspace");

      await expect
        .poll(() => storedTableAndParagraphs(id, afterTheTable))
        .toEqual({
          paragraphsKept: true,
          tables: [
            [
              ["", ""],
              ["", ""],
            ],
          ],
        });
    } finally {
      await context.close();
    }
  });
});

const SHORT_ROW = "| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n";
const SHORT_ROW_AFTER_A_FULL_ROW = "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n";

function cellsPerRow(editor: Locator): Promise<number[]> {
  return editor
    .locator("tr")
    .evaluateAll((rows) => rows.map((row) => row.querySelectorAll("th, td").length));
}

test.describe("a drag across a short row of a table in a priority's description, which its editor holds unrepaired", () => {
  for (const { description, drawn, from, kept, name, to } of [
    {
      description: SHORT_ROW,
      drawn: [2, 1, 2],
      from: "h2",
      kept: [
        ["h1", ""],
        ["x", ""],
        ["a", ""],
      ],
      name: "a short row",
      to: "b",
    },
    {
      description: SHORT_ROW_AFTER_A_FULL_ROW,
      drawn: [2, 2, 1, 2],
      from: "b",
      kept: [
        ["h1", "h2"],
        ["a", ""],
        ["x", ""],
        ["c", ""],
      ],
      name: "a short row after a full row",
      to: "d",
    },
  ]) {
    // SLOW(>=2s): one open of a priority's page, a mouse drag, the editor's save wait spent on the
    test(`a drag from ${from} to ${to} across ${name} selects those two cells alone and writes nothing, and Backspace empties them alone`, async ({
      browser,
    }) => {
      const priority = await createPriority({
        description,
        owner: "alice",
        title: `Table with ${name}`,
      });
      const storedDescription = async () =>
        (await listPriorities()).priorities?.find((row) => row.id === priority.id)?.description;
      const stored = await storedDescription();

      const context = await asUser(browser, "alice");
      try {
        const page = await context.newPage();
        await page.setViewportSize({ height: 900, width: 1440 });
        await page.clock.install();
        const traffic = watchApiRequests(page);
        await page.goto(`/priorities/${priority.id}`);
        const editor = page.getByRole("textbox", { exact: true, name: "Description" });
        await expect
          .poll(() => cellsPerRow(editor), "the editor does not draw the short row unrepaired")
          .toEqual(drawn);
        await dragAcrossCells(page, editor, from, to);
        await expect(
          editor.locator(".selectedCell"),
          `the drag selected other cells than ${from} and ${to}`
        ).toHaveCount(2);
        await spendPageClock(
          page,
          SAVE_AFTER_MS,
          () => traffic.quietFor(0),
          true,
          "a request the page sent in the save wait never ended"
        );
        expect(await storedDescription(), "the drag, which is no edit, wrote the description").toBe(
          stored
        );

        await page.keyboard.press("Backspace");
        await editor.blur();

        await expect
          .poll(async () => engineTables((await storedDescription()) ?? ""))
          .toEqual([kept]);
      } finally {
        await context.close();
      }
    });
  }
});
