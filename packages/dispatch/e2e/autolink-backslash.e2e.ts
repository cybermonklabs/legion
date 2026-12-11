/** A link whose text is its own address, which the live editor's `getMarkdown()` writes as an
 *  autolink `<…>`. CommonMark reads no escape inside an autolink, so a backslash the writer
 *  escapes there is one more backslash in the address every reader reads. A priority's
 *  description is the one page that stores `getMarkdown()`
 *  (`web/src/features/priorities/PriorityDescription.tsx`, `save`), so each row loads its tree
 *  into that editor with `setDocumentJSON`, which runs no parser, through the handle a browser
 *  check reaches the live editor by (`window.__dispatchEditorHandles`,
 *  `web/src/features/doc/editor.ts`).
 *
 *  The addresses are `https://x.y/a\` (a backslash before the autolink's closing `>`),
 *  `https://x.y/a\b`, `https://x.y/a\\b`, `https://x.y/a\*b` (a backslash before ASCII
 *  punctuation) and the control `https://x.y/a`, each after the text `see ` in a paragraph and
 *  alone in the body cell of a one-column table. The live editor's writing of each row must read
 *  back as the link, its address and its text both the row's address, to the browser's engine and
 *  to Go's reader of an uploaded document, and the description's save and a reload must keep that
 *  writing byte for byte.
 *
 *  @stack real each row saves the description through the page and reads back what the server
 *  stored, uploads the editor's writing as a document and reads the tree the server's reader
 *  stored for it, and draws the description again from the store after a reload
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type {} from "../web/src/features/doc/editor";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import { engineDocument } from "./read-back";
import { expect, type Locator, test } from "./test";

/** The addresses of the rows: one backslash at the end, one before a letter, two before a letter,
 *  one before ASCII punctuation, and the control, which holds none. */
const ADDRESSES = [
  "https://x.y/a\\",
  "https://x.y/a\\b",
  "https://x.y/a\\\\b",
  "https://x.y/a\\*b",
  "https://x.y/a",
] as const;

/** The desktop size each row opens the priority's page at: 1440 by 900 px. */
const WIDE = { height: 900, width: 1440 } as const;

/** The attributes of each cell of a row's table: one column and one row wide, with no width and
 *  no alignment, as Go's reader gives a cell of a table with no alignment written. */
const CELL_ATTRS = { colspan: 1, rowspan: 1, colwidth: null, alignment: null } as const;

/** Where a row's link stands: after the text `see ` in the document's one paragraph, or alone in
 *  the body cell of a one-column table whose header cell holds the text `h`. Each names the nodes
 *  from the document down to the link's text block and the text before the link there, as
 *  `linksOf` reads them, and builds the row's tree around the link. */
const CONTEXTS = {
  paragraph: {
    before: "see ",
    block: "doc > paragraph",
    tree: (link: DocumentJSON): DocumentJSON => ({
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "see " }, link] }],
    }),
  },
  table: {
    before: "",
    block: "doc > table > table_row > table_cell > paragraph",
    tree: (link: DocumentJSON): DocumentJSON => ({
      type: "doc",
      content: [
        {
          type: "table",
          content: [
            {
              type: "table_header_row",
              content: [
                {
                  type: "table_header",
                  attrs: CELL_ATTRS,
                  content: [{ type: "paragraph", content: [{ type: "text", text: "h" }] }],
                },
              ],
            },
            {
              type: "table_row",
              content: [
                {
                  type: "table_cell",
                  attrs: CELL_ATTRS,
                  content: [{ type: "paragraph", content: [link] }],
                },
              ],
            },
          ],
        },
      ],
    }),
  },
} as const;

/** A link of a tree, read the one way every reader's tree is read here: the types of the nodes
 *  from the document down to the text block that holds it, the text of that block before the link
 *  and after it, and the link's address and its text. */
interface LinkRead {
  readonly block: string;
  readonly before: string;
  readonly href: unknown;
  readonly text: string;
  readonly after: string;
}

