/** @stack real
 * The live document room relays one reader's list to another reader's page and keeps it for the
 * next page, and the rows read back the Markdown that Dispatch stored. */
import { createIssue, createProject, getArtifactText } from "./api";
import {
  documentEditor,
  documentTexts,
  documentTransport,
  installEditorHandles,
  mountedEditorHandle,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const LIST = "- one\n  1. two\n  2. three\n- four\n\nlast\n";
const MOVED_UP = "- two typed\n  1. three\n- one\n- four\n\nlast! typed\n";

async function openList(page: Page, spec = LIST) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "A list with both kinds" });
  await openSpec(page, issue.key, "last");
  return { artifactId: issue.primary_artifact_id, key: issue.key };
}

async function expectItems(page: Page, words: string[], list = "ul"): Promise<void> {
  const items = documentEditor(page).locator(`:scope > ${list} > li > p`);
  await expect.poll(() => documentTexts(items)).toEqual(words);
}

async function expectStored(artifactId: string, markdown: string): Promise<void> {
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown.trimStart())
    .toBe(markdown);
}

async function selectItem(page: Page, words: string): Promise<void> {
  const text = documentEditor(page).getByText(words, { exact: true });
  for (let clicks = 0; clicks < 2; clicks++) await text.click({ modifiers: ["ControlOrMeta"] });
  await expect(documentEditor(page).locator("li.ProseMirror-selectednode > p").first()).toHaveText(
    words
  );
}

async function outdentTwo(page: Page): Promise<void> {
  await placeCaret(page, "after", "last");
  await page.keyboard.type("!");
  await placeCaret(page, "after", "two");
  await page.keyboard.press("Shift+Tab");
  await expectItems(page, ["one", "two", "four"]);
}

async function typesOn(page: Page, artifactId: string, markdown: string): Promise<void> {
  await placeCaret(page, "after", "two");
  await page.keyboard.type(" typed");
  await placeCaret(page, "after", "last!");
  await page.keyboard.type(" typed");
  await expect(documentEditor(page).getByText("last! typed", { exact: true })).toBeVisible();
  await expectStored(artifactId, markdown);
}

// SLOW(>=2s): opens a document on the real stack, and waits until Dispatch stores what the keys did.
test("a page takes letters after a numbered item moves to the head of a bullet list", async ({
  page,
}) => {
  const { artifactId } = await openList(page);
  await outdentTwo(page);
  await page.keyboard.press("Alt+Shift+ArrowUp");
  await expectItems(page, ["two", "one", "four"]);
  await typesOn(page, artifactId, MOVED_UP);
  await expectItems(page, ["two typed", "one", "four"]);
});

// SLOW(>=2s): opens a document on the real stack, and waits until Dispatch stores what the keys did.
test("a page takes letters after the item above a numbered one leaves a bullet list", async ({
  page,
}) => {
  const { artifactId } = await openList(page);
  await outdentTwo(page);
  await placeCaret(page, "after", "one");
  await page.keyboard.press("Shift+Home");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Backspace");
  await expectItems(page, ["two", "four"]);
  await typesOn(page, artifactId, "- two typed\n  1. three\n- four\n\nlast! typed\n");
  await expectItems(page, ["two typed", "four"]);
});

// SLOW(>=2s): opens one document on two pages of the real stack, and waits until Dispatch stores it.
test("a page that only receives a bullet list with a numbered item first takes letters", async ({
  page,
  browser,
}) => {
  const { artifactId, key } = await openList(page);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, key, "last");
    await outdentTwo(page);
    await page.keyboard.press("Alt+Shift+ArrowUp");
    await expectItems(other, ["two", "one", "four"]);
    await typesOn(other, artifactId, MOVED_UP);
    for (const each of [page, other]) await expectItems(each, ["two typed", "one", "four"]);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): opens one document on two pages of the real stack, and waits until Dispatch stores it.
