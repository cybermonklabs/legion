/** @stack real each row saves what the menu makes, compares it with the version the server stores
 *  for the block typed as Markdown, and relays it and its undo to a second reader */
import { literal } from "./dashboard-support";
import {
  documentViewport,
  emptyLineAfter,
  expectSaved,
  insertButton,
  insertMenu,
  item,
  openDocument,
  type SeededDocument,
  savedDocument,
  seedIssueArtifact,
  spec,
  withinFive,
  withPeer,
} from "./document-pages";
import { documentEditor, placeCaret } from "./editor";
import { expect, type Page, test } from "./test";

const before = "Before the block.";
const after = "After the block.";
const paragraphs = `${before}\n\n${after}\n`;
const ADDRESS = "https://example.com/menu-link";

const storedWithLine = (text: string) => `${before}\n\n${text}\n\n${after}\n`;

const linkPattern = literal(ADDRESS);
const STORED_LINK = new RegExp(
  `^${literal(before)}\\n\\n(?:<${linkPattern}>|\\[${linkPattern}\\]\\(${linkPattern}\\)|${linkPattern})\\n\\n${literal(after)}\\n$`
);

interface MenuBlock {
  label: string;
  typed: string;
  block: string;
  caret: string;
}

const BLOCKS: readonly MenuBlock[] = [
  {
    label: "Bullet list",
    typed: "- ",
    block: ":scope > ul > li:not([data-item-type='task'])",
    caret: ":scope > ul > li",
  },
  { label: "Numbered list", typed: "1. ", block: ":scope > ol > li", caret: ":scope > ol > li" },
  {
    label: "Task list",
    typed: "- [ ] ",
    block: ":scope > ul > li[data-item-type='task']",
    caret: ":scope > ul > li",
  },
  { label: "Heading 1", typed: "# ", block: ":scope > h1", caret: ":scope > h1" },
  { label: "Heading 2", typed: "## ", block: ":scope > h2", caret: ":scope > h2" },
  { label: "Heading 3", typed: "### ", block: ":scope > h3", caret: ":scope > h3" },
  { label: "Quote", typed: "> ", block: ":scope > blockquote", caret: ":scope > blockquote" },
  { label: "Code block", typed: "``` ", block: "pre", caret: "pre" },
  { label: "Divider", typed: "---", block: ":scope > hr", caret: ":scope > hr + p" },
];

const MENU_ITEMS = ["Table", "Image", ...BLOCKS.map(({ label }) => label), "Link"];

type Opening = "plus" | "slash" | "key";
const OPENINGS: readonly Opening[] = ["plus", "slash", "key"];
type Pick = "pointer" | "keyboard";
const PICKS: readonly Pick[] = ["pointer", "keyboard"];

const linkBox = (page: Page) => page.getByRole("dialog", { name: "Link address", exact: true });
const line = (page: Page) => documentEditor(page).locator(":scope > p").nth(1);

async function expectCaretInside(page: Page, selector: string) {
  await expect
    .poll(() =>
      documentEditor(page).evaluate((editor, inside) => {
        const selection = editor.ownerDocument.getSelection();
        const node = selection?.anchorNode;
        if (!selection?.isCollapsed || !node) return false;
        return Array.from(editor.querySelectorAll(inside)).some((target) => target.contains(node));
      }, selector)
    )
    .toBe(true);
}

async function openOnTheLine(page: Page, opening: Opening) {
  await expect(line(page)).toHaveText("");
  await line(page).click();
  await expectCaretInside(page, ":scope > p:nth-of-type(2)");
  await expect(insertMenu(page)).toHaveCount(0);
  if (opening === "plus") await insertButton(page).click();
  else if (opening === "slash") await page.keyboard.press("/");
  else await page.keyboard.press("ControlOrMeta+/");
  await expect(insertMenu(page).getByRole("menuitem")).toHaveText(MENU_ITEMS);
}

async function pickItem(page: Page, opening: Opening, how: Pick, label: string): Promise<string> {
  if (how === "pointer") {
    await item(insertMenu(page), label).click();
    await expect(insertMenu(page)).toHaveCount(0);
    return opening === "slash" ? "/" : "";
  }
  const query = label.toLowerCase();
  await page.keyboard.type(query);
  await expect(insertMenu(page).getByRole("menuitem")).toHaveText([label]);
  await expect(line(page)).toHaveText(`/${query}`);
  await page.keyboard.press("Enter");
  await expect(insertMenu(page)).toHaveCount(0);
  return `/${query}`;
}

