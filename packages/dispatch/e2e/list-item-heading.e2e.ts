/** A priority's description whose list items each hold the empty first paragraph the schema
 *  requires and then a heading that holds a hard break. The live editor's writer puts each such
 *  heading on its item's marker line (`packages/proof-editor/src/empty-list-paragraph.ts`); a bare
 *  marker before it, and before a setext heading the blank line after that marker, ended the item
 *  and moved the heading out of it. A priority's description is the one page that stores the live
 *  editor's `getMarkdown()` (`web/src/features/priorities/PriorityDescription.tsx`, `save`), so
 *  both rows write through it. The description is the corpus file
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

/** The corpus file's items that hold an empty paragraph and then a heading: levels 1 and 2, each
 *  after `x` and a hard break holding the text `a`, `<i>a</i>` or `<div>`, in a bullet item, an
 *  ordered item, an item of a sublist and a bullet item in a quote. */
const HEADING_ITEMS = 24;

/** The word of the description's last paragraph the person rewrites, and what they type in its
 *  place. */
const WORD = "here";
const TYPED = "changed";

/** The line a page draws under a description the server's parser does not take whole
 *  (`NOT_MARKDOWN`, `PriorityDescription.tsx`). Such a description is drawn from the server's
 *  tree and written by no keystroke, so a page that draws it reaches no `getMarkdown()`. */
const UNREADABLE = "Dispatch cannot read this description as markdown";

/** The desktop the priority's page is measured at (`priorityPage`, `e2e/priorities.e2e.ts`). */
const DESKTOP = { height: 900, width: 1440 } as const;

/** A piece of a text block, as the editor draws it and as the fixture's parse holds it: text, a
 *  hard break, or inline HTML, which the editor draws as its value's text. Anything else the
 *  editor draws in the block is `other`, by its node name. */
type Inline =
  | { readonly text: string }
  | { readonly hardbreak: true }
  | { readonly html: string }
  | { readonly other: string };

/** A block a list item holds: the tag the editor draws it with, and a text block's pieces. */
interface Block {
  readonly tag: string;
  readonly inline?: readonly Inline[];
}

/** A list item's blocks, in order, and its label: the text of the paragraph that stands before
 *  the top-level block the item is in, which in the corpus file names the item's case. */
interface Item {
  readonly label: string;
  readonly blocks: readonly Block[];
}

/** The text of a paragraph of the fixture's parse. */
function textOf(paragraph: DocumentJSON | undefined): string {
  return (paragraph?.content ?? []).map((child) => child.text ?? "").join("");
}

/** A piece of a text block of the fixture's parse, as `Inline` names it. */
function inlineOf(node: DocumentJSON): Inline {
  if (node.type === "text" && node.marks === undefined) return { text: node.text ?? "" };
  if (node.type === "hardbreak") return { hardbreak: true };
  if (node.type === "html") return { html: String(node.attrs?.value) };
  throw new Error(`a text block of the corpus file holds a ${node.type}, which no row here reads`);
}

/** A block of a list item of the fixture's parse, by the tag the editor draws it with. */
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

/** Each list item of `doc` in document order, which is the order the editor draws its `li`
 *  elements in, with its label. */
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

/** The labels of the corpus file's cases, each once, in order. */
const LABELS = [...new Set(ITEMS.map(({ label }) => label))];

/** The description's last paragraph, `Edit here.`, and what the person's edit leaves of it. */
const LAST_TEXT = textOf(ENTRY.pm_json.content?.at(-1));
const EDITED_TEXT = LAST_TEXT.replace(WORD, TYPED);

/** The corpus file with its last paragraph edited, and the fixture's parse of it edited alike:
 *  what the stored text must read as. */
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

/** `node` with no block id, no `spread` and no other attribute but a heading's level and an HTML
 *  node's value, and each mark by its type alone: what the two parses must agree on. */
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

/** How many lines of `markdown` hold a list item's marker and then the heading's first line,
 *  `x` and the break's backslash: a heading written inside its item, in a quote and a sublist
 *  too. A heading written after a bare marker starts a line of its own. */
