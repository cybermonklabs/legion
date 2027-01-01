/** @stack real a priority's description editor and a spec's live document, against a local
 *  Dispatch and PostgreSQL */
import { readFileSync } from "node:fs";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createIssue,
  createPriority,
  createProject,
  getArtifactText,
  getArtifactVersion,
  latestVersion,
  listPriorities,
  quiesceDocuments,
} from "./api";
import {
  cursorLabel,
  deleteEditorText,
  documentEditor,
  openSpec,
  placeCaret,
  placeCaretIn,
} from "./editor";
import { selectionInEditor } from "./list-items";
import { engineTables, goReadBack } from "./read-back";
import { expect, type Locator, type Page, test } from "./test";
import { shownParagraphs } from "./unread-caret";
import { asUser } from "./users";

const SHORT = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/table-short-row-then-full-table.md",
    import.meta.url
  ),
  "utf8"
);
const REPAIRED = fixture("table-padded-row-then-full-table").markdown;
const FULL_ROWS = [
  ["p", "q"],
  ["1", "2"],
  ["3", "4"],
  ["5", "6"],
];

function cellsPerRow(editor: Locator): Promise<number[]> {
  return editor
    .locator("tr")
    .evaluateAll((rows) => rows.map((row) => row.querySelectorAll("th, td").length));
}

function drawnTables(editor: Locator): Promise<string[][][]> {
  return editor
    .locator("table")
    .evaluateAll((tables) =>
      tables.map((table) =>
        Array.from(table.querySelectorAll("tr"), (row) =>
          Array.from(row.querySelectorAll("th, td"), (cell) => cell.textContent ?? "")
        )
      )
    );
}

async function storedDescription(id: string): Promise<string> {
  return (await listPriorities()).find((row) => row.id === id)?.description ?? "";
}

function clipboardOf(page: Page) {
  return page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (item === undefined) throw new Error("the clipboard holds nothing");
    const bytes: Record<string, string> = {};
    for (const type of item.types) bytes[type] = await (await item.getType(type)).text();
    const html = new DOMParser().parseFromString(bytes["text/html"] ?? "", "text/html");
    const cells = Array.from(html.querySelectorAll("th, td"), (cell) => cell.textContent);
    return { bytes, cells };
  });
}

