/** These rows read the versions Dispatch saves after live table edits, including edits made
 *  offline by different readers. A recording cannot answer a new write or relay it to a peer.
 *
 *  @stack real each row saves a table edit and reads the version the server stores, some after
 *  a second reader's offline edit */
import { readFile } from "node:fs/promises";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createAsk, createComment, getArtifactBlocks, patchIssue } from "./api";
import {
  DOCUMENT_PAGES,
  DOCUMENT_PAGES_WITHOUT_MENUS,
  documentViewport,
  emptyLineAfter,
  expectSaved,
  insertButton,
  insertMenu,
  item,
  openDocument,
  type SeededDocument,
  savedDocument,
  spec,
  withinFive,
  withPeer,
} from "./document-pages";
import { connectedDot, documentEditor, documentTransport, expectMark, placeCaret } from "./editor";
import { expectOpeningLanded, focusRow } from "./issue-page-g";
import { refPicker } from "./ref-picker";
import { type Browser, expect, type Locator, type Page, test } from "./test";

const before = "Before the table.";
const after = "After the table.";
const paragraphs = `${before}\n\n${after}\n`;
const paragraphsWithEmptyLine = `${before}\n\n\n\n${after}\n`;
const undo = (page: Page) => page.keyboard.press("ControlOrMeta+z");
const tableChord = (page: Page) => page.keyboard.press("ControlOrMeta+/");

const tableButton = (page: Page) => page.getByRole("button", { name: "Edit table", exact: true });
const tableMenu = (page: Page) => page.getByRole("menu", { name: "Edit table", exact: true });
const table = (page: Page) => documentEditor(page).locator("table");
const cell = (page: Page, row: number, col: number) =>
  table(page).locator("tr").nth(row).locator("th, td").nth(col);

const plain = "---";
const centered = ":---:";
const emptyCells = (width: number) => Array.from({ length: width }, () => "");
const pipeRow = (values: readonly string[]) => `| ${values.join(" | ")} |`;

function markdownTable(rows: readonly (readonly string[])[], alignment: readonly string[]) {
  const [header, ...body] = rows;
  return [header, alignment, ...body].map(pipeRow).join("\n");
}

function specWithTable(rows: readonly (readonly string[])[], alignment: readonly string[]) {
  return `${before}\n\n${markdownTable(rows, alignment)}\n\n${after}\n`;
}

async function tableId(document: SeededDocument) {
  const blocks = await getArtifactBlocks(document.id);
  const tables = blocks.filter(({ type }) => type === "table");
  expect(tables).toHaveLength(1);
  expect(tables[0].id).toBeTruthy();
  return tables[0].id;
}

function withDocumentPeer(
  browser: Browser,
  page: Page,
  document: SeededDocument,
  check: (peer: Page) => Promise<void>
) {
  return withPeer(browser, async (peer) => {
    await page.setViewportSize(documentViewport);
    await Promise.all([openDocument(page, document), openDocument(peer, document)]);
    await check(peer);
  });
}

async function tableGrid(page: Page) {
  return table(page)
    .locator("tr")
    .evaluateAll((rows) =>
      rows.map((row) =>
        Array.from((row as HTMLTableRowElement).cells, (cell) => {
          const paragraph = cell.querySelector("p");
          if (!paragraph) return undefined;
          // Peer cursor labels are visible in the cell but are not part of its text.
          const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT, {
            acceptNode: (node) =>
              node.parentElement?.closest('[contenteditable="false"]')
                ? NodeFilter.FILTER_REJECT
                : NodeFilter.FILTER_ACCEPT,
          });
          let text = "";
          for (let node = walker.nextNode(); node; node = walker.nextNode()) {
            text += node.textContent;
          }
          return text.trim();
        })
      )
    );
}

async function expectGrid(page: Page, rows: readonly (readonly string[])[]) {
  await expect(table(page)).toHaveCount(1, withinFive);
  await expect.poll(() => tableGrid(page), withinFive).toEqual(rows);
  await expect(table(page).locator("th")).toHaveCount(rows[0].length, withinFive);
  await expect(table(page).locator("td")).toHaveCount(
    (rows.length - 1) * rows[0].length,
    withinFive
  );
}