const typedTexts = new Map<string, string>();

async function expectStoredAsTyped(
  page: Page,
  made: SeededDocument,
  typed: SeededDocument,
  query: string
) {
  const unlike = [storedWithLine(""), storedWithLine(query)];
  await expect
    .poll(
      async () => {
        const [stored, typedText] = await Promise.all([
          savedDocument(page, made),
          typedTexts.get(typed.id) ?? savedDocument(page, typed),
        ]);
        const matched = !unlike.includes(stored) && stored === typedText;
        if (matched) typedTexts.set(typed.id, typedText);
        return matched;
      },
      { timeout: 10_000, message: "the menu's block is not stored as the typed block is" }
    )
    .toBe(true);
}

async function clearQuery(page: Page, document: SeededDocument, query: string) {
  if (query === "") return;
  await placeCaret(page, "after", query);
  for (let left = query.length; left > 0; left -= 1) await page.keyboard.press("Backspace");
  await expect(line(page)).toHaveText("");
  await expectSaved(page, document, storedWithLine(""));
}

async function openWithEmptyLine(page: Page, document: SeededDocument) {
  await openDocument(page, document);
  await emptyLineAfter(page, before);
  await expectSaved(page, document, storedWithLine(""));
}

async function specWithEmptyLine(page: Page) {
  const document = await spec.seed(paragraphs);
  await openWithEmptyLine(page, document);
  return document;
}

async function withTypedBlock(
  page: Page,
  beside: SeededDocument & { owner: { issue: string } },
  block: MenuBlock,
  run: (typed: SeededDocument) => Promise<void>
) {
  const typer = await page.context().newPage();
  try {
    const typeTheBlock = async () => {
      const typed = await seedIssueArtifact(beside.owner.issue, "typed.md", paragraphs);
      await typer.setViewportSize(documentViewport);
      await openWithEmptyLine(typer, typed);
      await typer.keyboard.type(block.typed);
      await expect(documentEditor(typer).locator(block.block)).toHaveCount(1);
      return typed;
    };
    const [typed] = await Promise.all([typeTheBlock(), openWithEmptyLine(page, beside)]);
    await run(typed);
  } finally {
    await typer.close();
  }
}

for (const block of BLOCKS) {
  // SLOW(>=2s): Three browser pages save a typed block and six menu picks, each read back and undone.
  test(`insert menu: ${block.label} by the pointer and the keyboard after the plus, a slash and the key is stored as typing ${JSON.stringify(block.typed)} stores, reaches a second reader and undoes in one step`, async ({
    browser,
    page,
  }) => {
    await page.setViewportSize(documentViewport);
    const document = await spec.seed(paragraphs);
    await withTypedBlock(page, document, block, async (typed) => {
      await withPeer(browser, async (peer) => {
        await openDocument(peer, document);
        const editor = documentEditor(page);
        const peerEditor = documentEditor(peer);
        await expect(editor.locator(block.block)).toHaveCount(0);
        await expect(peerEditor.locator(block.block)).toHaveCount(0);
        for (const opening of OPENINGS) {
          for (const how of PICKS) {
            await openOnTheLine(page, opening);
            const query = await pickItem(page, opening, how, block.label);
            await expect(editor.locator(block.block)).toHaveCount(1);
            await expectCaretInside(page, block.caret);
            await expectStoredAsTyped(page, document, typed, query);
            await expect(peerEditor.locator(block.block)).toHaveCount(1, withinFive);
            await page.keyboard.press("ControlOrMeta+z");
            await expect(editor.locator(block.block)).toHaveCount(0);
            await expect(peerEditor.locator(block.block)).toHaveCount(0, withinFive);
            await expect(line(page)).toHaveText(query);
            await expectSaved(page, document, storedWithLine(query));
            await clearQuery(page, document, query);
          }
        }
      });
    });
  });
}

