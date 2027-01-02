/** @stack real one press on the words of a row opens them where the press landed: the caret stands
 *  before the pressed letter also where the row draws Markdown, nothing on the page moves, and a
 *  press that selects words, one with Shift held, and one on another person's post open nothing */

import { expect, type Locator, type Page, test } from "./test";
import { ask, comment, newIssue, readyThePhone, rowOf } from "./tree-keyboard";
import { topOf } from "./tree-words-place";

test.use({ conversation: "rule" });
test.beforeEach(readyThePhone);

const LINES = [
  "Read **the whole** lease first, then [the guide](https://example.com/guide) and answer.",
  "- One reader at a time.\n- A reader gives its lease back.",
];
const WRITTEN = LINES.join("\n\n");

interface Point {
  readonly x: number;
  readonly y: number;
}

function before(row: Locator, words: string, letter: number): Promise<Point> {
  return row.locator("[data-tree-words]").evaluate(
    (root, { letter, words }) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const at = node.textContent?.indexOf(words) ?? -1;
        if (at < 0) continue;
        const range = document.createRange();
        range.setStart(node, at + letter);
        range.setEnd(node, at + letter + 1);
        const box = range.getBoundingClientRect();
        return { x: box.left + 1, y: box.top + box.height / 2 };
      }
      throw new Error(`the row draws no text that holds ${words}`);
    },
    { letter, words }
  );
}

async function readable(page: Page, key: string, rows: readonly string[]): Promise<void> {
  await page.goto(`/issues/${key}/conversation`);
  for (const row of rows) await expect(rowOf(page, row)).toBeVisible();
  await expect(page.locator("[data-tree-words] .dispatch-markdown")).toHaveCount(rows.length);
}

for (const { height, touch, width } of [
  { height: 900, touch: false, width: 1440 },
  { height: 664, touch: true, width: 390 },
]) {
  test.describe(`${touch ? "with a finger" : "with a mouse"} at ${width} px`, () => {
    test.use({ hasTouch: touch, viewport: { height, width } });

    // SLOW(>=2s): one page load; five presses in one row, each typed into, then a reload.
    test("tree-press-place: one press on a letter of the reader's own post puts the caret before it, in plain, bold and list words; no row moves, and what is typed there is stored there", async ({
      page,
    }) => {
      const key = await newIssue("A caret where the press lands");
      const own = `comment/${await comment(key, `dispatch://${key}`, WRITTEN)}`;
      const other = `comment/${await comment(key, `dispatch://${key}`, "A post below it.", "bob")}`;
      await readable(page, key, [own, other]);
      const row = rowOf(page, own);
      const field = row.locator("[data-tree-editor]");
      const top = await topOf(row);
      const below = await topOf(rowOf(page, other));
      const press = ({ x, y }: Point) =>
        touch ? page.touchscreen.tap(x, y) : page.mouse.click(x, y);

      for (const [words, letter] of [
        ["Read ", 0],
        ["whole", 2],
        ["lease first", 3],
        ["and answer", 4],
        ["gives its lease", 6],
      ] as const) {
        await press(await before(row, words, letter));
        await expect(field, `the press on ${words} opens the words`).toBeFocused();
        await expect(field).toHaveValue(WRITTEN);
        const place = WRITTEN.indexOf(words) + letter;
        expect(
          await field.evaluate((box: HTMLTextAreaElement) => [
            box.selectionStart,
            box.selectionEnd,
          ]),
          `the caret stands at the pressed letter of ${words}`
        ).toEqual([place, place]);
        expect(await topOf(row), "the press moved the row").toBe(top);
        await page.keyboard.press("Escape");
        await expect(field).toHaveCount(0);
        expect(await topOf(rowOf(page, other)), "the row below came back to its place").toBe(below);
      }

      await press(await before(row, "lease first", 0));
      const saved = page.waitForResponse(
        (response) =>
          response.request().method() === "PATCH" &&
          new URL(response.url()).pathname.endsWith(`/${own.replace("comment/", "comments/")}`)
      );
      await page.keyboard.type("signed ");
      await page.keyboard.press("Escape");
      expect((await saved).ok(), "the server stored the words").toBe(true);
      await page.reload();
      await expect(rowOf(page, own)).toContainText("Read the whole signed lease first");
    });
  });
}

// SLOW(>=2s): one page load; five presses that open nothing and one that saves the open row.
test("tree-press-takes-the-row: a press with Shift held, one that selects words, one beside the words and one on another person's post or an agent's question open no field; a press on another own post saves the open one", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("Presses that only take the row");
  const first = await comment(key, `dispatch://${key}`, "A first thought of mine.");
  const second = await comment(key, `dispatch://${key}`, "A second thought of mine.");
  const theirs = await comment(key, `dispatch://${key}`, "A thought of somebody else.", "bob");
  const question = await ask(key, `dispatch://${key}`);
  await readable(page, key, [
    `comment/${first}`,
    `comment/${second}`,
    `comment/${theirs}`,
    `ask/${question}`,
  ]);
  const row = rowOf(page, `comment/${first}`);
  const field = page.locator("[data-tree-editor]");
  const start = await before(row, "first thought", 0);

  await page.keyboard.down("Shift");
  await page.mouse.click(start.x, start.y);
  await page.keyboard.up("Shift");
  await expect(row).toHaveAttribute("aria-selected", "true");
  await expect(field, "a press with Shift held").toHaveCount(0);
  await page.evaluate(() => window.getSelection()?.removeAllRanges());

  const end = await before(row, "thought of mine", 7);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x, end.y, { steps: 4 });
  await page.mouse.up();
  expect(await page.evaluate(() => String(window.getSelection()))).toContain("first");
  await expect(field, "a press that selects words").toHaveCount(0);
  await page.evaluate(() => window.getSelection()?.removeAllRanges());

  for (const [id, words] of [
    [`comment/${theirs}`, "somebody else"],
    [`ask/${question}`, "do we meet"],
  ] as const) {
    const at = await before(rowOf(page, id), words, 2);
    await page.mouse.click(at.x, at.y);
    await expect(rowOf(page, id)).toHaveAttribute("aria-selected", "true");
    await expect(field, `a press on ${words}`).toHaveCount(0);
  }

  await page.mouse.click(start.x, start.y);
  await expect(row.locator("[data-tree-editor]")).toBeFocused();
  await page.keyboard.type("very ");
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname.endsWith(`/comments/${first}`)
  );
  const other = await before(rowOf(page, `comment/${second}`), "second thought", 3);
  await page.mouse.click(other.x, other.y);
  await expect(rowOf(page, `comment/${second}`).locator("[data-tree-editor]")).toBeFocused();
  expect((await saved).ok(), "the press on the second post saved the first").toBe(true);
  await expect(row).toContainText("A very first thought of mine.");
});