test("a page that opens on a bullet list whose first item is stored as numbered takes letters", async ({
  page,
  browser,
}) => {
  await installEditorHandles(page);
  const { artifactId, key } = await openList(page, "- two\n- four\n\nlast!\n");
  const editor = await mountedEditorHandle(page);
  await editor.evaluate(({ view }) => {
    view.dispatch(
      view.state.tr
        .setNodeAttribute(1, "label", "1.")
        .setNodeAttribute(1, "listType", "ordered")
        .setMeta("stored", true)
    );
  });
  const bob = await asUser(browser, "bob");
  try {
    const next = await bob.newPage();
    await openSpec(next, key, "last!");
    await typesOn(next, artifactId, "- two typed\n- four\n\nlast! typed\n");
    await expectItems(next, ["two typed", "four"]);
  } finally {
    await bob.close();
  }
});

function clickBehind(page: Page, paragraph: string): Promise<void> {
  return documentEditor(page).getByText(paragraph, { exact: true }).click();
}

// SLOW(>=2s): opens one document on two pages of the real stack, and waits until Dispatch stores it.
test("a word typed above a numbered list stays in its paragraph when another page presses Enter above it at that moment", async ({
  page,
  browser,
}) => {
  const { artifactId, key } = await openList(
    page,
    "first\n\nsecond\n\nlast\n\n1. one\n2. two\n3. three\n"
  );
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    const transport = await documentTransport(other);
    await openSpec(other, key, "last");
    await clickBehind(other, "last");
    transport.holdServerFrames(({ sync }) => sync === "update");
    await clickBehind(page, "first");
    await page.keyboard.press("Enter");
    await other.keyboard.type(" word");
    await transport.releaseServerFrames();
    for (const each of [page, other]) {
      const paragraphs = documentEditor(each).locator(":scope > p");
      await expect
        .poll(() => documentTexts(paragraphs))
        .toEqual(["first", "", "second", "last word"]);
    }
    await expectStored(
      artifactId,
      "first\n\n\n\nsecond\n\nlast word\n\n1. one\n2. two\n3. three\n"
    );
  } finally {
    await bob.close();
  }
});

function deleteAndTypeAfter(next: string): (page: Page) => Promise<void> {
  return async (page) => {
    await page.keyboard.press("Backspace");
    await placeCaret(page, "after", next);
    await page.keyboard.type(" word");
  };
}

const LOST = [
  {
    item: "two",
    how: "selected whole, which another page deletes",
    change: deleteAndTypeAfter("three"),
    texts: ["one", "Xthree word", "last"],
    stored: "- one\n- Xthree word\n\nlast\n",
  },
  {
    item: "three",
    how: "selected whole, which another page deletes",
    change: deleteAndTypeAfter("last"),
    texts: ["one", "two", "Xlast word"],
    stored: "- one\n- two\n\nXlast word\n",
  },
  {
    item: "two",
    how: "selected whole, which another page drags below the next one",
    change: (page: Page) => dragSelectionBelow(page, "three"),
    texts: ["one", "Xthree", "two", "last"],
    stored: "- one\n- Xthree\n- two\n\nlast\n",
  },
];

for (const { item, how, change, texts, stored } of LOST) {
  // SLOW(>=2s): opens one document on two pages of the real stack, and waits until Dispatch stores it.
  test(`a page with the item ${item} ${how}, takes the change, and its next letter replaces nothing`, async ({
    page,
    browser,
  }) => {
    const { artifactId, key } = await openList(page, "- one\n- two\n- three\n\nlast\n");
    const bob = await asUser(browser, "bob");
    try {
      const other = await bob.newPage();
      await openSpec(other, key, "last");
      await selectItem(other, item);
      await selectItem(page, item);
      await change(page);
      const expectTexts = async (expected: string[]) => {
        for (const each of [page, other]) {
          await expect
            .poll(() => documentTexts(documentEditor(each).locator("p")))
            .toEqual(expected);
        }
      };
      await expectTexts(texts.map((words) => words.replace("X", "")));
      await other.keyboard.type("X");
      await expectTexts(texts);
      await expectStored(artifactId, stored);
    } finally {
      await bob.close();
    }
  });
}

const COPIED = [
  { when: "before anyone types", typed: "" },
  { when: "after a letter", typed: "!" },
];

