/** A priority's description whose list items each hold the empty first paragraph the schema
 *  requires and then a heading that holds a hard break. The live editor's writer puts each such
 *  heading on its item's marker line (`packages/proof-editor/src/empty-list-paragraph.ts`). A
 *  priority's description is the one page that stores the live editor's `getMarkdown()`
 *  (`web/src/features/priorities/PriorityDescription.tsx`, `save`), so both rows write through it.
 *  The description is the corpus file
 *  `pmdoc/testdata/corpus/list-item-headings-with-hard-breaks.md`, and each item is held to the
 *  parse the fixture table stores for it.
 *
 *  @stack real each row writes the description through the page and reads back what the server
 *  stored: the first has the server's own reader render the stored text again
 *  (`POST /api/v1/markdown/round-trip`), and the second has the page draw it again from the
 *  store after a reload
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";

import { createPriority, listPriorities, markdownRoundTrip } from "./api";
import { placeCaretIn } from "./editor";
import { engineDocument } from "./read-back";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const ENTRY = fixture("list-item-headings-with-hard-breaks");

const HEADING_ITEMS = 24;

const WORD = "here";
const TYPED = "changed";

const UNREADABLE = "Dispatch cannot read this description as markdown";

const WIDE = { height: 900, width: 1440 } as const;

type Inline =
  | { readonly text: string }
  | { readonly hardbreak: true }
  | { readonly html: string }
  | { readonly other: string };

interface Block {
  readonly tag: string;
  readonly inline?: readonly Inline[];
}

interface Item {
  readonly label: string;
  readonly blocks: readonly Block[];
}

function textOf(paragraph: DocumentJSON | undefined): string {
  return (paragraph?.content ?? []).map((child) => child.text ?? "").join("");
}

function inlineOf(node: DocumentJSON): Inline {
  if (node.type === "text" && node.marks === undefined) return { text: node.text ?? "" };
  if (node.type === "hardbreak") return { hardbreak: true };
  if (node.type === "html") return { html: String(node.attrs?.value) };
  throw new Error(`a text block of the corpus file holds a ${node.type}, which no row here reads`);
}

function blockOf(node: DocumentJSON): Block {
  if (node.type === "bullet_list") return { tag: "ul" };
  if (node.type === "ordered_list") return { tag: "ol" };
  const tag =
    node.type === "paragraph" ? "p" : node.type === "heading" ? `h${node.attrs?.level}` : null;
  if (tag === null) {
    throw new Error(`a list item of the corpus file holds a ${node.type}, which no row here reads`);
  }
  return { inline: (node.content ?? []).map(inlineOf), tag };
}

function itemsOf(doc: DocumentJSON): Item[] {
  const items: Item[] = [];
  let label = "";
  const visit = (node: DocumentJSON) => {
    if (node.type === "list_item") items.push({ blocks: (node.content ?? []).map(blockOf), label });
    for (const child of node.content ?? []) visit(child);
  };
  for (const block of doc.content ?? []) {
    if (block.type === "paragraph") label = textOf(block);
    else visit(block);
  }
  return items;
}

const ITEMS = itemsOf(ENTRY.pm_json);

const LABELS = [...new Set(ITEMS.map(({ label }) => label))];

const LAST_TEXT = textOf(ENTRY.pm_json.content?.at(-1));
const EDITED_TEXT = LAST_TEXT.replace(WORD, TYPED);

const EDITED_MARKDOWN = (() => {
  const at = ENTRY.markdown.lastIndexOf(LAST_TEXT);
  return ENTRY.markdown.slice(0, at) + EDITED_TEXT + ENTRY.markdown.slice(at + LAST_TEXT.length);
})();
const EDITED_DOC: DocumentJSON = {
  ...ENTRY.pm_json,
  content: ENTRY.pm_json.content?.map((block, at, all) =>
    at < all.length - 1
      ? block
      : {
          ...block,
          content: block.content?.map((child) =>
            child.text === undefined ? child : { ...child, text: child.text.replace(WORD, TYPED) }
          ),
        }
  ),
};

function bare(node: DocumentJSON): DocumentJSON {
  const attrs =
    node.type === "heading"
      ? { level: node.attrs?.level }
      : node.type === "html"
        ? { value: node.attrs?.value }
        : undefined;
  return {
    type: node.type,
    ...(attrs === undefined ? {} : { attrs }),
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(node.marks === undefined ? {} : { marks: node.marks.map(({ type }) => ({ type })) }),
    ...(node.content === undefined ? {} : { content: node.content.map(bare) }),
  };
}

function headingsOnMarkerLines(markdown: string): number {
  return markdown.match(/^[> ]*(?:[-*+]|\d+[.)]) x\\$/gm)?.length ?? 0;
}

function headingItemCount(items: readonly Item[]): number {
  return items.filter(
    ({ blocks: [first, second] }) =>
      first?.tag === "p" && first.inline?.length === 0 && /^h[12]$/.test(second?.tag ?? "")
  ).length;
}

function drawnItems(editor: Locator): Promise<Item[]> {
  return editor.evaluate((root) =>
    [...root.querySelectorAll("li")].map((item): Item => {
      let top: Element = item;
      while (top.parentElement !== null && top.parentElement !== root) top = top.parentElement;
      let before = top.previousElementSibling;
      while (before !== null && before.tagName !== "P") before = before.previousElementSibling;
      const blocks = [...item.children].map((block): Block => {
        const tag = block.tagName.toLowerCase();
        if (!/^(?:p|h[1-6])$/.test(tag)) return { tag };
        const inline: Inline[] = [];
        for (const node of block.childNodes) {
          const last = inline.at(-1);
          if (node.nodeType === Node.TEXT_NODE) {
            const text = node.textContent ?? "";
            if (last !== undefined && "text" in last)
              inline[inline.length - 1] = { text: last.text + text };
            else inline.push({ text });
          } else if (node instanceof HTMLBRElement && node.dataset.type === "hardbreak") {
            inline.push({ hardbreak: true });
          } else if (node instanceof HTMLElement && node.dataset.type === "html") {
            inline.push({ html: node.textContent ?? "" });
          } else if (
            !(
              node instanceof Element &&
              (node.classList.contains("ProseMirror-separator") ||
                node.classList.contains("ProseMirror-trailingBreak"))
            )
          ) {
            inline.push({ other: node.nodeName.toLowerCase() });
          }
        }
        return { inline, tag };
      });
      return { blocks, label: before?.textContent ?? "" };
    })
  );
}

function expectItems(drawn: readonly Item[], when: string): void {
  const soft = expect.configure({ soft: true });
  soft(
    headingItemCount(drawn),
    `the items that hold an empty paragraph, then a heading, ${when}`
  ).toBe(HEADING_ITEMS);
  soft(drawn, `the list items ${when}`).toHaveLength(ITEMS.length);
  const under = (items: readonly Item[], label: string) =>
    items.filter((item) => item.label === label).map(({ blocks }) => blocks);
  for (const label of LABELS) {
    soft(under(drawn, label), `${label} ${when}`).toEqual(under(ITEMS, label));
  }
}

async function openDescription(
  page: Page,
  title: string
): Promise<{ readonly editor: Locator; readonly stored: () => Promise<string> }> {
  expect(
    headingItemCount(ITEMS),
    "the corpus file's items that hold an empty paragraph, then a heading"
  ).toBe(HEADING_ITEMS);
  const priority = await createPriority({ description: ENTRY.markdown, owner: "alice", title });
  const stored = async () =>
    (await listPriorities()).priorities?.find((one) => one.id === priority.id)?.description ?? "";
  await page.setViewportSize(WIDE);
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor.locator("li")).toHaveCount(ITEMS.length);
  return { editor, stored };
}

async function rewriteWord(
  page: Page,
  editor: Locator,
  stored: () => Promise<string>
): Promise<string> {
  await placeCaretIn(editor, "after", WORD);
  for (let at = 0; at < WORD.length; at += 1) await page.keyboard.press("Backspace");
  await page.keyboard.type(TYPED);
  await expect(editor.locator("p").last()).toHaveText(EDITED_TEXT);
  await editor.blur();
  let written = "";
  await expect.poll(async () => (written = await stored())).toContain(TYPED);
  await test.info().attach("stored description", { body: written, contentType: "text/plain" });
  return written;
}

// SLOW(>=2s): a priority written, its page read, a write awaited, two Go renderings and a bun parse.
test("live getMarkdown keeps item headings and editor filler", async ({ browser }) => {
  await withAlice(browser, async (page) => {
    const soft = expect.configure({ soft: true });
    const { editor, stored } = await openDescription(page, "Headings in list items");
    expectItems(await drawnItems(editor), "as the page opens");
    await expect(page.getByText(UNREADABLE)).toHaveCount(0);

    const written = await rewriteWord(page, editor, stored);
    const [goWritten, goExpected] = await Promise.all(
      [written, EDITED_MARKDOWN].map(
        async (markdown) => (await markdownRoundTrip({ markdown })).markdown
      )
    );
    expect(headingsOnMarkerLines(goExpected), "Go's headings on their items' marker lines").toBe(
      HEADING_ITEMS
    );
    soft(goWritten, "Go's reading of the stored text").toBe(goExpected);
    soft(headingsOnMarkerLines(written), "the stored headings on their items' marker lines").toBe(
      HEADING_ITEMS
    );
    soft(
      bare(await engineDocument(written)),
      "the browser parser's reading of the stored text"
    ).toEqual(bare(EDITED_DOC));

    expectItems(await drawnItems(editor), "after the save");
  });
});

// SLOW(>=2s): a priority written, its page read, a write awaited and the page read again.
test("priority save keeps heading inside its item", async ({ browser }) => {
  await withAlice(browser, async (page) => {
    const soft = expect.configure({ soft: true });
    const { editor, stored } = await openDescription(page, "Headings kept in list items");
    await rewriteWord(page, editor, stored);

    await page.reload();
    await expect(editor.locator("p").last()).toHaveText(EDITED_TEXT);
    await soft(page.getByText(UNREADABLE), "the stored text drawn from its markdown").toHaveCount(
      0
    );
    expectItems(await drawnItems(editor), "after a reload");
  });
});
