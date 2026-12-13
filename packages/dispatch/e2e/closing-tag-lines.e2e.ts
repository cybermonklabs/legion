/** A paragraph line after a hard break that starts with a closing tag with spaces after its slash
 *  (`</ div>`, `</ meta>`) is text: no reader opens a block of HTML on it, so each write Dispatch
 *  stores keeps it, and the server and the page read it back as plain `x`, a hard break and the
 *  line's exact text. The writes are a priority's description saved by the live editor
 *  (`web/src/features/priorities/PriorityDescription.tsx`, `save`), a document uploaded through the
 *  API, and an agent's doc-edit inserts. Beside the later lines stand the same line texts as a
 *  paragraph's first line, the first-line controls, through the same writes.
 *
 *  The description is seeded in the seed form of the inventory
 *  `packages/proof-editor/tests/fixtures/inline-unicode-boundaries.json`: every character a
 *  hexadecimal numeric character reference and the hard break a backslash before a line feed, so
 *  the seed reads as its paragraphs whatever a writer would spell, and only the live editor's
 *  save writes the lines. The upload and the inserts send each later line as a writer spells it, a
 *  backslash and a line feed before the raw line, and each first-line control as a writer shields
 *  a first line, its `<` after a backslash, a spelling no reader opens a block of HTML on.
 *
 *  @stack real the server stores each write or refuses it, reads each stored text into the tree it
 *  serves (`Dispatch-Trees: 1`), and the page draws the stored text after a reload
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import {
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  editArtifact,
  endPriority,
  getArtifactText,
  listPriorities,
} from "./api";
import { documentEditor, placeCaretAtEnd } from "./editor";
import { durableSource } from "./room-residency";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

/** The line texts: a closing tag with a space after its slash, alone, before a space and a word,
 *  and unclosed before a word. */
const LINES = ["</ div>", "</ div> x", "</ div x", "</ meta>", "</ meta> x"] as const;

/** A piece of a paragraph as a reader reads it: text, a hard break, inline HTML by its value, or
 *  anything else by its name. */
type Piece =
  | { readonly text: string }
  | { readonly hardbreak: true }
  | { readonly html: string }
  | { readonly other: string };

/** A top-level block as a reader reads it: its kind, and a paragraph's pieces. */
interface Block {
  readonly block: string;
  readonly pieces: readonly Piece[];
}

/** A paragraph a row writes: its name, its pieces, its seed and its spelling as a writer writes
 *  it. */
interface Paragraph {
  readonly name: string;
  readonly pieces: readonly Piece[];
  readonly seed: string;
  readonly written: string;
}

/** Each code point of `text` as a hexadecimal numeric character reference. */
function referenced(text: string): string {
  return [...text]
    .map((char) => `&#x${(char.codePointAt(0) ?? 0).toString(16).toUpperCase()};`)
    .join("");
}

/** Plain `x`, a hard break, and each line. */
const LATER: readonly Paragraph[] = LINES.map((line) => ({
  name: `x, a hard break, ${line}`,
  pieces: [{ text: "x" }, { hardbreak: true }, { text: line }],
  seed: `${referenced("x")}\\\n${referenced(line)}`,
  written: `x\\\n${line}`,
}));

/** Each line as a paragraph's first and only line, written with a backslash before its `<`. */
const FIRST: readonly Paragraph[] = LINES.map((line) => ({
  name: `first line ${line}`,
  pieces: [{ text: line }],
  seed: referenced(line),
  written: `\\${line}`,
}));

const PARAGRAPHS = [...LATER, ...FIRST];

/** The word the description's last paragraph holds, and the letter the person types after it. */
const WORD = "her";
const TYPED = "e";

/** The line a page draws under a description the server's parser does not take whole
 *  (`NOT_MARKDOWN`, `PriorityDescription.tsx`). */
const UNREADABLE = "Dispatch cannot read this description as markdown";

/** The desktop size each row opens its page at: 1440 by 900 px. */
const WIDE = { height: 900, width: 1440 } as const;

/** The header that asks the server for the tree it reads a stored text into. */
const TREES = { "Dispatch-Trees": "1" } as const;

/** `paragraphs` as the blocks a reader must read. */
function blocksOf(paragraphs: readonly Paragraph[]): Block[] {
  return paragraphs.map(({ pieces }) => ({ block: "paragraph", pieces }));
}

