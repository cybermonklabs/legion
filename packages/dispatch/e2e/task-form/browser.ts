/** Reads of the live and read-only editors used by the task-form rows. */
import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { createPriority } from "../api";
import { expect, type Locator, type Page, type Route } from "../test";
import { keepDocumentView } from "../unread-caret";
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

/** A JS chunk the app served, as `keepMarkdownHandle` rewrote it: what `route.fulfill` answers the
 *  page, and how many setMarkdown call sites the rewrite replaced. */
interface RewrittenChunk {
  readonly answer: {
    readonly body: string;
    readonly headers: Record<string, string>;
    readonly status: number;
  };
  readonly sites: number;
  readonly cacheable: boolean;
}

/** Content-addressed `/assets/` chunks rewritten in this worker, by their full URL, so different
 *  stacks cannot share an answer. Keep the in-flight fetch too: two pages can ask for one chunk
 *  before either receives it. Redirects and refusals are not immutable chunks. */
const rewrittenChunks = new Map<string, Promise<RewrittenChunk>>();

/** Fetches and rewrites `route`'s script, releasing the response body once it has been copied. */
async function rewriteChunk(route: Route): Promise<RewrittenChunk> {
  const response = await route.fetch();
  try {
    let sites = 0;
    const body = (await response.text()).replace(/\.setMarkdown\(/g, () => {
      sites++;
      return '["__taskFormMarkdown"](';
    });
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    const status = response.status();
    return {
      answer: { body, headers, status },
      cacheable: status === 200 && response.url() === route.request().url(),
      sites,
    };
  } finally {
    await response.dispose();
  }
}

/** Shares only immutable asset fetches. A page whose peer closed during a shared fetch uses its
 *  own route rather than failing with the peer's request context (as `countedAsset` does). */
function rewrittenChunk(route: Route): Promise<RewrittenChunk> {
  const request = route.request();
  const url = request.url();
  if (request.method() !== "GET" || !new URL(url).pathname.startsWith("/assets/")) {
    return rewriteChunk(route);
  }
  const kept = rewrittenChunks.get(url);
  if (kept !== undefined) return kept.catch(() => rewriteChunk(route));
  const chunk = rewriteChunk(route);
  rewrittenChunks.set(url, chunk);
  const forget = () => {
    if (rewrittenChunks.get(url) === chunk) rewrittenChunks.delete(url);
  };
  void chunk.then((served) => {
    if (!served.cacheable) forget();
  }, forget);
  return chunk;
}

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
    const chunk = await rewrittenChunk(route);
    sites += chunk.sites;
    await route.fulfill(chunk.answer);
  };
  await page.route(pattern, rewrite);
  return { dispose: () => page.unroute(pattern, rewrite), sites: () => sites };
}

interface MarkdownHandle {
  setAccess(access: "read" | "edit"): void;
  setDocumentJSON(tree: Node): void;
  setMarkdown(markdown: string): void;
}
declare global {
  interface Window {
    __taskFormHandle?: MarkdownHandle;
  }
}

/** The writable Description mounts the same live editor and loads its text with setMarkdown. */
export async function loadWithSetMarkdown(
  page: Page,
  entry: Entry,
  latest?: Node
): Promise<{
  tree: Node;
  refusal?: string;
  readOnly?: { tree: Node; visible_text: string };
}> {
  const { dispose, sites } = await keepMarkdownHandle(page);
  // A priority's id comes from its title and is written once, so each entry names its own: a row
  // that runs two controls loads two editors in one database.
  const priority = await createPriority({
    description: fixture("paragraphs").markdown,
    owner: "alice",
    title: `Task form parser ${entry.name}`,
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toBeEditable();
  await expect.poll(() => page.evaluate(() => window.__taskFormHandle !== undefined)).toBe(true);
  await dispose();
  expect(sites(), "an actual setMarkdown call site was instrumented").toBeGreaterThan(0);
  await keepDocumentView(page, editor);
  const refusal = await page.evaluate((markdown) => {
    const handle = window.__taskFormHandle;
    if (handle === undefined) throw new Error("the page retained no live editor handle");
    try {
      handle.setMarkdown(markdown);
      return undefined;
    } catch (error) {
      return String(error);
    }
  }, entry.markdown);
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
