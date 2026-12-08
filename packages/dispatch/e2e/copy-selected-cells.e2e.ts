/** @stack real the priority's description editor loads the description the server stores, and the
 *  server stores what a paste writes back and keeps each version in the priority's history */
import { createPriority, getPriorityHistory, listPriorities } from "./api";
import { engineTables } from "./read-back";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// A copy of a cell selection in a table that the editor holds with a short row carries the cells
// it selects alone, as the same copy from the same table repaired does, so a paste writes no cell
// that the reader did not select (dispatch://LINUX-2763, R10, check `c-copy-selected`, steps 2
// and 3). prosemirror-tables' `TableMap` holds the slot after a short row's last cell as `0`, the
// offset of the table's first row, and its copy read that `0` as the whole header row; the
// repository's patch reads it as an empty cell of its row's type, as `fixTables` fills it
// (`patches/prosemirror-tables@1.8.5.patch`, `CellSelection.content`).
// `packages/proof-editor/tests/copy-selected-cells.test.ts` makes the same copy and its pastes in
// the real editor without a browser.

// Go's parse pads a short row, so no stored document and no corpus file can hold the table below;
// a priority's description editor loads its text with `setMarkdown`, which keeps the row as
// written, unrepaired until a first edit of the table.

/** T3: the short row `| x |` stands between two full body rows, so a drag from `b` to `d` spans
 *  its missing slot while selecting no header cell at all: any `h1` or `h2` the copy carries is a
 *  cell the drag did not select. */
const T3 = "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n";

/** The table after T3, whose cell `1` the paste lands in. */
const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

/** The number of cells `editor` draws in each row of its tables. */
function cellsPerRow(editor: Locator): Promise<number[]> {
  return editor
    .locator("tr")
    .evaluateAll((rows) => rows.map((row) => row.querySelectorAll("th, td").length));
}

/** Drags the mouse, in steps, from the middle of the cell of `editor` holding `from` to the middle
 *  of the cell holding `to`, as a reader drags across a table. */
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

// SLOW(>=2s): one open of a priority's page, a mouse drag and Ctrl+C, a 1 s absence window in which
// the drag and the copy must write nothing, a click and Ctrl+V, and the poll of the stored
// description until the server holds the pasted table.
test("a copy of b to d across the short row of a table in a priority's description, pasted into 1 of the table after it, writes b, an empty cell and d there and no other cell, and the drag and the copy write no version", async ({
  browser,
}) => {
  const priority = await createPriority({
    description: `${T3}\n${SECOND_TABLE}`,
    owner: "alice",
    title: "Copy across a short row",
  });
  const storedDescription = async () =>
    (await listPriorities()).priorities?.find((row) => row.id === priority.id)?.description;
  const descriptionVersions = async () =>
    (await getPriorityHistory(priority.id)).filter((act) => act.field === "description").length;
  const stored = await storedDescription();
  const versions = await descriptionVersions();

  const context = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect
      .poll(
        () => cellsPerRow(editor),
        "the editor does not draw T3's short row unrepaired, then the second table"
      )
      .toEqual([2, 2, 1, 2, 2, 2, 2, 2]);
    // Counts the copy and paste events the key presses deliver to the editor, kept on the body
    // where the editor does not read them, so a press that delivers none fails here, not as a
    // clipboard that holds nothing.
    await editor.evaluate((root) => {
      document.body.dataset.copies = "0";
      document.body.dataset.pastes = "0";
      root.addEventListener("copy", () => {
        document.body.dataset.copies = String(Number(document.body.dataset.copies) + 1);
      });
      root.addEventListener("paste", () => {
        document.body.dataset.pastes = String(Number(document.body.dataset.pastes) + 1);
      });
    });

    await dragAcrossCells(page, editor, "b", "d");
    await expect(
      editor.locator(".selectedCell"),
      "the drag selected other cells than b and d"
    ).toHaveCount(2);
    await page.keyboard.press("ControlOrMeta+C");
    await expect(page.locator("body")).toHaveAttribute("data-copies", "1");
    // An absence window, in which the drag and the copy must write nothing: the editor writes
    // the description 500 ms after its last change (`SAVE_AFTER_MS`), so a version either of them
    // wrote would reach the server inside this second.
    await page.waitForTimeout(1_000);
    expect(
      { description: await storedDescription(), versions: await descriptionVersions() },
      "the drag or the copy, neither of them an edit, wrote a version of the description"
    ).toEqual({ description: stored, versions });

    await editor.locator("td").filter({ hasText: /^1$/ }).click();
    // ProseMirror reads the click's selection from the DOM after `click()` returns, and a paste
    // before then lands on the drag's cell selection in T3 rather than in 1. The drag's two cells
    // lose `.selectedCell` once the editor holds the click's selection, so the paste waits for it.
    await expect(
      editor.locator(".selectedCell"),
      "the editor kept the drag's cell selection after the click on 1"
    ).toHaveCount(0);
    await page.keyboard.press("ControlOrMeta+V");
    await expect(page.locator("body")).toHaveAttribute("data-pastes", "1");
    await editor.blur();

    // T3 keeps every cell's text, its short row written with the empty cell the editor's writer
    // pads it with to the table's width. The second table's first column holds `b`, an empty cell
    // and `d` in the rows that held `1`, `3` and `5`, its second column still holds `2`, `4` and
    // `6`, and no cell of it holds `h1` or `h2`.
    await expect
      .poll(async () => engineTables((await storedDescription()) ?? ""))
      .toEqual([
        [
          ["h1", "h2"],
          ["a", "b"],
          ["x", ""],
          ["c", "d"],
        ],
        [
          ["p", "q"],
          ["b", "2"],
          ["", "4"],
          ["d", "6"],
        ],
      ]);
  } finally {
    await context.close();
  }
});