/** A plain paragraph of `text`. */
function plain(text: string): Block {
  return { block: "paragraph", pieces: [{ text }] };
}

/** The pieces of `node`, a block of a tree the server served, adjacent texts joined; a marked text
 *  names its marks, so no mark passes for text. */
function treePieces(node: DocumentJSON): Piece[] {
  const pieces: Piece[] = [];
  for (const child of node.content ?? []) {
    const last = pieces.at(-1);
    if (child.type === "text" && (child.marks ?? []).length === 0) {
      if (last !== undefined && "text" in last) {
        pieces[pieces.length - 1] = { text: last.text + (child.text ?? "") };
      } else {
        pieces.push({ text: child.text ?? "" });
      }
    } else if (child.type === "text") {
      pieces.push({ other: `text under ${(child.marks ?? []).map(({ type }) => type).join(" ")}` });
    } else if (child.type === "hardbreak") {
      pieces.push({ hardbreak: true });
    } else if (child.type === "html") {
      pieces.push({ html: String(child.attrs?.value ?? "") });
    } else {
      pieces.push({ other: child.type });
    }
  }
  return pieces;
}

/** Each top-level block of `tree` as a reader reads it. */
function treeBlocks(tree: DocumentJSON | undefined): Block[] {
  return (tree?.content ?? []).map((block) => ({ block: block.type, pieces: treePieces(block) }));
}

/** Each paragraph `paragraphs` matches, as the page draws it: its text, a hard break
 *  (`br[data-type="hardbreak"]`) and inline HTML (`[data-type="html"]`) as pieces, an element of a
 *  mark by its tag, and the spans around text passed through. ProseMirror's own `br` and `img` at
 *  a block's end and text in `contenteditable="false"` chrome stand for nothing in the document. */
function drawnBlocks(paragraphs: Locator): Promise<Block[]> {
  return paragraphs.evaluateAll((elements) =>
    elements.map((element) => {
      const pieces: (
        | { text: string }
        | { hardbreak: true }
        | { html: string }
        | { other: string }
      )[] = [];
      const walk = (parent: Node): void => {
        for (const node of parent.childNodes) {
          const last = pieces.at(-1);
          if (node.nodeType === Node.TEXT_NODE) {
            const text = node.textContent ?? "";
            if (text === "") continue;
            if (last !== undefined && "text" in last) last.text += text;
            else pieces.push({ text });
          } else if (node instanceof HTMLElement) {
            if (node.dataset.type === "html") pieces.push({ html: node.textContent ?? "" });
            else if (node instanceof HTMLBRElement) {
              if (node.dataset.type === "hardbreak") pieces.push({ hardbreak: true });
            } else if (
              node.getAttribute("contenteditable") === "false" ||
              node.classList.contains("ProseMirror-separator")
            ) {
              // Chrome, or ProseMirror's own filler: nothing of the document.
            } else if (node.tagName === "SPAN") walk(node);
            else {
              pieces.push({ other: node.tagName.toLowerCase() });
              walk(node);
            }
          }
        }
      };
      walk(element);
      return { block: "paragraph", pieces };
    })
  );
}

/** Holds `read` to `expected`, softly, block by block, so a failing run names every paragraph
 *  `reader` reads otherwise. */
function expectBlocks(
  read: readonly Block[],
  expected: readonly Block[],
  names: readonly string[],
  reader: string
): void {
  const soft = expect.configure({ soft: true });
  soft(read, `the blocks of ${reader}`).toHaveLength(expected.length);
  for (const [at, block] of expected.entries()) {
    soft(read[at], `${names[at] ?? `block ${at + 1}`}: ${reader}`).toEqual(block);
  }
}

/** Attaches `body` to the row's report as `name`: text as it is, anything else as JSON. */
async function attach(name: string, body: unknown): Promise<void> {
  await test
    .info()
    .attach(
      name,
      typeof body === "string"
        ? { body, contentType: "text/plain" }
        : { body: JSON.stringify(body, null, 2), contentType: "application/json" }
    );
}

/** What one write answered: taken, or refused with the server's answer. */
type Outcome = { readonly taken: true } | { readonly refused: string };

/** Runs `write` and answers whether the server took it, with a refusal's own words. */
async function outcomeOf(write: () => Promise<unknown>): Promise<Outcome> {
  try {
    await write();
    return { taken: true };
  } catch (error) {
    return { refused: error instanceof Error ? error.message : String(error) };
  }
}