/** Every link of `tree`, in document order, as `LinkRead` reads it. A text block is a node any of
 *  whose children is text. In it, a run of nodes under one link mark, to one address under one
 *  title, is one link, since a reader may hold a link's text in more than one text node. */
function linksOf(tree: DocumentJSON, above: readonly string[] = []): LinkRead[] {
  const path = [...above, tree.type];
  const children = tree.content ?? [];
  if (!children.some((child) => child.type === "text")) {
    return children.flatMap((child) => linksOf(child, path));
  }
  // What each child shows: a text node its text, and any other node its type in brackets, so a
  // break or a picture beside a link is read as something rather than as nothing.
  const pieces = children.map((child) =>
    child.type === "text" ? (child.text ?? "") : `[${child.type}]`
  );
  const marks = children.map((child) => child.marks?.find((mark) => mark.type === "link"));
  const reads: LinkRead[] = [];
  let start = 0;
  while (start < children.length) {
    const link = marks[start];
    let end = start + 1;
    if (link !== undefined) {
      while (
        end < children.length &&
        marks[end] !== undefined &&
        marks[end]?.attrs?.href === link.attrs?.href &&
        marks[end]?.attrs?.title === link.attrs?.title
      ) {
        end += 1;
      }
      reads.push({
        block: path.join(" > "),
        before: pieces.slice(0, start).join(""),
        href: link.attrs?.href,
        text: pieces.slice(start, end).join(""),
        after: pieces.slice(end).join(""),
      });
    }
    start = end;
  }
  return reads;
}

/** Puts `value` on the row's report under `name`, a text as it is and anything else as JSON, so a
 *  run shows what each step wrote and read. */
async function record(name: string, value: unknown): Promise<void> {
  await test
    .info()
    .attach(
      name,
      typeof value === "string"
        ? { body: value, contentType: "text/plain" }
        : { body: JSON.stringify(value, null, 2), contentType: "application/json" }
    );
}

/** Waits for the description's editor to hold the server's text and for the browser check's
 *  handle on it. The editor takes the name `Description` only once it has taken the server's text
 *  in (`PriorityDescription.tsx`, `take` and the effect after it), and the handle is set as the
 *  editor is built, before that (`web/src/features/doc/editor.ts`, `createEditor`). */
async function heldEditor(editor: Locator): Promise<void> {
  await expect(editor).toBeVisible();
  await expect
    .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true), {
      message: "the description's editor has no test handle",
    })
    .toBe(true);
}

/** What the description's editor holds, read through the browser check's handle on it: its
 *  document, as ProseMirror writes it as JSON, and its `getMarkdown()`, which is what a save of
 *  the description writes (`PriorityDescription.tsx`, `save`). */
function editorState(
  editor: Locator
): Promise<{ readonly doc: DocumentJSON; readonly markdown: string }> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the description's editor has no test handle");
    return { doc: handle.view.state.doc.toJSON() as DocumentJSON, markdown: handle.getMarkdown() };
  });
}

/** The priority `id` as the server stores it, with the tree its reader reads the description into
 *  (`Dispatch-Trees: 1`). */
async function storedPriority(id: string) {
  const { priorities } = await listPriorities({}, { headers: { "Dispatch-Trees": "1" } });
  return priorities?.find((one) => one.id === id);
}

/** `markdown` uploaded as a new issue's spec, which the server's reader parses and stores, read
 *  back with the tree it stored (`Dispatch-Trees: 1`). */
async function uploadedDocument(markdown: string) {
  const issue = await createIssue({ project: "CORE", spec: markdown, title: "Read back" });
  return getArtifactText(issue.primary_artifact_id, { headers: { "Dispatch-Trees": "1" } });
}