// SLOW(>=2s): Two browser pages save six links made from the address box, each read back and undone.
test("insert menu: Link by the pointer and the keyboard after the plus, a slash and the key opens the address box, writes the link and undoes it in one step", async ({
  browser,
  page,
}) => {
  await page.setViewportSize(documentViewport);
  const document = await specWithEmptyLine(page);
  await withPeer(browser, async (peer) => {
    await openDocument(peer, document);
    const link = (scope: Page) => documentEditor(scope).locator(`a[href="${ADDRESS}"]`);
    await expect(link(page)).toHaveCount(0);
    await expect(link(peer)).toHaveCount(0);
    for (const opening of OPENINGS) {
      for (const how of PICKS) {
        await openOnTheLine(page, opening);
        await pickItem(page, opening, how, "Link");
        await expect(linkBox(page)).toBeVisible();
        const address = linkBox(page).getByRole("textbox", { name: "Address", exact: true });
        await expect(address).toBeFocused();
        await expect(line(page)).toHaveText("");
        await expectSaved(page, document, storedWithLine(""));
        await page.keyboard.type(ADDRESS);
        await page.keyboard.press("Enter");
        await expect(linkBox(page)).toHaveCount(0);
        await expect(documentEditor(page)).toBeFocused();
        await expect(link(page)).toHaveText(ADDRESS);
        await expectCaretInside(page, ":scope > p:nth-of-type(2)");
        await expect(link(peer)).toHaveText(ADDRESS, withinFive);
        await expectSaved(page, document, STORED_LINK);
        await page.keyboard.press("ControlOrMeta+z");
        await expect(link(page)).toHaveCount(0);
        await expect(link(peer)).toHaveCount(0, withinFive);
        await expectSaved(page, document, storedWithLine(""));
      }
    }
  });
});

// SLOW(>=2s): The row opens the menu three ways and the address box, and saves a typed word.
test("insert menu: Escape closes the menu and the address box, and a slash typed as text stays text", async ({
  page,
}) => {
  await page.setViewportSize(documentViewport);
  const document = await specWithEmptyLine(page);
  for (const opening of OPENINGS) {
    await openOnTheLine(page, opening);
    await page.keyboard.press("Escape");
    await expect(insertMenu(page)).toHaveCount(0);
    await expect(documentEditor(page)).toBeFocused();
    const query = opening === "slash" ? "/" : "";
    await expect(line(page)).toHaveText(query);
    await expectSaved(page, document, storedWithLine(query));
    await clearQuery(page, document, query);
  }

  await openOnTheLine(page, "plus");
  await pickItem(page, "plus", "pointer", "Link");
  await expect(linkBox(page)).toBeVisible();
  await page.keyboard.type(ADDRESS);
  await page.keyboard.press("Escape");
  await expect(linkBox(page)).toHaveCount(0);
  await expect(documentEditor(page)).toBeFocused();
  await expect(line(page)).toHaveText("");

  await line(page).click();
  await page.keyboard.type("and/or");
  await expect(insertMenu(page)).toHaveCount(0);
  await expect(line(page)).toHaveText("and/or");
  await expectSaved(page, document, storedWithLine("and/or"));
});

// SLOW(>=2s): The row opens the address box twice and saves one link.
test("link box: Tab stays in the box, Apply by the keyboard writes the link and Cancel by the keyboard writes none", async ({
  page,
}) => {
  await page.setViewportSize(documentViewport);
  const document = await specWithEmptyLine(page);
  const link = documentEditor(page).locator(`a[href="${ADDRESS}"]`);
  const address = linkBox(page).getByRole("textbox", { name: "Address", exact: true });
  const apply = linkBox(page).getByRole("button", { name: "Apply", exact: true });
  const cancel = linkBox(page).getByRole("button", { name: "Cancel", exact: true });

  await openOnTheLine(page, "key");
  await pickItem(page, "key", "keyboard", "Link");
  await expect(address).toBeFocused();
  await page.keyboard.type(ADDRESS);
  for (const [key, focused] of [
    ["Tab", apply],
    ["Tab", cancel],
    ["Tab", address],
    ["Shift+Tab", cancel],
    ["Shift+Tab", apply],
  ] as const) {
    await page.keyboard.press(key);
    await expect(focused).toBeFocused();
  }
  await page.keyboard.press("Enter");
  await expect(linkBox(page)).toHaveCount(0);
  await expect(documentEditor(page)).toBeFocused();
  await expect(link).toHaveText(ADDRESS);
  await expectSaved(page, document, STORED_LINK);

  await page.keyboard.press("ControlOrMeta+z");
  await expect(link).toHaveCount(0);
  await expectSaved(page, document, storedWithLine(""));
  await openOnTheLine(page, "plus");
  await pickItem(page, "plus", "pointer", "Link");
  await expect(address).toBeFocused();
  await page.keyboard.type(ADDRESS);
  await page.keyboard.press("Shift+Tab");
  await expect(cancel).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(linkBox(page)).toHaveCount(0);
  await expect(documentEditor(page)).toBeFocused();
  await expect(link).toHaveCount(0);
  await expect(line(page)).toHaveText("");
  await expectSaved(page, document, storedWithLine(""));
});