async function dragAcrossCells(page: Page, editor: Locator, from: string, to: string) {
  const middle = async (text: string) => {
    const cell = editor.locator("th, td").filter({ hasText: new RegExp(`^${text}$`) });
    await expect(cell, `the editor draws no one cell holding ${text}`).toHaveCount(1);
    await expect(cell, `the cell holding ${text} is not drawn`).toBeVisible();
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

for (const { first, name, target } of [
  {
    first: [
      ["h1", "h2", "h3"],
      ["1", "2", "c"],
      ["3", "4", ""],
      ["5", "6", "f"],
    ],
    name: "a full row",
    target: "a",
  },
  {
    first: [
      ["h1", "h2", "h3"],
      ["a", "b", "c"],
      ["1", "2", ""],
      ["3", "4", "f"],
      ["5", "6", ""],
    ],
    name: "the short row",
    target: "x",
  },
]) {
  // SLOW(>=2s): two priority pages, a drag and a copy, a paste on each page, a poll of each stored
  test(`six copied cells pasted with the caret in ${name} of a description's table with a short row land where the same paste puts them in the repaired table`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const [unrepaired, repaired] = await Promise.all([
      createPriority({
        description: SHORT,
        owner: "alice",
        title: `Short row paste in ${name}`,
      }),
      createPriority({
        description: REPAIRED,
        owner: "alice",
        title: `Repaired table paste in ${name}`,
      }),
    ]);
    const written = [first, FULL_ROWS];
    const context = await asUser(browser, "alice", {
      permissions: ["clipboard-read", "clipboard-write"],
    });
    try {
      const page = await context.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });

      await page.goto(`/priorities/${unrepaired.id}`);
      await expect
        .poll(() => cellsPerRow(editor), "the editor does not draw the short row unrepaired")
        .toEqual([3, 3, 1, 3, 2, 2, 2, 2]);
      await dragAcrossCells(page, editor, "1", "6");
      await expect(editor.locator(".selectedCell"), "the drag selected other cells").toHaveCount(6);
      await page.keyboard.press("ControlOrMeta+C");
      const copied = await clipboardOf(page);
      expect(copied.cells, "the copy holds other cells").toEqual(["1", "2", "3", "4", "5", "6"]);
      await placeCaretIn(editor, "after", target);
      await expect(editor.locator(".selectedCell"), "a cell is still selected").toHaveCount(0);
      await expect
        .poll(() => cellsPerRow(editor), "the copy or the caret repaired the short row")
        .toEqual([3, 3, 1, 3, 2, 2, 2, 2]);
      await page.keyboard.press("ControlOrMeta+V");
      await expect
        .poll(async () => ({ errors, tables: await drawnTables(editor) }), "the short-row paste")
        .toEqual({ errors: [], tables: written });
      await expect
        .poll(async () => engineTables(await storedDescription(unrepaired.id)))
        .toEqual(written);

      await page.goto(`/priorities/${repaired.id}`);
      await expect
        .poll(() => cellsPerRow(editor), "the editor does not draw the repaired table")
        .toEqual([3, 3, 3, 3, 2, 2, 2, 2]);
      await placeCaretIn(editor, "after", target);
      expect(await clipboardOf(page), "the clipboard changed since the copy").toEqual(copied);
      await page.keyboard.press("ControlOrMeta+V");
      await expect
        .poll(async () => ({ errors, tables: await drawnTables(editor) }), "the repaired paste")
        .toEqual({ errors: [], tables: written });
      await expect
        .poll(async () => engineTables(await storedDescription(repaired.id)))
        .toEqual(written);
      expect(errors, "the page threw after the pastes").toEqual([]);

      const shortMarkdown = await storedDescription(unrepaired.id);
      expect(await storedDescription(repaired.id), "the two pastes stored different bytes").toEqual(
        shortMarkdown
      );
      expect(engineTables(await goReadBack(shortMarkdown)), "Go reads other tables").toEqual(
        written
      );
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): opens one spec on two writers' pages, types a word on one, waits for the other to
test("one shared Undo of a word typed inside a paragraph takes it out on both pages and puts the caret back where the typing started", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture("paragraphs").markdown,
    title: "Typing Undo caret",
  });
  const aliceContext = await asUser(browser, "alice");
  try {
    const bobContext = await asUser(browser, "bob");
    try {
      const alice = await aliceContext.newPage();
      const bob = await bobContext.newPage();
      await Promise.all([
        openSpec(alice, issue.key, "Second paragraph."),
        openSpec(bob, issue.key, "Second paragraph."),
      ]);
      await placeCaret(bob, "after", "Continues here.");
      await expect(cursorLabel(alice, "bob"), "alice does not see bob's caret").toBeVisible();

      const editor = documentEditor(alice);
      await placeCaret(alice, "after", "Second pa");
      const started = { anchor: ["Second paragraph.", 9], focus: ["Second paragraph.", 9] };
      await expect.poll(() => selectionInEditor(editor)).toEqual(started);
      await alice.keyboard.type("Xyz");
      await expect
        .poll(() => selectionInEditor(editor), "the word was not typed at the caret")
        .toEqual({ anchor: ["Second paXyzragraph.", 12], focus: ["Second paXyzragraph.", 12] });
      await expect(documentEditor(bob), "bob sees no typed word").toContainText("Second paXyz");
      await expect(cursorLabel(bob, "alice"), "bob does not see alice's caret").toBeVisible();

      await alice.keyboard.press("ControlOrMeta+z");
      await expect(documentEditor(bob), "bob's page kept the word").not.toContainText("Xyz");
      await expect(editor, "the Undo left the word on alice's page").not.toContainText("Xyz");
      await expect
        .poll(() => selectionInEditor(editor), "the Undo put the caret elsewhere")
        .toEqual(started);
    } finally {
      await bobContext.close();
    }
  } finally {
    await aliceContext.close();
  }
});

