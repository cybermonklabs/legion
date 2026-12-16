/**
 * The comparison's headless editor against the real one. Each case of the sample the browser
 * check names in `DISPATCH_EDITOR_SAMPLE` (`zz-compare/browser-sample.json`, which
 * `zz-compare/browser-sample.ts` writes from a comparison run) opens its text as a spec of its
 * own, puts the caret or selection where the headless run put it, presses the case's key and
 * waits for the save. The Markdown the server then stores must be the Go rendering
 * (`pmdoc.Render`) of the headless editor's document after the same key.
 *
 * A text whose box-only lines the headless editor loaded with a placeholder (`Qqq`) opens with
 * that seed, and the placeholders are emptied in one transaction before the key, as the headless
 * editor empties them. Before the key the real editor's document must hold the headless one's
 * nodes and text, so the selection's positions name the same places.
 */
import { readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";
import type {} from "../web/src/features/doc/editor";
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor } from "./editor";
import { expect, type Locator, type Page, test } from "./test";

interface DocNode {
  readonly type: string;
  readonly text?: string;
  readonly content?: readonly DocNode[];
}

interface SampleCase {
  readonly id: number;
  readonly textId: string;
  readonly text: string;
  readonly seed: string;
  readonly key: "Enter" | "Tab" | "Shift-Tab";
  readonly place: string;
  readonly title: string;
  readonly editor: {
    readonly selection: readonly [number, number];
    readonly beforeDoc: DocNode;
    readonly beforeMarkdown: string;
    readonly markdown: string;
    readonly goMarkdown: string;
  };
}

const PLACEHOLDER = "Qqq";

/** How long the stored text must stay the same before a read takes it as saved. */
const STEADY_MS = 750;

const samplePath = process.env.DISPATCH_EDITOR_SAMPLE;
if (samplePath === undefined) {
  throw new Error("DISPATCH_EDITOR_SAMPLE names no sample (zz-compare/browser-sample.json)");
}
const sample = JSON.parse(readFileSync(samplePath, "utf8")) as {
  readonly cases: readonly SampleCase[];
  readonly control: SampleCase;
};

/** The node types and text of a document, which fix what each position names. */
type Skeleton = readonly [string, string | readonly Skeleton[]];

function skeleton(node: DocNode): Skeleton {
  return [node.type, node.text ?? (node.content ?? []).map(skeleton)];
}

/** `node` with each list item's first paragraph that holds the placeholder alone emptied. */
function withoutPlaceholders(node: DocNode): DocNode {
  const [first, ...rest] = node.content ?? [];
  const placeholder =
    node.type === "list_item" &&
    first?.type === "paragraph" &&
    first.content?.length === 1 &&
    first.content[0].type === "text" &&
    first.content[0].text === PLACEHOLDER;
  if (placeholder) return { ...node, content: [{ type: "paragraph" }, ...rest] };
  return node.content === undefined
    ? node
    : { ...node, content: node.content.map(withoutPlaceholders) };
}

/** The real editor's document and its `getMarkdown()`, through the handle the page records. */
function editorState(editor: Locator): Promise<{ doc: DocNode; markdown: string }> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the spec's editor has no test handle");
    }
    const withoutIds = (key: string, value: unknown) => (key === "blockId" ? undefined : value);
    return {
      doc: JSON.parse(JSON.stringify(handle.view.state.doc.toJSON(), withoutIds)) as DocNode,
      markdown: handle.getMarkdown(),
    };
  });
}

/** Empties the placeholders in one transaction that Undo does not take back. */
function emptyPlaceholders(editor: Locator): Promise<void> {
  return editor.evaluate((dom, placeholder) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the spec's editor has no test handle");
    const { view } = handle;
    const spots: number[] = [];
    view.state.doc.descendants((node, position) => {
      const first = node.firstChild;
      const text = first?.firstChild;
      if (
        node.type.name === "list_item" &&
        first?.type.name === "paragraph" &&
        first.childCount === 1 &&
        text?.isText === true &&
        text.text === placeholder &&
        text.marks.length === 0
      ) {
        spots.push(position + 2);
      }
      return true;
    });
    let transaction = view.state.tr;
    for (const at of spots.reverse()) transaction = transaction.delete(at, at + placeholder.length);
    view.dispatch(transaction.setMeta("addToHistory", false));
  }, PLACEHOLDER);
}