for (const { when, typed } of COPIED) {
  // SLOW(>=2s): opens a document on the real stack, and waits until Dispatch stores what the keys did.
  test(`one numbered item, copied ${when} and pasted after a paragraph, is a numbered list, and the heading keeps its level`, async ({
    page,
  }) => {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
    const { artifactId } = await openList(page, "## Title\n\n1. one\n2. two\n\nlast\n");
    if (typed !== "") {
      await placeCaret(page, "after", "last");
      await page.keyboard.type(typed);
    }
    await selectItem(page, "two");
    await page.keyboard.press("ControlOrMeta+C");
    await placeCaret(page, "after", `last${typed}`);
    await page.keyboard.press("ControlOrMeta+V");
    await expectItems(page, ["one", "two", "two"], "ol");
    await expect(documentEditor(page).locator(":scope > h2")).toHaveText("Title");
    await expectStored(artifactId, `## Title\n\n1. one\n2. two\n\nlast${typed}\n\n1. two\n`);
  });
}

async function dragSelectionBelow(page: Page, paragraph: string): Promise<void> {
  const from = await page.evaluate(() => {
    const box = window.getSelection()?.getRangeAt(0).getBoundingClientRect();
    return box && { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  });
  if (!from) throw new Error("the page has no selection to drag");
  const to = await documentEditor(page)
    .getByText(paragraph, { exact: true })
    .evaluate((element) => {
      const words = document.createRange();
      words.selectNodeContents(element);
      const box = words.getBoundingClientRect();
      return { x: box.right - 1, y: box.bottom - 1 };
    });
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(from.x + 5, from.y + 5, { steps: 3 });
  await page.mouse.move(to.x, to.y, { steps: 10 });
  await page.mouse.up();
}

const DRAGGED = [
  {
    what: "a numbered item, selected whole and dragged below a paragraph",
    select: (page: Page) => selectItem(page, "two-words"),
    below: "last",
    items: ["one", "three", "two-words"],
    stored: "## Title\n\n1. one\n2. three\n\nlast\n\n1. two-words\n",
  },
  {
    what: "a word of a numbered item, dragged to another item",
    select: (page: Page) => selectEditorText(page, "words"),
    below: "three",
    items: ["one", "two-", "three", "words"],
    stored: "## Title\n\n1. one\n2. two-\n3. three\n   1. words\n\nlast\n",
  },
];

for (const { what, select, below, items, stored } of DRAGGED) {
  // SLOW(>=2s): opens a document on the real stack, and waits until Dispatch stores what the drag did.
  test(`${what}, moves once, and the heading keeps its level`, async ({ page }) => {
    const { artifactId } = await openList(
      page,
      "## Title\n\n1. one\n2. two-words\n3. three\n\nlast\n"
    );
    await select(page);
    await dragSelectionBelow(page, below);
    await expect.poll(() => documentTexts(documentEditor(page).locator("li > p"))).toEqual(items);
    await expect(documentEditor(page).locator(":scope > h2")).toHaveText("Title");
    await expectStored(artifactId, stored);
  });
}

// SLOW(>=2s): opens a document on the real stack, and waits until Dispatch stores what the keys did.
test("a numbered list that starts at 4 counts on from 4 as items move, arrive and leave", async ({
  page,
}) => {
  const { artifactId } = await openList(page, "4. one\n5. two\n6. three\n\nlast\n");
  const counts = async (...items: string[]) => {
    await expect(documentEditor(page).locator(":scope > ol")).toHaveAttribute("start", "4");
    await expectItems(page, items, "ol");
    const list = items.map((words, index) => `${4 + index}. ${words}\n`).join("");
    await expectStored(artifactId, `${list}\nlast\n`);
  };
  await placeCaret(page, "after", "three");
  await page.keyboard.press("Alt+Shift+ArrowUp");
  await counts("one", "three", "two");
  await placeCaret(page, "after", "one");
  await page.keyboard.press("Enter");
  await page.keyboard.type("new");
  await counts("one", "new", "three", "two");
  await placeCaret(page, "after", "three");
  await page.keyboard.press("Shift+Home");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Backspace");
  await counts("one", "new", "two");
});