const NEXT_UNDO_STEP_MS = 600;

// SLOW(>=2s): two readers are two browser contexts, which load the document three times, and two edits wait until the editor joins them to no earlier Undo step.
test("a line that is written, cut, dropped and brought back by Undo reads the same on both pages, on the server and in the stored version, also loaded again", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "First.\n\nSecond line.\n",
    title: "Undo of a line brought back",
  });
  const id = issue.primary_artifact_id;
  const aliceContext = await asUser(browser, "alice");
  try {
    const bobContext = await asUser(browser, "bob");
    try {
      const alice = await aliceContext.newPage();
      const bob = await bobContext.newPage();
      await Promise.all([
        openSpec(alice, issue.key, "Second line."),
        openSpec(bob, issue.key, "Second line."),
      ]);
      const undo = () => alice.keyboard.press("ControlOrMeta+z");
      const typeAt = async (edge: "after" | "before", quote: string) => {
        await placeCaret(alice, edge, quote);
        await alice.keyboard.type("abc");
      };
      const dropLine = async () => {
        for (const key of ["End", "Shift+Home", "Shift+ArrowLeft", "Backspace"]) {
          await alice.keyboard.press(key);
        }
      };
      const asOwnUndoStep = async (act: () => Promise<void>) => {
        await alice.waitForTimeout(NEXT_UNDO_STEP_MS);
        await act();
      };
      const reads = async (act: () => Promise<void>, ...lines: string[]) => {
        await act();
        await expect.poll(() => shownParagraphs(alice), "alice's page").toEqual(lines);
        await expect.poll(() => shownParagraphs(bob), "bob's page").toEqual(lines);
      };
      const paragraphsOf = (markdown: string) => markdown.trimEnd().split("\n\n");
      const storedVersion = async () =>
        paragraphsOf((await getArtifactVersion(id, await latestVersion(id))).markdown);

      await reads(() => typeAt("after", "Secon"), "First.", "Seconabcd line.");
      await reads(undo, "First.", "Second line.");
      await reads(() => deleteEditorText(alice, "nd line."), "First.", "Seco");
      await reads(undo, "First.", "Second line.");
      await reads(() => deleteEditorText(alice, "Se"), "First.", "cond line.");
      await reads(() => asOwnUndoStep(() => typeAt("before", "line.")), "First.", "cond abcline.");
      await reads(() => asOwnUndoStep(dropLine), "First.");
      await expect.poll(storedVersion, "the stored version without the line").toEqual(["First."]);
      await reads(undo, "First.", "cond abcline.");

      const everywhere = async () => ({
        "alice's page": await shownParagraphs(alice),
        "bob's page": await shownParagraphs(bob),
        "the server's document": paragraphsOf((await getArtifactText(id)).markdown),
        "the stored version": await storedVersion(),
      });
      const right = ["First.", "cond abcline."];
      const same = {
        "alice's page": right,
        "bob's page": right,
        "the server's document": right,
        "the stored version": right,
      };
      const loadAgain = () =>
        Promise.all([alice, bob].map((page) => openSpec(page, issue.key, "First.")));
      await expect.poll(everywhere, "after the Undo").toEqual(same);
      await loadAgain();
      await expect.poll(everywhere, "after both pages were loaded again").toEqual(same);
      await quiesceDocuments();
      await loadAgain();
      await expect.poll(everywhere, "after the room was closed and loaded again").toEqual(same);
    } finally {
      await bobContext.close();
    }
  } finally {
    await aliceContext.close();
  }
});
