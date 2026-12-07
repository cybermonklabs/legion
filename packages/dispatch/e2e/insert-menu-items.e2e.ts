/** These rows make each block of the insert menu in a document's editor, after each way of opening
 *  the menu, with the pointer and with the keyboard, and read the version Dispatch stores, what a
 *  second reader sees and what one undo leaves. A recording cannot answer a new write, compare it
 *  with the version stored for the same block typed as Markdown, or relay it to a peer.
 *
 *  @stack real each row saves what the menu makes, compares it with the version the server stores
 *  for the block typed as Markdown, and relays it and its undo to a second reader */
import { createIssueArtifact } from "./api";
import {
  documentViewport,
  expectSaved,
  insertButton,
  openDocument,
  type SeededDocument,
  savedDocument,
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

/** The stored document whose line between the two paragraphs holds `text`; "" is an empty line. */
const storedWithLine = (text: string) => `${before}\n\n${text}\n\n${after}\n`;

const pattern = (text: string) => text.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
const linkPattern = pattern(ADDRESS);
/** The stored document whose line holds the link, written as Markdown writes a link whose text
 *  is its address: an autolink, a written link, or the bare address, which reads as a link. */
const STORED_LINK = new RegExp(
  `^${pattern(before)}\\n\\n(?:<${linkPattern}>|\\[${linkPattern}\\]\\(${linkPattern}\\)|${linkPattern})\\n\\n${pattern(after)}\\n$`
);

interface MenuBlock {
  label: string;
  /** What a person types at the start of an empty line to make the block. */
  typed: string;
  /** The block in the editor, by a selector from the editor's root. */
  block: string;
  /** Where the caret goes: the new block's text, or the line after a divider. */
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

const insertMenu = (page: Page) => page.getByRole("menu", { name: "Insert", exact: true });
const linkBox = (page: Page) => page.getByRole("dialog", { name: "Link address", exact: true });
/** The line between the two paragraphs while it is a paragraph. */
const line = (page: Page) => documentEditor(page).locator(":scope > p").nth(1);

/** Whether the caret is collapsed inside an element that `selector`, read from the editor's root,
 *  names. */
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

/** Picks `label`, and answers the text the line held as the menu's query. */
async function pickItem(page: Page, opening: Opening, how: Pick, label: string): Promise<string> {
  if (how === "pointer") {
    await insertMenu(page).getByRole("menuitem", { exact: true, name: label }).click();
    await expect(insertMenu(page)).toHaveCount(0);
    return opening === "slash" ? "/" : "";
  }
  const query = label.toLowerCase();
  // After the plus or the key, the first letter starts the query after a slash, as `/` would.
  await page.keyboard.type(query);
  await expect(insertMenu(page).getByRole("menuitem")).toHaveText([label]);
  await expect(line(page)).toHaveText(`/${query}`);
  await page.keyboard.press("Enter");
  await expect(insertMenu(page)).toHaveCount(0);
  return `/${query}`;
}

/** Waits until `made` is stored as `typed` is, and as neither the empty line nor `query`, so two
 *  documents that both still hold the empty line are not taken for the same block. */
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
        const [stored, typedStored] = await Promise.all([
          savedDocument(page, made),
          savedDocument(page, typed),
        ]);
        return !unlike.includes(stored) && stored === typedStored;
      },
      { timeout: 10_000, message: "the menu's block is not stored as the typed block is" }
    )
    .toBe(true);
}

/** Takes the menu's query out of the line again, so the next pick starts from the empty line. */
async function clearQuery(page: Page, document: SeededDocument, query: string) {
  if (query === "") return;
  await placeCaret(page, "after", query);
  for (let left = query.length; left > 0; left -= 1) await page.keyboard.press("Backspace");
  await expect(line(page)).toHaveText("");
  await expectSaved(page, document, storedWithLine(""));
}

/** Opens `document` in `page`, and makes and saves the empty line between its two paragraphs. */
async function openWithEmptyLine(page: Page, document: SeededDocument) {
  await openDocument(page, document);
  await placeCaret(page, "after", before);
  await page.keyboard.press("Enter");
  await expectSaved(page, document, storedWithLine(""));
}

/** A spec with the empty line, saved and open in `page`. */
async function specWithEmptyLine(page: Page) {
  const document = await spec.seed(paragraphs);
  await openWithEmptyLine(page, document);
  return document;
}

/** A document of the same issue as `beside` where `block.typed` is typed on the empty line, in a
 *  page of its own that stays open, and so connected, until `run` ends. */
async function withTypedBlock(
  page: Page,
  beside: SeededDocument & { owner: { issue: string } },
  block: MenuBlock,
  run: (typed: SeededDocument) => Promise<void>
) {
  const { issue } = beside.owner;
  const { artifact } = await createIssueArtifact(issue, { content: paragraphs, name: "typed.md" });
  const typed: SeededDocument = {
    id: artifact.id,
    slug: artifact.slug,
    path: `/issues/${issue}/artifacts/${artifact.slug}`,
    owner: { issue },
  };
  const typer = await page.context().newPage();
  try {
    await typer.setViewportSize(documentViewport);
    await openWithEmptyLine(typer, typed);
    await typer.keyboard.type(block.typed);
    await expect(documentEditor(typer).locator(block.block)).toHaveCount(1);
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
      await openWithEmptyLine(page, document);
      await withPeer(browser, async (peer) => {
        await openDocument(peer, document);
        const editor = documentEditor(page);
        const peerEditor = documentEditor(peer);
        // The selector finds no such block before the first pick, in either reader.
        await expect(editor.locator(block.block)).toHaveCount(0);
        await expect(peerEditor.locator(block.block)).toHaveCount(0);
        for (const opening of OPENINGS) {
          for (const how of PICKS) {
            await openOnTheLine(page, opening);
            const query = await pickItem(page, opening, how, block.label);
            // (1) The empty line became the block, with the caret in its text.
            await expect(editor.locator(block.block)).toHaveCount(1);
            await expectCaretInside(page, block.caret);
            // (2) Stored as typing the block's Markdown stores it, (3) and the peer shows it.
            await expectStoredAsTyped(page, document, typed, query);
            await expect(peerEditor.locator(block.block)).toHaveCount(1, withinFive);
            // (4) One undo takes the block away, for both readers and in the stored version.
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
        // The box opens on the line, which no longer holds the menu's query.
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