async function expectCaretIn(target: Locator) {
  await expect
    .poll(() =>
      target.evaluate((element) => {
        const selection = element.ownerDocument.getSelection();
        return selection?.isCollapsed === true && element.contains(selection.anchorNode);
      })
    )
    .toBe(true);
}

async function openTableMenu(page: Page) {
  const button = tableButton(page);
  await expect(button).toBeVisible();
  expect(await button.evaluate((element) => element.closest("td, th, table") === null)).toBe(true);
  await button.click();
  const menu = tableMenu(page);
  await expect(menu).toBeVisible();
  expect(await menu.evaluate((element) => element.closest("td, th, table") === null)).toBe(true);
  return menu;
}

async function pickTableItem(page: Page, name: string) {
  await item(await openTableMenu(page), name).click();
  await expect(tableMenu(page)).toHaveCount(0);
}

const blankTable = Array.from({ length: 3 }, () => emptyCells(3));
const blankAlignment = [plain, plain, plain];

for (const target of DOCUMENT_PAGES) {
  // SLOW(>=2s): Two browser contexts load the document, and two saved versions are read back.
  test(`insert: pointer adds and undoes a table on the ${target.name}`, async ({
    browser,
    page,
  }) => {
    const document = await target.seed(paragraphs);
    await withDocumentPeer(browser, page, document, async (peer) => {
      await emptyLineAfter(page, before);
      // The setup's empty paragraph is saved before the menu action, so Undo must restore it too.
      await expectSaved(page, document, paragraphsWithEmptyLine);
      await expect(table(page)).toHaveCount(0);
      await expect(insertMenu(page)).toHaveCount(0);
      await insertButton(page).click();
      await expect(item(insertMenu(page), "Image")).toBeVisible();
      await item(insertMenu(page), "Table").click();
      await expectCaretIn(cell(page, 0, 0));
      await Promise.all([expectGrid(page, blankTable), expectGrid(peer, blankTable)]);
      await expectSaved(page, document, specWithTable(blankTable, blankAlignment));
      await tableId(document);
      await undo(page);
      await expect(table(page)).toHaveCount(0);
      await expect(table(peer)).toHaveCount(0, withinFive);
      await expectSaved(page, document, paragraphsWithEmptyLine);
    });
  });
}

// SLOW(>=2s): The keyboard actions make a live table and save the first header cell.
test("insert: slash and `ta` list Table first, and typing starts in its first header cell", async ({
  page,
}) => {
  const document = await spec.seed(paragraphs);
  await openDocument(page, document);
  await emptyLineAfter(page, before);
  await page.keyboard.press("/");
  await expect(item(insertMenu(page), "Table")).toBeVisible();
  await expect(item(insertMenu(page), "Image")).toBeVisible();
  await page.keyboard.type("ta");
  await expect(insertMenu(page).getByRole("menuitem")).toHaveText(["Table", "Task list"]);
  await page.keyboard.press("Enter");
  await expectGrid(page, blankTable);
  await page.keyboard.type("H1");
  const rows = [["H1", "", ""], ...blankTable.slice(1)];
  await expectGrid(page, rows);
  await expectSaved(page, document, specWithTable(rows, blankAlignment));
});

// SLOW(>=2s): The phone mounts a live editor, takes two taps and saves the result.
test("insert: taps on the plus and Table work on a phone @phone @phone-only", async ({ page }) => {
  const document = await spec.seed(paragraphs);
  await openDocument(page, document);
  await emptyLineAfter(page, before);
  await insertButton(page).tap();
  await item(insertMenu(page), "Table").tap();
  await expectCaretIn(cell(page, 0, 0));
  await expectGrid(page, blankTable);
  await expectSaved(page, document, specWithTable(blankTable, blankAlignment));
});