/** Puts the editor's selection at `anchor`..`head`, as the headless run's `TextSelection`. */
async function select(page: Page, editor: Locator, [anchor, head]: readonly [number, number]) {
  await editor.evaluate(
    (dom, [from, to]) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined) throw new Error("the spec's editor has no test handle");
      const { view } = handle;
      view.focus();
      // `Selection.fromJSON`, reached through the class of the selection the editor holds, so
      // the spec needs no copy of the page's ProseMirror.
      type FromJSON = { fromJSON(doc: unknown, json: unknown): typeof view.state.selection };
      let base = view.state.selection.constructor as unknown as FromJSON;
      while (typeof Object.getPrototypeOf(base)?.fromJSON === "function") {
        base = Object.getPrototypeOf(base);
      }
      const selection = base.fromJSON(view.state.doc, { anchor: from, head: to, type: "text" });
      view.dispatch(view.state.tr.setSelection(selection));
    },
    [anchor, head]
  );
  // The editor's focus handler writes its selection to the page a frame after the focus.
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
  const placed = await editor.evaluate((dom) => {
    const view = window.__dispatchEditorHandles?.get(dom)?.view;
    return [view?.state.selection.anchor, view?.state.selection.head, view?.hasFocus()];
  });
  expect(placed, "the real editor's selection and focus before the key").toEqual([
    anchor,
    head,
    true,
  ]);
}

/** The stored text once it has stayed the same for `STEADY_MS`. */
async function steadyText(artifact: string) {
  let last = await getArtifactText(artifact);
  const deadline = Date.now() + 15_000;
  while (Date.now() < deadline) {
    await sleep(STEADY_MS);
    const next = await getArtifactText(artifact);
    if (next.token === last.token && next.markdown === last.markdown) return next;
    last = next;
  }
  throw new Error(`the stored text did not stay the same for ${STEADY_MS} ms within 15 s`);
}

async function replay(page: Page, row: SampleCase) {
  const expected = skeleton(row.editor.beforeDoc);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: row.seed, title: `Sample ${row.id}` });
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect
    .poll(async () => skeleton(withoutPlaceholders((await editorState(editor)).doc)), {
      message: "the real editor's document before the key holds the headless editor's",
      timeout: 15_000,
    })
    .toEqual(expected);
  if (row.seed.includes(PLACEHOLDER)) await emptyPlaceholders(editor);
  const before = await editorState(editor);
  expect(skeleton(before.doc), "the real editor's document with its placeholders emptied").toEqual(
    expected
  );
  const storedBefore = await steadyText(issue.primary_artifact_id);
  await select(page, editor, row.editor.selection);
  await page.keyboard.press(row.key === "Shift-Tab" ? "Shift+Tab" : row.key);
  const after = await editorState(editor);
  if (JSON.stringify(after.doc) !== JSON.stringify(before.doc)) {
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).token, {
        message: "the server stores the real editor's change",
        timeout: 15_000,
      })
      .not.toBe(storedBefore.token);
  }
  const stored = await steadyText(issue.primary_artifact_id);
  await test.info().attach("headless and real editor", {
    body: JSON.stringify(
      {
        case: { id: row.id, key: row.key, place: row.place, text: row.text, textId: row.textId },
        headless: row.editor,
        real: { after: after.markdown, before: before.markdown },
        stored: { after: stored.markdown, before: storedBefore.markdown },
      },
      null,
      2
    ),
    contentType: "application/json",
  });
  expect(
    stored.markdown,
    "the stored Markdown after the key, against the headless Go rendering"
  ).toBe(row.editor.goMarkdown);
}

for (const row of sample.cases) {
  // SLOW(>=2s): Creates a spec, opens it in the real editor and waits for the key's save.
  test(row.title, async ({ page }) => {
    await replay(page, row);
  });
}

// SLOW(>=2s): Creates a spec, opens it in the real editor and waits for the key's save.
test(sample.control.title, async ({ page }) => {
  await replay(page, sample.control);
});