/** The priority `id` as the server answers it, with the tree it reads its description into. */
async function priorityOf(id: string) {
  const { priorities } = await listPriorities({}, { headers: TREES });
  return priorities?.find((one) => one.id === id);
}

/** Opens `path` signed in as alice on `page`, reloads it once the document editor draws
 *  `count` paragraphs, and answers the paragraphs it draws then. */
async function drawnAfterReload(page: Page, path: string, count: number): Promise<Block[]> {
  await page.setViewportSize(WIDE);
  await page.goto(path);
  const paragraphs = documentEditor(page).locator(":scope > p");
  await expect(paragraphs).toHaveCount(count);
  await page.reload();
  await expect(paragraphs).toHaveCount(count);
  return drawnBlocks(paragraphs);
}

// The live editor's save of a description that holds each paragraph, seeded so that both readers
// read the seed as the paragraphs before anything is written: one letter typed in the last
// paragraph, PriorityDescription's own save, then the server's reading of the stored text and the
// page's drawing after a reload each hold every paragraph as plain `x`, a hard break and the line,
// or the line alone.
// SLOW(>=2s): a priority written, drawn, typed into, saved, read by the server and drawn again.
test("priority description save keeps closing-tag lines after a hard break as text", async ({
  browser,
}) => {
  const description = `${[...PARAGRAPHS.map(({ seed }) => seed), WORD].join("\n\n")}\n`;
  const names = [...PARAGRAPHS.map(({ name }) => name), "the typed paragraph"];
  const seeded = [...blocksOf(PARAGRAPHS), plain(WORD)];
  const typed = [...blocksOf(PARAGRAPHS), plain(`${WORD}${TYPED}`)];
  const { id } = await createPriority({
    description,
    owner: "alice",
    title: "Closing-tag lines saved",
  });
  try {
    await withAlice(browser, async (page) => {
      const writes: { status: number; body: string }[] = [];
      page.on("response", async (response) => {
        const request = response.request();
        if (request.method() === "PATCH" && response.url().includes(`/api/v1/priorities/${id}`)) {
          writes.push({ body: await response.text().catch(() => ""), status: response.status() });
        }
      });

      const seed = await priorityOf(id);
      await attach("the server's tree of the seed", seed?.description_tree);
      expectBlocks(
        treeBlocks(seed?.description_tree as DocumentJSON | undefined),
        seeded,
        names,
        "the server's reading of the seed"
      );

      await page.setViewportSize(WIDE);
      await page.goto(`/priorities/${id}`);
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      const paragraphs = editor.locator(":scope > p");
      await expect(paragraphs).toHaveCount(seeded.length);
      await expect(page.getByText(UNREADABLE)).toHaveCount(0);
      expectBlocks(await drawnBlocks(paragraphs), seeded, names, "the page's drawing of the seed");

      await placeCaretAtEnd(editor);
      await page.keyboard.type(TYPED);
      await expect(paragraphs.last()).toHaveText(`${WORD}${TYPED}`);
      await editor.blur();
      let stored = "";
      await expect
        .poll(
          async () => {
            stored = (await priorityOf(id))?.description ?? "";
            return stored.trimEnd().endsWith(`${WORD}${TYPED}`);
          },
          { message: "the stored description ends in the typed word" }
        )
        .toBe(true);
      await attach("the description's writes", writes);
      await attach("stored description", stored);

      const saved = await priorityOf(id);
      await attach("the server's tree of the stored description", saved?.description_tree);
      expect
        .soft(saved?.description_tree_exact, "the server's parser takes the stored text whole")
        .toBe(true);
      expectBlocks(
        treeBlocks(saved?.description_tree as DocumentJSON | undefined),
        typed,
        names,
        "the server's reading of the stored description"
      );

      await page.reload();
      await expect(paragraphs.last()).toHaveText(`${WORD}${TYPED}`);
      await expect(page.getByText(UNREADABLE)).toHaveCount(0);
      expectBlocks(
        await drawnBlocks(paragraphs),
        typed,
        names,
        "the page's drawing after a reload"
      );
    });
  } finally {
    await endPriority(id);
  }
});