// Each row loads its tree into the description's editor and takes `getMarkdown()` as the first
// writing (step 1); holds that writing to the link as the browser's engine reads it and as Go's
// reader stores it for an uploaded document (step 2); then leaves the editor, which saves the
// description, reloads the page, and holds the stored description and the reloaded editor's
// `getMarkdown()` to the first writing byte for byte (step 3). Each step's markdown and trees go
// on the row's report before its assertions, and the assertions on what the readers read and
// what the save kept are soft, so a run against a writer that doubles a backslash fails on each
// of them and still records every step.
for (const context of ["paragraph", "table"] as const) {
  for (const address of ADDRESSES) {
    // SLOW(>=2s): a priority written, its page read twice around a reload, a bun parse, a
    // document uploaded and read back, and a write awaited.
    test(`${context} ${address}: getMarkdown() reads back as the link and saves byte for byte`, async ({
      page,
    }) => {
      const soft = expect.configure({ soft: true });
      const { before, block, tree: around } = CONTEXTS[context];
      // A link whose text is its own address, under no title: what the live editor writes as an
      // autolink.
      const tree = around({
        type: "text",
        text: address,
        marks: [{ type: "link", attrs: { href: address, title: null } }],
      });
      const expected: LinkRead[] = [{ block, before, href: address, text: address, after: "" }];
      await record("the row's tree", tree);
      // The row's own tree reads as the row says it is, so a reader whose tree reads the same
      // read the row's link, and not a tree this reading cannot see into.
      expect(linksOf(tree), "the row's tree").toEqual(expected);

      await createProject({ key: "CORE", name: "Core" });
      const priority = await createPriority({ owner: "alice", title: `A link in a ${context}` });
      await page.setViewportSize(WIDE);
      await page.addInitScript(() => {
        window.__dispatchEditorHandles = new WeakMap();
      });
      await page.goto(`/priorities/${priority.id}`);
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      await heldEditor(editor);

      // Step 1. The reader is in the editor as the tree goes in, so leaving it below writes the
      // description at once. `setDocumentJSON` builds the tree with no parser, as a change of the
      // editor's document, which the description writes once the typing rests or the editor is
      // left.
      await editor.focus();
      await editor.evaluate((dom, json) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the description's editor has no test handle");
        handle.setDocumentJSON(json);
      }, tree);
      const loaded = await editorState(editor);
      const first = loaded.markdown;
      await record("step 1: getMarkdown()", first);
      await record("step 1: the editor's document", loaded.doc);
      expect(linksOf(loaded.doc), "the editor's document after setDocumentJSON").toEqual(expected);

      // Step 2.
      const engineTree = engineDocument(first);
      await record("step 2: the browser engine's tree of getMarkdown()", engineTree);
      const uploaded = await uploadedDocument(first);
      const goTree = uploaded.markdown_tree as DocumentJSON | undefined;
      await record("step 2: the uploaded document as Go stored it", {
        markdown: uploaded.markdown,
        markdown_tree: goTree,
      });
      soft(linksOf(engineTree), "the browser engine's reading of getMarkdown()").toEqual(expected);
      if (goTree === undefined) {
        throw new Error("the uploaded document's text answers no markdown_tree");
      }
      soft(linksOf(goTree), "Go's reading of getMarkdown() as an uploaded document").toEqual(
        expected
      );

      // Step 3.
      await editor.blur();
      await expect
        .poll(async () => (await storedPriority(priority.id))?.description ?? "", {
          message: "the description is never written",
        })
        .not.toBe("");
      const stored = await storedPriority(priority.id);
      await record("step 3: the stored description", {
        description: stored?.description,
        description_tree: stored?.description_tree,
        description_tree_exact: stored?.description_tree_exact,
      });
      await page.reload();
      await heldEditor(editor);
      await expect
        .poll(async () => (await editorState(editor)).markdown, {
          message: "the reloaded editor never holds the stored description",
        })
        .not.toBe("");
      const reloaded = await editorState(editor);
      await record("step 3: getMarkdown() after a reload", reloaded.markdown);
      await record("step 3: the editor's document after a reload", reloaded.doc);
      // The server's parser takes the stored text whole, so the reloaded editor takes it in as its
      // markdown and its `getMarkdown()` is the live writer's again, not a reading of Go's tree.
      expect(stored?.description_tree_exact, "the server takes the stored description whole").toBe(
        true
      );
      soft(stored?.description, "the stored description").toBe(first);
      soft(reloaded.markdown, "getMarkdown() after a reload").toBe(first);
    });
  }
}
