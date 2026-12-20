/** Reads of the live and read-only editors used by the task-form rows, in the pages a group of
 *  those rows shares (`taskFormPages`). */
import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createPriority } from "../api";
import { connectedDot, documentEditor } from "../editor";
import { keptRewrites } from "../kept-assets";
import { pauseClock } from "../page-clock";
import { navigateInApp } from "../sends";
import { type Browser, expect, type Locator, type Page, type Route } from "../test";
import { keepDocumentView } from "../unread-caret";
import { asUser } from "../users";
import { type Entry, type Node, walk } from "./readings";
/** Read the actual EditorView retained by Chromium's bound selectionchange listener. */
export async function editorTree(page: Page): Promise<Node> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as
      | { state: { doc: { toJSON(): Node } } }
      | undefined;
    if (view === undefined) throw new Error("keepDocumentView retained no editor");
    return view.state.doc.toJSON();
  });
}

/** Each script a task-form page asks for, with its setMarkdown call sites sent through the
 *  `__taskFormMarkdown` getter: an `/assets/` chunk once for the whole worker (`keptRewrites`). */
const markedChunk = keptRewrites((source) => {
  let sites = 0;
  const code = source.replace(/\.setMarkdown\(/g, () => {
    sites++;
    return '["__taskFormMarkdown"](';
  });
  return { code, sites };
});

/** Capture the receiver of an actual setMarkdown call without replacing the parser or its result.
 *  Dispose of the chunk rewrite route once the page has retained that receiver. */
export async function keepMarkdownHandle(
  page: Page
): Promise<{ sites: () => number; dispose: () => Promise<void> }> {
  let sites = 0;
  await page.addInitScript(() => {
    Object.defineProperty(Object.prototype, "__taskFormMarkdown", {
      configurable: true,
      get(this: MarkdownHandle) {
        window.__taskFormHandle = this;
        return this.setMarkdown;
      },
    });
  });
  const pattern = /\.js(\?|$)/;
  const rewrite = async (route: Route): Promise<void> => {
    const chunk = await markedChunk(route);
    sites += chunk.sites;
    await route.fulfill(chunk.answer);
  };
  await page.route(pattern, rewrite);
  return { dispose: () => page.unroute(pattern, rewrite), sites: () => sites };
}

interface MarkdownHandle {
  /** The live editor's ProseMirror view, which a destroyed editor still answers. */
  readonly view: { readonly isDestroyed: boolean };
  setAccess(access: "read" | "edit"): void;
  setDocumentJSON(tree: Node): void;
  setMarkdown(markdown: string): void;
}
declare global {
  interface Window {
    __taskFormHandle?: MarkdownHandle;
  }
}

/** The pages one group of task-form rows reads in, each opened by the first row that reads it,
 *  from that row's `browser`, so that row's time holds the load, and kept for the group's later
 *  rows: `editor`, a priority page whose writable Description keeps its live editor's
 *  `setMarkdown` receiver (`openMarkdownEditor`), and `issue`, where each row opens an issue's
 *  spec by in-app navigation (`openIssueSpec`). Each is in a context of its own signed in as
 *  alice, as a row's one page was: the tabs of one context speak to each other over the sign-in
 *  channel (`SignInChannel`), and the editor page's clock stands still. A group is one worker's
 *  rows in order, so no two rows open a page at once. */
export interface TaskFormPages {
  editor(browser: Browser): Promise<Page>;
  issue(browser: Browser): Promise<Page>;
  /** Closes the context of each page that was opened. */
  close(): Promise<void>;
}

/** A group's pages, none of them open yet. A page is kept only once it is open, so a row whose
 *  open failed leaves the next one to open the page anew. */
export function taskFormPages(): TaskFormPages {
  let editor: Page | undefined;
  let issue: Page | undefined;
  return {
    async close() {
      await editor?.context().close();
      await issue?.context().close();
    },
    async editor(browser) {
      if (editor === undefined) {
        const page = await (await asUser(browser, "alice")).newPage();
        await openMarkdownEditor(page);
        editor = page;
      }
      return editor;
    },
    async issue(browser) {
      if (issue === undefined) {
        const page = await (await asUser(browser, "alice")).newPage();
        const start = await createIssue({ force: true, project: "FORM", title: "Task form pages" });
        await page.goto(`/issues/${start.key}/spec`);
        await expect(documentEditor(page)).toBeEditable();
        await expect(connectedDot(page)).toHaveText("connected");
        issue = page;
      }
      return issue;
    },
  };
}

/** The priority page's writable Description, which `readWithSetMarkdown` draws in. */
export function descriptionEditor(page: Page): Locator {
  return page.getByRole("textbox", { exact: true, name: "Description" });
}

/** The writable Description mounts the same live editor that loads its text with setMarkdown.
 *  Its page clock stands still once the editor is open (`pauseClock`): what a row draws in it is
 *  never written back, since the write waits for the typing to rest (`SAVE_AFTER_MS`) on a page
 *  timer, and so the server's answer to one row's text is never drawn over the next row's. */
async function openMarkdownEditor(page: Page): Promise<void> {
  const { dispose, sites } = await keepMarkdownHandle(page);
  await page.clock.install();
  const priority = await createPriority({
    description: fixture("paragraphs").markdown,
    owner: "alice",
    title: "Task form parser",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = descriptionEditor(page);
  await expect(editor).toBeEditable();
  await expect.poll(() => page.evaluate(() => window.__taskFormHandle !== undefined)).toBe(true);
  await dispose();
  expect(sites(), "an actual setMarkdown call site was instrumented").toBeGreaterThan(0);
  await keepDocumentView(page, editor);
  await pauseClock(page);
}

/** Loads `entry` with setMarkdown into the group's writable Description, from the text the
 *  priority was made with, which a page opened for the entry alone starts from; with `latest`,
 *  then draws that tree read-only, as a page that shows the latest or a stored version draws its
 *  reading (`setDocumentJSON`), and reads it back. The handle must still be the live editor's,
 *  the one whose view the tree is read from: setMarkdown and setAccess return without a word on
 *  a destroyed editor (`constructProofEditor`'s handle, packages/proof-editor/src/lib.ts), which
 *  would leave a row reading whatever an earlier row drew. */
export async function readWithSetMarkdown(
  page: Page,
  entry: Entry,
  latest?: Node
): Promise<{
  tree: Node;
  refusal?: string;
  readOnly?: { tree: Node; visible_text: string };
}> {
  const editor = descriptionEditor(page);
  const refusal = await page.evaluate(
    ({ markdown, start }) => {
      const handle = window.__taskFormHandle;
      if (handle === undefined) throw new Error("the page retained no live editor handle");
      if (handle.view.isDestroyed) throw new Error("the Description's editor was destroyed");
      if (handle.view !== (window.__unreadCaretView as unknown)) {
        throw new Error("the Description's editor is not the one whose view the row reads");
      }
      handle.setAccess("edit");
      handle.setMarkdown(start);
      try {
        handle.setMarkdown(markdown);
        return undefined;
      } catch (error) {
        return String(error);
      }
    },
    { markdown: entry.markdown, start: fixture("paragraphs").markdown }
  );
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const tree = await editorTree(page);
  let readOnly: { tree: Node; visible_text: string } | undefined;
  if (latest !== undefined) {
    await page.evaluate((tree) => {
      const handle = window.__taskFormHandle;
      if (handle === undefined) throw new Error("the page retained no live editor handle");
      handle.setAccess("read");
      handle.setDocumentJSON(tree);
    }, latest);
    await expect(editor).toHaveAttribute("contenteditable", "false");
    readOnly = { tree: await editorTree(page), visible_text: await editor.innerText() };
  }
  return { readOnly, refusal, tree };
}

/** Opens issue `key`'s spec in the group's issue page by in-app navigation, and returns its
 *  document editor once that is the new issue's, as a fresh load's is: the editor and the
 *  connected status of the issue before it are gone, and the new document is editable and
 *  connected. */
export async function openIssueSpec(page: Page, key: string): Promise<Locator> {
  const left = "data-task-form-left";
  for (const before of [documentEditor(page), connectedDot(page)]) {
    await before.evaluateAll((elements, left) => {
      for (const element of elements) element.setAttribute(left, "");
    }, left);
  }
  await navigateInApp(page, `/issues/${key}/spec`);
  await expect(page).toHaveURL(`/issues/${key}/spec`);
  await expect(page.locator(`[${left}]`)).toHaveCount(0);
  const editor = documentEditor(page);
  await expect(editor).toBeEditable();
  await expect(connectedDot(page)).toHaveText("connected");
  return editor;
}

/** The form's box/state and following blocks must be drawn, not merely present in its source. */
export async function expectDrawn(editor: Locator, want: Node): Promise<void> {
  const tasks: Node[] = [];
  const words: string[] = [];
  walk(want, (node) => {
    if (node.type === "list_item" && typeof node.attrs?.checked === "boolean") tasks.push(node);
    if (node.type === "text") words.push(...(node.text ?? "").split(/\s+/).filter(Boolean));
  });
  const boxes = editor.locator('li[data-item-type="task"]');
  await expect(boxes).toHaveCount(tasks.length);
  for (const [index, task] of tasks.entries()) {
    const item = boxes.nth(index);
    await expect(item).toHaveAttribute("data-checked", String(task.attrs?.checked));
    const box = item.locator(':scope > input[type="checkbox"]');
    await expect(box).toBeVisible();
    if (task.attrs?.checked) await expect(box).toBeChecked();
    else await expect(box).not.toBeChecked();
    // Decorations are widgets, not document blocks. Every other direct child must be the
    // corresponding block inside this task, not a matching descendant of a later block.
    const blocks = item.locator(":scope > :not(.ProseMirror-widget)");
    await expect(blocks).toHaveCount(task.content?.length ?? 0);
    for (const [child, node] of (task.content ?? []).entries()) {
      const selector = blockElement(node);
      await expect
        .poll(
          () =>
            blocks.nth(child).evaluate((element, selector) => element.matches(selector), selector),
          { message: `task ${index + 1}, child ${child + 1} draws ${node.type} inside its li` }
        )
        .toBe(true);
    }
  }
  for (const word of words) await expect(editor).toContainText(word);
}

/** The element each block's schema or editor node view draws at its place in a task. */
function blockElement(node: Node): string {
  switch (node.type) {
    case "paragraph":
      return "p";
    case "heading":
      return `h${node.attrs?.level ?? 1}`;
    case "bullet_list":
      return "ul";
    case "ordered_list":
      return "ol";
    case "blockquote":
      return "blockquote";
    case "table":
      return "table, .tableWrapper";
    case "code_block":
      return "pre, .proof-code-block";
    case "hr":
      return "hr";
    case "footnote_definition":
      return 'dl[data-type="footnote_definition"]';
    default:
      return `[data-proof-block-type="${node.type}"]`;
  }
}

interface DomNode {
  readonly tag: string;
  readonly attributes: Record<string, string>;
  readonly children: readonly (DomNode | string)[];
}

/** Read the version's actual DOM, including wordless blocks and their containing task items. */
export function domTree(editor: Locator): Promise<DomNode> {
  return editor.evaluate((root) => {
    const read = (element: Element): DomNode => ({
      tag: element.localName,
      attributes: Object.fromEntries(
        Array.from(element.attributes, ({ name, value }) => [name, value])
      ),
      children: Array.from(element.childNodes).flatMap<DomNode | string>((child) =>
        child instanceof Element
          ? [read(child)]
          : child.nodeType === 3
            ? [child.textContent ?? ""]
            : []
      ),
    });
    return read(root);
  });
}
