/** @stack real the priority's description editor loads the description the server stores, and the
 *  server stores what a paste writes back and keeps each version in the priority's history */
import { SAVE_AFTER_MS } from "../web/src/features/priorities/InPlaceField";
import { createPriority, getPriorityHistory, listPriorities } from "./api";
import { engineTables } from "./read-back";
import { spendPageClock } from "./round-trips";
import { expect, type Locator, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";
import { asUser } from "./users";

const T3 = "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n";

const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

function cellsPerRow(editor: Locator): Promise<number[]> {
  return editor
    .locator("tr")
    .evaluateAll((rows) => rows.map((row) => row.querySelectorAll("th, td").length));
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

// SLOW(>=2s): one open of a priority's page, a mouse drag and Ctrl+C, the editor's save wait spent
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
    await page.clock.install();
    const traffic = watchApiRequests(page);
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect
      .poll(
        () => cellsPerRow(editor),
        "the editor does not draw T3's short row unrepaired, then the second table"
      )
      .toEqual([2, 2, 1, 2, 2, 2, 2, 2]);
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
    await spendPageClock(
      page,
      SAVE_AFTER_MS,
      () => traffic.quietFor(0),
      true,
      "a request the page sent in the save wait never ended"
    );
    expect(
      { description: await storedDescription(), versions: await descriptionVersions() },
      "the drag or the copy, neither of them an edit, wrote a version of the description"
    ).toEqual({ description: stored, versions });

    await editor.locator("td").filter({ hasText: /^1$/ }).click();
    await expect(
      editor.locator(".selectedCell"),
      "the editor kept the drag's cell selection after the click on 1"
    ).toHaveCount(0);
    await page.keyboard.press("ControlOrMeta+V");
    await expect(page.locator("body")).toHaveAttribute("data-pastes", "1");
    await editor.blur();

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