// SLOW(>=2s): Touch opens the menu over the Review bar and picks the row that stands there.
test("insert menu: a row over a phone's Review bar takes the touch @phone @phone-only", async ({
  page,
}) => {
  const lines = Array.from({ length: 12 }, (_, at) => `Line ${at + 1}.`);
  await openDocument(page, await spec.seed(`${lines.join("\n\n")}\n\n${after}\n`));
  await emptyLineAfter(page, "Line 12.");
  const bar = await page.getByTestId("margin-sheet").boundingBox();
  if (bar === null) throw new Error("the Review bar has no layout");
  await insertButton(page).evaluate((button, top) => {
    window.scrollBy(0, button.getBoundingClientRect().top - top);
  }, bar.y - 250);
  await insertButton(page).tap();
  await expect(insertMenu(page)).toBeVisible();
  const rows = await insertMenu(page)
    .getByRole("menuitem")
    .evaluateAll((items) =>
      items.map((row) => {
        const { height, width, x, y } = row.getBoundingClientRect();
        return { label: row.textContent, x: x + width / 2, y: y + height / 2 };
      })
    );
  const over = rows.find(({ y }) => y > bar.y && y < bar.y + bar.height);
  const made = BLOCKS.find(({ label }) => label === over?.label);
  if (over === undefined || made === undefined) throw new Error("no block's row is over the bar");
  await page.touchscreen.tap(over.x, over.y);
  await expect(insertMenu(page)).toHaveCount(0);
  await expect(documentEditor(page).locator(made.block)).toHaveCount(1);
});

test("insert menu: a touch beside its rows keeps it, and the review that opens closes it @phone @phone-only", async ({
  page,
}) => {
  await openDocument(page, await spec.seed(paragraphs));
  await emptyLineAfter(page, before);
  await insertButton(page).tap();
  await expect(insertMenu(page)).toBeVisible();
  await insertMenu(page).tap({ position: { x: 2, y: 20 } });
  await expect(insertMenu(page)).toBeVisible();
  const review = page.getByTestId("margin-sheet").getByRole("button").first();
  await review.tap();
  await expect(review).toHaveAttribute("aria-expanded", "true");
  await expect(insertMenu(page)).toHaveCount(0);
});

test("probe: a mouse press on the edge of an open menu keeps it and the caret", async ({ page }) => {
  await openDocument(page, await spec.seed(`${before}\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\n${after}\n`));
  const edges = async (name: string) => {
    const menu = page.getByRole("menu", { name, exact: true });
    await expect(menu).toBeVisible();
    const box = await menu.boundingBox();
    if (box === null) throw new Error("no layout");
    const seen: string[] = [];
    for (const [x, y] of [
      [box.x + 2, box.y + 20],
      [box.x + box.width - 2, box.y + 20],
      [box.x + box.width / 2, box.y + 2],
    ]) {
      const hit = await page.evaluate(
        ([left, top]) => document.elementFromPoint(left, top)?.getAttribute("role") ?? "none",
        [x, y]
      );
      await page.mouse.click(x, y);
      const focus = await page.evaluate(() => document.activeElement?.tagName ?? "none");
      seen.push(`${hit} ${await menu.count()} ${focus}`);
    }
    console.log(`PROBE ${name}: ${seen.join(" | ")}`);
    return seen;
  };
  await emptyLineAfter(page, before);
  await insertButton(page).click();
  const kept = Array(3).fill("menu 1 DIV");
  const insert = await edges("Insert");
  await page.keyboard.press("Escape");
  await documentEditor(page).locator("td").first().click();
  await page.getByRole("button", { name: "Edit table", exact: true }).click();
  const table = await edges("Edit table");
  expect([insert, table]).toEqual([kept, kept]);
});