// An upload of a document that holds the later lines, and one that holds the first-line controls,
// each stored with no refusal; the server's reading of each stored text and the page's drawing of
// each document after a reload hold every paragraph.
// SLOW(>=2s): an issue and two documents written, each room left to unload, then read and drawn.
test("an uploaded document keeps closing-tag lines after a hard break as text", async ({
  browser,
}) => {
  test.setTimeout(10 * 60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Context.",
    title: "Closing-tag lines uploaded",
  });
  const uploads = [
    { name: "later-lines.md", paragraphs: LATER },
    { name: "first-lines.md", paragraphs: FIRST },
  ];
  const outcomes: {
    name: string;
    content: string;
    outcome: Outcome;
    stored?: { readonly id: string; readonly slug: string };
  }[] = [];
  for (const { name, paragraphs } of uploads) {
    const content = `${paragraphs.map(({ written }) => written).join("\n\n")}\n`;
    let stored: { readonly id: string; readonly slug: string } | undefined;
    const outcome = await outcomeOf(async () => {
      const { artifact } = await createIssueArtifact(issue.key, { content, name });
      stored = { id: artifact.id, slug: artifact.slug };
    });
    outcomes.push({ content, name, outcome, stored });
  }
  await attach("each upload and what the server answered", outcomes);
  expect
    .soft(
      outcomes.map(({ name, outcome }) => ({ name, outcome })),
      "every upload is stored with no refusal"
    )
    .toEqual(uploads.map(({ name }) => ({ name, outcome: { taken: true } })));

  for (const [at, { name, paragraphs }] of uploads.entries()) {
    const stored = outcomes[at]?.stored;
    if (stored === undefined) continue;
    const { id, slug } = stored;
    const names = paragraphs.map((paragraph) => paragraph.name);
    await attach(`${name}: the source of the server's read`, await durableSource(id));
    const text = await getArtifactText(id, { headers: TREES });
    await attach(`${name}: the stored text`, text.markdown);
    await attach(`${name}: the server's tree`, text.markdown_tree);
    expectBlocks(
      treeBlocks(text.markdown_tree as DocumentJSON | undefined),
      blocksOf(paragraphs),
      names,
      `the server's reading of ${name}`
    );
    await withAlice(browser, async (page) => {
      expectBlocks(
        await drawnAfterReload(page, `/issues/${issue.key}/artifacts/${slug}`, paragraphs.length),
        blocksOf(paragraphs),
        names,
        `the page's drawing of ${name} after a reload`
      );
    });
  }
});

// An agent's doc-edit insert of each paragraph, one write each, at the end of an issue's spec, each
// stored with no refusal; the server's reading of the spec and the page's drawing of it after a
// reload hold every paragraph after the spec's own.
// SLOW(>=2s): an issue written, ten inserts, the room left to unload, then read and drawn.
test("an agent's doc-edit inserts keep closing-tag lines after a hard break as text", async ({
  browser,
}) => {
  test.setTimeout(5 * 60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Context.",
    title: "Closing-tag lines inserted",
  });
  const outcomes: { name: string; markdown: string; outcome: Outcome }[] = [];
  for (const { name, written } of PARAGRAPHS) {
    const outcome = await outcomeOf(() =>
      editArtifact(
        issue.primary_artifact_id,
        { ops: [{ after: "end", markdown: written, op: "insert" }] },
        { as: "agent" }
      )
    );
    outcomes.push({ markdown: written, name, outcome });
  }
  await attach("each insert and what the server answered", outcomes);
  expect
    .soft(
      outcomes.map(({ name, outcome }) => ({ name, outcome })),
      "every insert is stored with no refusal"
    )
    .toEqual(PARAGRAPHS.map(({ name }) => ({ name, outcome: { taken: true } })));

  const taken = PARAGRAPHS.filter((_, at) => "taken" in (outcomes[at]?.outcome ?? {}));
  const names = ["the spec's own paragraph", ...taken.map(({ name }) => name)];
  const expected = [plain("Context."), ...blocksOf(taken)];
  await attach("the source of the server's read", await durableSource(issue.primary_artifact_id));
  const text = await getArtifactText(issue.primary_artifact_id, { headers: TREES });
  await attach("the stored spec", text.markdown);
  await attach("the server's tree of the spec", text.markdown_tree);
  expectBlocks(
    treeBlocks(text.markdown_tree as DocumentJSON | undefined),
    expected,
    names,
    "the server's reading of the spec"
  );
  await withAlice(browser, async (page) => {
    expectBlocks(
      await drawnAfterReload(page, `/issues/${issue.key}`, expected.length),
      expected,
      names,
      "the page's drawing of the spec after a reload"
    );
  });
});