// SLOW(>=2s): The live editor draws each query, then hands the next trigger to the reference picker.
test("insert: Escape and unmatched queries keep their text and leave the reference picker usable", async ({
  page,
}) => {
  const document = await spec.seed(paragraphs);
  await openDocument(page, document);
  await emptyLineAfter(page, before);
  const line = documentEditor(page).locator(":scope > p").nth(1);
  await page.keyboard.press("/");
  await expect(insertMenu(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(insertMenu(page)).toHaveCount(0);
  await expect(line).toHaveText("/");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("/");
  await expect(insertMenu(page)).toBeVisible();
  await page.keyboard.type("zz");
  await expect(insertMenu(page)).toHaveCount(0);
  await expect(line).toHaveText("/zz");
  await page.keyboard.type(" @");
  await expect(refPicker(page)).toBeVisible();
  await expect(insertMenu(page)).toHaveCount(0);
});

// SLOW(>=2s): A live editor draws a GFM table and two typed blocks before their menus are read.
test("insert: Table is offered in a callout but not in a cell or a requirement", async ({
  page,
}) => {
  const markdown = [
    markdownTable([["Header"], [""]], [plain]),
    ":::requirement{#r1}\nRequirement text.\n:::",
    ':::callout{#note kind="note"}\nCallout text.\n:::',
  ].join("\n\n");
  const document = await spec.seed(`${markdown}\n`);
  await openDocument(page, document);

  await expect(cell(page, 1, 0)).toHaveText("");
  await cell(page, 1, 0).click();
  await expectCaretIn(cell(page, 1, 0));
  await page.keyboard.press("/");
  await expect(item(insertMenu(page), "Image")).toBeVisible();
  await expect(item(insertMenu(page), "Table")).toHaveCount(0);
  await page.keyboard.press("Escape");

  await emptyLineAfter(page, "Requirement text.");
  await page.keyboard.press("/");
  await expect(item(insertMenu(page), "Image")).toBeVisible();
  await expect(item(insertMenu(page), "Table")).toHaveCount(0);
  await page.keyboard.press("Escape");

  await emptyLineAfter(page, "Callout text.");
  await page.keyboard.press("/");
  await expect(item(insertMenu(page), "Table")).toBeVisible();
});

// SLOW(>=2s): The row saves an empty line and waits for the closed issue to turn the editor read-only.
test("insert: the spec of a closed issue offers no menu", async ({ page }) => {
  const document = await spec.seed(paragraphs);
  await openDocument(page, document);
  await emptyLineAfter(page, before);
  await expectSaved(page, document, paragraphsWithEmptyLine);
  await expect(insertButton(page)).toBeVisible();
  const drawnDocument = page.locator(
    'article[aria-label="Document"][data-document-drawn="true"]'
  );
  const editorHost = drawnDocument.locator(":scope > .proof-editor");
  const editorBox = editorHost.locator(":scope > .milkdown");
  const domEditor = editorBox.locator(":scope > .ProseMirror");
  const domInsertButton = editorBox.locator(
    ':scope > .proof-editor-menu-trigger[aria-label="Insert"]'
  );
  await expect(drawnDocument).toHaveCount(1);
  await expect(editorHost).toHaveCount(1);
  await expect(editorBox).toHaveCount(1);
  await expect(domInsertButton).toHaveCount(1);
  await expect(insertButton(page).and(domInsertButton)).toBeVisible();
  await patchIssue(document.owner.issue, { status: "done" });
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  await expect(domEditor).toHaveCount(1);
  await expect(editor.and(domEditor)).toHaveCount(1);
  const blank = editor.locator(":scope > p").nth(1);
  await expect(blank).toHaveText("");
  const originalParagraph = await blank.evaluateHandle((paragraph) => ({
    paragraph,
    editor: paragraph.parentElement,
  }));
  await blank.click();
  await page.keyboard.press("/");
  await expect(insertButton(page)).toBeHidden();
  await expect(insertMenu(page)).toHaveCount(0);
  // Search hides the document from role queries, not from CSS layout.
  await expect(drawnDocument).toHaveCount(1);
  await expect(editorHost).toHaveCount(1);
  await expect(editorBox).toHaveCount(1);
  const currentEditor = editorBox.locator(":scope > .ProseMirror");
  await expect(currentEditor).toBeVisible();
  await expect(domInsertButton).toBeHidden();
  await expect(editorBox.locator(":scope > .proof-editor-menu")).toBeHidden();
  const currentBlank = currentEditor.locator(":scope > p").nth(1);
  expect(
    await currentBlank.evaluate(
      (paragraph, original) =>
        paragraph.isConnected &&
        paragraph === original.paragraph &&
        paragraph.parentElement === original.editor,
      originalParagraph
    )
  ).toBe(true);
  await expect(currentBlank).toHaveText("");
  await expectSaved(page, document, paragraphsWithEmptyLine);
});

// SLOW(>=2s): The row turns on the Preview setting and opens a document box in the other issue page.
test("insert: the new issue page's document box keeps a slash as text", async ({ page }) => {
  const document = await DOCUMENT_PAGES_WITHOUT_MENUS.newIssuePage(
    page,
    ":::requirement{#r1}\nRequirement text.\n:::\n"
  );
  await page.goto(document.path);
  await expectOpeningLanded(page);
  await focusRow(page, blockNodeId(document.slug, "r1"));
  await page.keyboard.press("Enter");
  const editor = documentEditor(page);
  await expect(editor).toBeVisible();
  await expect(editor).toBeFocused();
  await emptyLineAfter(page, "Requirement text.");
  await expect(editor.locator("p").last()).toHaveText("");
  await expect(insertButton(page)).toBeHidden();
  await page.keyboard.press("/");
  await expect(editor.locator("p").last()).toHaveText("/");
  await expect(insertMenu(page)).toHaveCount(0);
});

const rows = [
  ["First heading", "Second heading", "Third heading"],
  ["A one", "A two", "A three"],
  ["B one", "B two", "B three"],
  ["C one", "C two", "C three"],
];
const alignment = [plain, centered, plain];
const remove = <T>(values: readonly T[], index: number) => values.filter((_, at) => at !== index);
const add = <T>(values: readonly T[], index: number, value: T) => [
  ...values.slice(0, index),
  value,
  ...values.slice(index),
];

type Mark = { id: string; quote: string };

async function seedMarks(
  document: SeededDocument & { owner: { issue: string } },
  commentQuote: string,
  askQuote: string
): Promise<Mark[]> {
  // Issue-owned documents take conversation writes on their issue, not on the artifact route.
  const comment = await createComment(document.owner.issue, {
    anchor: { artifact: document.slug, quote: commentQuote },
    body: "A comment on this cell.",
  });
  const ask = await createAsk(document.owner.issue, {
    anchor: { artifact: document.slug, quote: askQuote },
    question: "Does this cell stay?",
  });
  if (!comment.anchor?.mark_id || !ask.anchor?.mark_id) {
    throw new Error("The comment and ask must both have an anchored mark");
  }
  return [
    { id: comment.anchor.mark_id, quote: commentQuote },
    { id: ask.anchor.mark_id, quote: askQuote },
  ];
}

async function expectMarks(page: Page, marks: readonly Mark[]) {
  await Promise.all(marks.map(({ id, quote }) => expectMark(page, id, quote)));
}

const pointerActions = [
  {
    name: "Add row above",
    grid: add(rows, 2, emptyCells(3)),
    alignment,
    caret: [2, 1],
    adds: "row",
  },
  {
    name: "Add row below",
    grid: add(rows, 3, emptyCells(3)),
    alignment,
    caret: [3, 1],
    adds: "row",
  },
  {
    name: "Add column left",
    grid: rows.map((row) => add(row, 1, "")),
    alignment: add(alignment, 1, plain),
    caret: [2, 1],
    adds: "column",
  },
  {
    name: "Add column right",
    grid: rows.map((row) => add(row, 2, "")),
    alignment: add(alignment, 2, plain),
    caret: [2, 2],
    adds: "column",
  },
  { name: "Delete row", grid: remove(rows, 2), alignment, caret: [2, 1], adds: null },
  {
    name: "Delete column",
    grid: rows.map((row) => remove(row, 1)),
    alignment: remove(alignment, 1),
    caret: [2, 1],
    adds: null,
  },
] as const;

// SLOW(>=2s): Two contexts observe all six actions, their saved versions, and each undo.
test("table menu: each pointer action keeps the block id, other cells and their marks, and undoes", async ({
  browser,
  page,
}) => {
  test.slow();
  const document = await spec.seed(specWithTable(rows, alignment));
  const marks = await seedMarks(document, "C one", "C three");
  await withDocumentPeer(browser, page, document, async (peer) => {
    const id = await tableId(document);
    const original = await savedDocument(page, document);
    expect(original).toBe(specWithTable(rows, alignment));
    await expectMarks(page, marks);
    for (const action of pointerActions) {
      await test.step(action.name, async () => {
        await placeCaret(page, "after", "B two");
        await pickTableItem(page, action.name);
        const [row, column] = action.caret;
        const target = cell(page, row, column);
        await expectCaretIn(target);
        if (action.adds === "row") {
          await expect(target).toHaveAttribute("data-proof-text-align", "center");
        }
        await Promise.all([expectGrid(page, action.grid), expectGrid(peer, action.grid)]);
        await expectSaved(page, document, specWithTable(action.grid, action.alignment));
        expect(await tableId(document)).toBe(id);
        await expectMarks(page, marks);
        if (action.adds !== null) {
          await page.keyboard.type("x");
          await expect(target).toHaveText("x");
          await undo(page);
          await expect(target).toHaveText("");
        }
        await undo(page);
        await Promise.all([expectGrid(page, rows), expectGrid(peer, rows)]);
        await expectSaved(page, document, original);
      });
    }

    await placeCaret(page, "after", "C one");
    await pickTableItem(page, "Delete column");
    await expect(table(page).getByText("C one", { exact: true })).toHaveCount(0);
    await expectSaved(
      page,
      document,
      specWithTable(
        rows.map((row) => remove(row, 0)),
        remove(alignment, 0)
      )
    );
    await undo(page);
    await expectMarks(page, marks);
    await expectSaved(page, document, original);
  });
});

// SLOW(>=2s): The editor makes two keyboard edits and persists the promoted header and guards.
test("table menu: keyboard add and delete, Escape, header promotion and minimum dimensions", async ({
  page,
}) => {
  const document = await spec.seed(specWithTable(rows, alignment));
  await openDocument(page, document);
  await placeCaret(page, "after", "B two");
  await tableChord(page);
  await expect(tableMenu(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(tableMenu(page)).toHaveCount(0);
  await expectCaretIn(cell(page, 2, 1));
  await page.keyboard.type("x");
  await expect(cell(page, 2, 1)).toHaveText("B twox");
  await undo(page);
  await expect(cell(page, 2, 1)).toHaveText("B two");
  await placeCaret(page, "after", "B two");

  await tableChord(page);
  await page.keyboard.press("ArrowDown");
  await expect(item(tableMenu(page), "Add row below")).toHaveAttribute("data-active", "");
  await page.keyboard.press("Enter");
  const added = add(rows, 3, emptyCells(3));
  await expectGrid(page, added);
  await expectCaretIn(cell(page, 3, 1));
  await expectSaved(page, document, specWithTable(added, alignment));

  await tableChord(page);
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowUp");
  await expect(item(tableMenu(page), "Delete row")).toHaveAttribute("data-active", "");
  await page.keyboard.press("Enter");
  await expectGrid(page, rows);
  await expectSaved(page, document, specWithTable(rows, alignment));

  await placeCaret(page, "after", "Second heading");
  const headerMenu = await openTableMenu(page);
  await expect(item(headerMenu, "Add row above")).toHaveCount(0);
  await item(headerMenu, "Delete row").click();
  await expectGrid(page, rows.slice(1));
  await expect(cell(page, 0, 1)).toHaveAttribute("data-proof-text-align", "center");
  await expectSaved(page, document, specWithTable(rows.slice(1), alignment));

  await placeCaret(page, "after", "B two");
  await pickTableItem(page, "Delete row");
  for (const text of ["A two", "C two"]) {
    await placeCaret(page, "after", text);
    await expect(item(await openTableMenu(page), "Delete row")).toHaveCount(0);
    await page.keyboard.press("Escape");
  }
  for (const text of ["C one", "C three"]) {
    await placeCaret(page, "after", text);
    await pickTableItem(page, "Delete column");
  }
  await expectGrid(page, [["A two"], ["C two"]]);
  const finalMenu = await openTableMenu(page);
  await expect(item(finalMenu, "Delete column")).toHaveCount(0);
  await expect(item(finalMenu, "Delete row")).toHaveCount(0);
  await expectSaved(page, document, specWithTable([["A two"], ["C two"]], [centered]));
});

// @phone: Touch and the narrower gutter can put a press on the button instead of the cell text.
// SLOW(>=2s): The live editor mounts a table before the row sends pointer input.
test("table menu: a tap and a drag that start on the first cell's text reach the cell, not the button @phone", async ({
  page,
}, testInfo) => {
  const grid = [
    ["First heading", "Second heading"],
    ["A one", "A two"],
    ["B one", "B two"],
  ];
  const document = await spec.seed(specWithTable(grid, [plain, plain]));
  await openDocument(page, document);
  const firstCell = cell(page, 1, 0);
  await placeCaret(page, "after", "A one");
  await expectCaretIn(firstCell);
  await expect(tableButton(page)).toBeVisible();
  const firstText = firstCell.locator("p");
  const lastCell = cell(page, 2, 1);
  await expect(firstText).toBeVisible();
  await expect(lastCell).toBeVisible();
  // The phone's fixed review-panel handle covers the bottom of the viewport.
  await table(page).evaluate((element) => element.scrollIntoView({ block: "center" }));
  // The paragraph was waited for above, so it has a box at the start of its text.
  const start = await firstText.boundingBox();
  // The destination cell was waited for above too, so it has a box at its centre.
  const end = await lastCell.boundingBox();
  if (!start || !end) throw new Error("the cells have no layout");
  const x = start.x + 5;
  const y = start.y + start.height / 2;
  if (testInfo.project.name === "iphone") {
    await page.touchscreen.tap(x, y);
    // The caret was at the end of the text; a tap at its start must move it within that text.
    await expect
      .poll(() =>
        firstText.evaluate((paragraph) => {
          const selection = paragraph.ownerDocument.getSelection();
          const anchor = selection?.anchorNode;
          return (
            selection?.isCollapsed === true &&
            anchor?.nodeType === Node.TEXT_NODE &&
            paragraph.contains(anchor) &&
            selection.anchorOffset < (anchor.textContent?.length ?? 0)
          );
        })
      )
      .toBe(true);
    await expect(tableMenu(page)).toHaveCount(0);
  }
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(end.x + end.width / 2, end.y + end.height / 2, { steps: 10 });
  await page.mouse.up();
  await expect(table(page).locator(".selectedCell")).toHaveCount(4);
  await expect(tableMenu(page)).toHaveCount(0);
});

// SLOW(>=2s): Touch places the caret and picks an add and a delete, each with a saved version.
test("table menu: taps add a row and delete it on a phone @phone @phone-only", async ({ page }) => {
  const document = await spec.seed(specWithTable(rows, alignment));
  await openDocument(page, document);
  await cell(page, 2, 1).locator("p").tap();
  await tableButton(page).tap();
  await item(tableMenu(page), "Add row below").tap();
  const added = add(rows, 3, emptyCells(3));
  await expectGrid(page, added);
  await expectCaretIn(cell(page, 3, 1));
  await expectSaved(page, document, specWithTable(added, alignment));
  await cell(page, 3, 1).locator("p").tap();
  await tableButton(page).tap();
  await item(tableMenu(page), "Delete row").tap();
  await expectGrid(page, rows);
  await expectSaved(page, document, specWithTable(rows, alignment));
});

// SLOW(>=2s): A closed issue renders a table but does not take the table shortcut.
test("table menu: a closed spec offers no table controls or keyboard menu", async ({ page }) => {
  const markdown = specWithTable(rows, alignment);
  const document = await DOCUMENT_PAGES_WITHOUT_MENUS.closedSpec(markdown);
  await page.goto(document.path);
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
  await cell(page, 2, 1).click();
  await tableChord(page);
  await expect(tableButton(page)).toBeHidden();
  await expect(tableMenu(page)).toHaveCount(0);
  await expectSaved(page, document, markdown);
});

// SLOW(>=2s): Two signed-in readers exchange a delete, another reader's word, and the undo.
test("table menu: Undo after another reader types restores the deleted row and both highlights", async ({
  browser,
  page,
}) => {
  const document = await spec.seed(specWithTable(rows, alignment));
  const marks = await seedMarks(document, "B one", "B three");
  await withDocumentPeer(browser, page, document, async (peer) => {
    await Promise.all([expectMarks(page, marks), expectMarks(peer, marks)]);
    await placeCaret(page, "after", "B two");
    await pickTableItem(page, "Delete row");
    await expectGrid(peer, remove(rows, 2));
    await placeCaret(peer, "before", after);
    await peer.keyboard.type("Peerword ");
    const readers = [page, peer];
    // The caret label can split this paragraph's DOM text, but is not part of what Bob typed.
    const wordLines = readers.map((reader) => documentEditor(reader).locator(":scope > p").last());
    await Promise.all([
      ...readers.map((reader) => expectGrid(reader, remove(rows, 2))),
      ...wordLines.map((line) => expect(line).toContainText("Peerword", withinFive)),
    ]);
    await undo(page);
    await Promise.all([
      ...readers.map((reader) => expectGrid(reader, rows)),
      ...wordLines.map((line) => expect(line).toContainText("Peerword", withinFive)),
      ...readers.map((reader) => expectMarks(reader, marks)),
    ]);
    await expectSaved(
      page,
      document,
      specWithTable(rows, alignment).replace(after, `Peerword ${after}`)
    );
  });
});

async function whileBothOffline(page: Page, peer: Page, edit: () => Promise<void>) {
  // Chromium's offline switch does not close all existing WebSockets. Hold new document
  // sockets and close the old ones, so neither edit can reach the server before reconnecting.
  const contexts = [page.context(), peer.context()];
  const transports = await Promise.all([documentTransport(page), documentTransport(peer)]);
  await Promise.all([page.reload(), peer.reload()]);
  await Promise.all(
    [page, peer].map((reader) => expect(connectedDot(reader)).toHaveText("connected"))
  );
  for (const transport of transports) transport.hold();
  await Promise.all(contexts.map((context) => context.setOffline(true)));
  await Promise.all(transports.map((transport) => transport.sever()));
  try {
    await edit();
  } finally {
    await Promise.all(contexts.map((context) => context.setOffline(false)));
    await Promise.all(transports.map((transport) => transport.release()));
  }
}

const twoColumns = rows.map((row) => row.slice(0, 2));
const twoAlignments = alignment.slice(0, 2);
const twoBodies = twoColumns.slice(0, 3);

// SLOW(>=2s): Two offline edits reconnect, repair the table, and save a word from each reader.
test("two readers: deleting each remaining body row keeps a table that still saves", async ({
  browser,
  page,
}) => {
  const document = await spec.seed(specWithTable(twoBodies, twoAlignments));
  await withDocumentPeer(browser, page, document, async (peer) => {
    await whileBothOffline(page, peer, async () => {
      await placeCaret(page, "after", "A one");
      await pickTableItem(page, "Delete row");
      await expectGrid(page, remove(twoBodies, 1));
      await placeCaret(peer, "after", "B one");
      await pickTableItem(peer, "Delete row");
      await expectGrid(peer, remove(twoBodies, 2));
    });
    // Each reader then holds the other's deletion, so no repair can run any more.
    await expect(async () => {
      for (const grid of await Promise.all([tableGrid(page), tableGrid(peer)])) {
        expect(grid.length).toBeGreaterThan(1);
        expect(grid).toEqual([twoBodies[0], ...grid.slice(1).map(() => emptyCells(2))]);
      }
    }).toPass(withinFive);
    // Both readers can repair at once and show only their own empty row for a moment, so equal
    // grids are not yet the end state. Yjs delivers each reader's updates in order, so a word
    // typed after a repair reaches the other reader after that repair.
    await placeCaret(peer, "before", after);
    await peer.keyboard.type("Peerword ");
    await expect(documentEditor(page)).toContainText("Peerword", withinFive);
    await placeCaret(page, "before", after);
    await page.keyboard.type("Savedword ");
    await expect(documentEditor(peer)).toContainText("Savedword", withinFive);
    const [local, remote] = await Promise.all([tableGrid(page), tableGrid(peer)]);
    expect(remote).toEqual(local);
    const repaired = [twoBodies[0], ...local.slice(1).map(() => emptyCells(2))];
    expect(local.length).toBeGreaterThan(1);
    expect(local).toEqual(repaired);
    await Promise.all([expectGrid(page, repaired), expectGrid(peer, repaired)]);
    await expectSaved(
      page,
      document,
      specWithTable(repaired, twoAlignments).replace(after, `Peerword Savedword ${after}`)
    );
  });
});

// SLOW(>=2s): Two offline readers reconnect after a delete and typing in the remaining column.
test("two readers: deleting a column keeps the other reader's typing in the surviving column", async ({
  browser,
  page,
}) => {
  const document = await spec.seed(specWithTable(twoBodies, twoAlignments));
  await withDocumentPeer(browser, page, document, async (peer) => {
    await whileBothOffline(page, peer, async () => {
      await placeCaret(page, "after", "A one");
      await pickTableItem(page, "Delete column");
      await expectGrid(
        page,
        twoBodies.map((row) => remove(row, 0))
      );
      await placeCaret(peer, "after", "A two");
      await peer.keyboard.type(" kept");
      await expect(cell(peer, 1, 1)).toHaveText("A two kept");
    });
    const kept = [["Second heading"], ["A two kept"], ["B two"]];
    await Promise.all([expectGrid(page, kept), expectGrid(peer, kept)]);
    await expectSaved(page, document, specWithTable(kept, [centered]));
  });
});

// SLOW(>=2s): Both readers reconnect after promotion and typing; the version and marks are read back.
test("two readers: promoting a header keeps its marks and typing in the next row", async ({
  browser,
  page,
}) => {
  const document = await spec.seed(specWithTable(twoColumns, twoAlignments));
  const marks = await seedMarks(document, "A one", "A two");
  await withDocumentPeer(browser, page, document, async (peer) => {
    await whileBothOffline(page, peer, async () => {
      await Promise.all([expectMarks(page, marks), expectMarks(peer, marks)]);
      await placeCaret(page, "after", "First heading");
      await pickTableItem(page, "Delete row");
      await expectGrid(page, twoColumns.slice(1));
      await placeCaret(peer, "after", "B one");
      await peer.keyboard.type(" kept");
      await expect(cell(peer, 2, 0)).toHaveText("B one kept");
    });
    const promoted = [twoColumns[1], ["B one kept", "B two"], twoColumns[3]];
    await Promise.all([expectGrid(page, promoted), expectGrid(peer, promoted)]);
    // Move the readers' caret labels out of the marked header before reading its highlights.
    await Promise.all([page, peer].map((reader) => placeCaret(reader, "after", after)));
    for (const reader of [page, peer]) {
      await expect(cell(reader, 0, 1)).toHaveAttribute("data-proof-text-align", "center");
      await expectMarks(reader, marks);
      for (const { id, quote } of marks) {
        await expect(table(reader).locator(`th [data-id="${id}"]`)).toHaveText(quote);
      }
    }
    await expectSaved(page, document, specWithTable(promoted, twoAlignments));
  });
});

// SLOW(>=2s): A production-sized document is loaded and four saved table edits are read back.
// Verification's k-real-table run reads version 1 of a recorded production document into
// REAL_TABLE_MD; without it this row is skipped.
test("real table: a new fifth column and eighth body row leave the other Markdown bytes alone", async ({
  page,
}) => {
  test.slow();
  const fixture = process.env.REAL_TABLE_MD;
  if (fixture === undefined) {
    test.skip(true, "Set REAL_TABLE_MD to the recorded production Markdown");
    return;
  }
  const document = await spec.seed(await readFile(fixture, "utf8"));
  await openDocument(page, document);
  await expect(table(page)).toHaveCount(1);
  await expect(table(page).locator("th")).toHaveCount(10);
  const original = await savedDocument(page, document);
  const lines = original.split("\n");
  const tableLines = lines.flatMap((line, index) => (line.startsWith("| ") ? [index] : []));
  expect(tableLines.length).toBeGreaterThanOrEqual(9);
  const parsed = tableLines.map((index) => lines[index].slice(2, -2).split(" | "));
  for (const row of parsed) expect(row).toHaveLength(10);

  await cell(page, 0, 3).click();
  await pickTableItem(page, "Add column right");
  await expectCaretIn(cell(page, 0, 4));
  await expect(table(page).locator("th")).toHaveCount(11);
  const withColumn = [...lines];
  for (const [row, index] of tableLines.entries()) {
    withColumn[index] = pipeRow(add(parsed[row], 4, row === 1 ? plain : ""));
  }
  await expectSaved(page, document, withColumn.join("\n"));
  await pickTableItem(page, "Delete column");
  await expectSaved(page, document, original);

  await cell(page, 7, 0).click();
  await pickTableItem(page, "Add row below");
  await expectCaretIn(cell(page, 8, 0));
  await expectSaved(
    page,
    document,
    add(lines, tableLines[8] + 1, pipeRow(emptyCells(10))).join("\n")
  );
  await pickTableItem(page, "Delete row");
  await expectSaved(page, document, original);
});