function headingsOnMarkerLines(markdown: string): number {
  return markdown.match(/^[> ]*(?:[-*+]|\d+[.)]) x\\$/gm)?.length ?? 0;
}

/** How many of `items` hold an empty paragraph first and a heading of level 1 or 2 second. */
function headingItemCount(items: readonly Item[]): number {
  return items.filter(
    ({ blocks: [first, second] }) =>
      first?.tag === "p" && first.inline?.length === 0 && /^h[12]$/.test(second?.tag ?? "")
  ).length;
}

/** Each `li` the editor draws, as its child elements in order, with its label: the text of the
 *  paragraph before the editor's top-level element it is in. ProseMirror's own nodes after an
 *  atom that ends a text block and in an empty one, an `img` and a `br` of its own class, hold
 *  nothing of the document and are left out. */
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

/** Holds the items the editor draws `when` to the fixture's parse, softly, so a failing run
 *  names every case whose items moved: as many items that hold an empty paragraph and then a
 *  heading as the corpus file holds, and under each case's label the blocks of each item the
 *  parse holds there. */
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

/** Writes a priority of alice's whose description is the corpus file, opens its page on `page`
 *  at the desktop size, waits for the editor to draw every list item, and answers the editor and
 *  a read of the stored description. */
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
  await page.setViewportSize(DESKTOP);
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor.locator("li")).toHaveCount(ITEMS.length);
  return { editor, stored };
}

/** Rewrites `WORD` in the description's last paragraph with the editor's own keys and leaves the
 *  editor, which writes the description at once, and answers the stored text once it holds the
 *  typed word. The text goes on the row's report too, so a failing run shows what was stored. */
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
  await expect.poll(stored).toContain(TYPED);
  const written = await stored();
  await test.info().attach("stored description", { body: written, contentType: "text/plain" });
  return written;
}

// The text the live editor writes: Go and the browser's parser each read it as the corpus file
// with the one word changed, and writing it changed nothing the editor holds. The reads are soft,
// so a run against a writer that moves the headings out shows each reader's answer.
// SLOW(>=2s): a priority written, its page read, a write awaited, two Go renderings and a bun parse.
test("live getMarkdown keeps item headings and editor filler", async ({ browser }) => {
  await withAlice(browser, async (page) => {
    const soft = expect.configure({ soft: true });
    const { editor, stored } = await openDescription(page, "Headings in list items");
    expectItems(await drawnItems(editor), "as the page opens");
    // Drawn from its markdown: the save below writes `getMarkdown()`, where a description drawn
    // from the server's tree writes nothing.
    await expect(page.getByText(UNREADABLE)).toHaveCount(0);

    const written = await rewriteWord(page, editor, stored);
    const [goWritten, goExpected] = await Promise.all(
      [written, EDITED_MARKDOWN].map(
        async (markdown) => (await markdownRoundTrip({ markdown })).markdown
      )
    );
    // Go's rendering of the expected text holds every heading on its item's marker line, so the
    // equality below cannot pass on two readings that both moved the headings out.
    expect(headingsOnMarkerLines(goExpected), "Go's headings on their items' marker lines").toBe(
      HEADING_ITEMS
    );
    soft(goWritten, "Go's reading of the stored text").toBe(goExpected);
    soft(headingsOnMarkerLines(written), "the stored headings on their items' marker lines").toBe(
      HEADING_ITEMS
    );
    soft(bare(engineDocument(written)), "the browser parser's reading of the stored text").toEqual(
      bare(EDITED_DOC)
    );

    expectItems(await drawnItems(editor), "after the save");
  });
});

// A person's save, drawn again from the store: each item still holds its empty paragraph and its
// heading, as the browser's parser reads the stored text.
// SLOW(>=2s): a priority written, its page read, a write awaited and the page read again.
// @pr: The list item heading family's row on the lane: a person's save of a priority description keeps each heading in its item.
test("priority save keeps heading inside its item @pr", async ({ browser }) => {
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
