/** @stack real one press on the words of a row opens them where the press landed: the caret stands
 *  before the pressed letter also where the row draws Markdown, the pressed row stays, and a press
 *  beside or below the words, one that selects words, one with Shift held, and one on another
 *  person's post open nothing; a finger's press a few px off the words still opens them */

import { expect, type Locator, type Page, test } from "./test";
import { ask, comment, newIssue, readyThePhone, rowOf } from "./tree-keyboard";
import { beforeLetter, type Point, topOf } from "./tree-words-place";

test.use({ conversation: "rule" });
test.beforeEach(readyThePhone);

function wordsOf(page: Page, id: string): Locator {
  return rowOf(page, id).locator("[data-tree-words]");
}

function textLines(words: Locator): Promise<DOMRect[]> {
  return words.evaluate((root) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    const lines: DOMRect[] = [];
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      range.selectNodeContents(node);
      for (const box of range.getClientRects()) lines.push(box.toJSON() as DOMRect);
    }
    return lines;
  });
}

const LINES = [
  "Read **the whole** lease first, then [the guide](https://example.com/guide) and answer.",
  "- One reader at a time.\n- A reader gives its lease back.",
];
const WRITTEN = LINES.join("\n\n");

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
        await press(await beforeLetter(wordsOf(page, own), words, letter));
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

      await press(await beforeLetter(wordsOf(page, own), "lease first", 0));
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

    // SLOW(>=2s): one page load; presses in the blank parts of two posts, then on their words.
    test("tree-press-beside: a press in the blank part of the line right of the last word, or below the words, only takes the row; one between two words or on the space at a wrap opens them, and a plain post's open words push nothing down", async ({
      page,
    }) => {
      const key = await newIssue("Blank parts beside the words");
      const at = `dispatch://${key}`;
      const plain = `comment/${await comment(key, at, "The whole line.")}`;
      const short = `comment/${await comment(key, at, "A first paragraph, the longer one of the two.\n\nShort.")}`;
      const long = `comment/${await comment(key, at, "A reader gives its lease back when it is done. ".repeat(8).trim())}`;
      await readable(page, key, [plain, short, long]);
      const field = page.locator("[data-tree-editor]");
      const press = ({ x, y }: Point) =>
        touch ? page.touchscreen.tap(x, y) : page.mouse.click(x, y);
      const takesTheRow = async (id: string, point: Point, where: string) => {
        const box = await wordsOf(page, id).boundingBox();
        expect(point.x, `${where} is inside the words' own box`).toBeLessThan(
          (box?.x ?? 0) + (box?.width ?? 0)
        );
        await press(point);
        await expect(rowOf(page, id)).toHaveAttribute("aria-selected", "true");
        await expect(field, `a press ${where} opened the words`).toHaveCount(0);
      };
      const opens = async (id: string, point: Point, where: string) => {
        await press(point);
        await expect(
          rowOf(page, id).locator("[data-tree-editor]"),
          `a press ${where}`
        ).toBeFocused();
        await page.keyboard.press("Escape");
        await expect(field).toHaveCount(0);
      };

      const [line] = await textLines(wordsOf(page, plain));
      if (line === undefined) throw new Error("the plain post draws no line");
      const middle = line.y + line.height / 2;
      const right = line.x + line.width;
      await takesTheRow(
        plain,
        { x: right + (touch ? 150 : 320), y: middle },
        "far right of the line"
      );
      const drawn = await textLines(wordsOf(page, short));
      const first = drawn[0];
      const last = drawn.at(-1);
      if (first === undefined || last === undefined || last === first) {
        throw new Error("two paragraphs expected");
      }
      await takesTheRow(
        short,
        { x: first.x + first.width - 4, y: last.y + last.height / 2 },
        "below the words"
      );
      await takesTheRow(plain, { x: right + (touch ? 16 : 10), y: middle }, "just past the line");

      const top = await topOf(rowOf(page, plain));
      const next = await topOf(rowOf(page, short));
      await press(await beforeLetter(wordsOf(page, plain), " line", 0));
      await expect(rowOf(page, plain).locator("[data-tree-editor]")).toBeFocused();
      expect(await topOf(rowOf(page, plain)), "the pressed row moved").toBe(top);
      expect(await topOf(rowOf(page, short)), "a plain post's open words pushed").toBe(next);
      await page.keyboard.press("Escape");
      await expect(field).toHaveCount(0);

      const wrappedWords = wordsOf(page, long);
      await wrappedWords.scrollIntoViewIfNeeded();
      const wrap = await wrappedWords.evaluate((root) => {
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        const range = document.createRange();
        const boxOf = (node: Node, at: number) => {
          range.setStart(node, at);
          range.setEnd(node, at + 1);
          return range.getBoundingClientRect();
        };
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const text = node.textContent ?? "";
          for (let at = 1; at + 1 < text.length; at += 1) {
            if (text[at] !== " " || text[at - 1] === " ") continue;
            const before = boxOf(node, at - 1);
            if (boxOf(node, at + 1).top <= before.bottom) continue;
            return { x: before.right + 2, y: before.top + before.height / 2 };
          }
        }
        return undefined;
      });
      if (wrap === undefined) throw new Error("the long post does not wrap at a space");
      await opens(long, wrap, "on the space at the wrap");
      if (touch) {
        await wordsOf(page, plain).scrollIntoViewIfNeeded();
        const [again] = await textLines(wordsOf(page, plain));
        if (again === undefined) throw new Error("the plain post draws no line");
        await opens(
          plain,
          { x: again.x + again.width + 4, y: again.y + again.height / 2 },
          "a finger's width past the line"
        );
      }
    });
  });
}

// SLOW(>=2s): one page load; five presses that open nothing and one that saves the open row.
test("tree-press-takes-the-row: a press with Shift held, one that selects words and one on another person's post or an agent's question open no field; a press on another own post saves the open one", async ({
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
  const start = await beforeLetter(wordsOf(page, `comment/${first}`), "first thought", 0);

  await page.keyboard.down("Shift");
  await page.mouse.click(start.x, start.y);
  await page.keyboard.up("Shift");
  await expect(row).toHaveAttribute("aria-selected", "true");
  await expect(field, "a press with Shift held").toHaveCount(0);
  await page.evaluate(() => window.getSelection()?.removeAllRanges());

  const end = await beforeLetter(wordsOf(page, `comment/${first}`), "thought of mine", 7);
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
    const at = await beforeLetter(wordsOf(page, id), words, 2);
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
  const other = await beforeLetter(wordsOf(page, `comment/${second}`), "second thought", 3);
  await page.mouse.click(other.x, other.y);
  await expect(rowOf(page, `comment/${second}`).locator("[data-tree-editor]")).toBeFocused();
  expect((await saved).ok(), "the press on the second post saved the first").toBe(true);
  await expect(row).toContainText("A very first thought of mine.");
});
