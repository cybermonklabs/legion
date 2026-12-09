/** @stack real the server stores fixture versions, counts their tasks, resolves box quotes and
 *  publishes Markdown writes; Chromium reads the real editor's paste, setMarkdown and version drawing */
import type { BlockSchema } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  fixture,
  type PmdocFixture,
  pmdocFixtures,
  type TaskFormNearFixture,
  taskFormNearFixtures,
  type TaskFormPasteDifference,
  taskFormPasteOracles,
} from "../web/src/__tests__/pmdoc-fixtures";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  documentBase,
  editArtifact,
  getArtifactText,
  getArtifactVersion,
  getArtifactVersionBlocks,
  getAsk,
  getComment,
  getIssue,
  getIssueAtCut,
  getMessage,
  seedStoredVersion,
} from "./api";
import { installedSchema } from "./block-schema";
import { connectedDot, documentEditor, paste, pickVersion } from "./editor";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Route, type TestInfo, test } from "./test";
import { keepDocumentView } from "./unread-caret";
import { readStored, storedForRecord } from "./witness/shadow";

type Entry = PmdocFixture | TaskFormNearFixture;
type Node = DocumentJSON;
const trees = { headers: { "Dispatch-Trees": "1" } };
const near = taskFormNearFixtures();
const nearNames = new Set(near.map(({ name }) => name));
const entries: readonly Entry[] = [
  ...pmdocFixtures.filter(({ name }) => name.startsWith("task-")),
  ...near,
];
const pasteOracles = taskFormPasteOracles();
const liveOracles = new Map(pasteOracles.live.map((entry) => [entry.name, entry]));
const placedOracles = new Map(pasteOracles.paste.map((entry) => [entry.name, entry]));
const askControlName = "task-before-ask-reconciliation-control";

interface FormWant {
  path: number[];
  checked: boolean;
  blocks: string[];
  words: string[];
  order?: number;
  emptyFirst?: boolean;
  nested?: boolean;
}

/** Independent of the generated trees: the task, its blocks and the words each must keep. */
function formWants(): Map<string, FormWant> {
  const wants = new Map<string, FormWant>();
  for (const state of ["checked", "unchecked", "upper"]) {
    for (const [name, type, words] of [
      ["heading", "heading", "Heading CHARLIE"],
      ["bullet-list", "bullet_list", "nested CHARLIE"],
      ["ordered-list", "ordered_list", "nested CHARLIE"],
      ["quote", "blockquote", "quoted CHARLIE"],
      ["table", "table", "abCHARLIEd"],
      ["code", "code_block", "code CHARLIE"],
      ["rule", "hr", ""],
      ["footnote-definition", "footnote_definition", "note CHARLIE"],
      ["callout", "callout", "CHARLIE"],
    ]) {
      wants.set(`task-form-${state}-${name}`, {
        blocks: [type],
        checked: state !== "unchecked",
        order: type === "ordered_list" ? 1 : undefined,
        path: [0, 0],
        words: [words],
      });
    }
  }
  for (const name of [
    "in-quote",
    "in-callout",
    "in-footnote-definition",
    "ordered-paren",
    "nested",
    "second-item",
    "tab",
    "spread",
    "two-blocks",
    "no-block",
  ]) {
    let path = [0, 0];
    if (name.startsWith("in-")) path = [0, 0, 0];
    if (name === "nested") path = [0, 0, 1, 0];
    if (name === "second-item") path = [0, 1];
    wants.set(`task-form-${name}`, {
      blocks:
        name === "no-block" ? [] : name === "two-blocks" ? ["heading", "blockquote"] : ["heading"],
      checked: true,
      path,
      words: name === "no-block" ? [] : name === "two-blocks" ? ["h", "q"] : ["h"],
    });
  }
  for (const state of ["checked", "unchecked"]) {
    for (const family of [
      "blank-ordered-start-2",
      "blank-empty-first-item",
      "blank-empty-first-item-then-words",
      "nested-task",
      "noblank-nested-task",
    ]) {
      const ordered = family === "blank-ordered-start-2";
      const nested = family.endsWith("nested-task");
      wants.set(`task-form-${family}-${state}`, {
        blocks: [ordered ? "ordered_list" : "bullet_list"],
        checked: state === "checked",
        emptyFirst: family.startsWith("blank-empty"),
        nested,
        order: ordered ? 2 : undefined,
        path: [0, 0],
        words: [
          nested ? "Heading CHARLIE" : family === "blank-empty-first-item" ? "" : "nested CHARLIE",
        ],
      });
    }
  }
  wants.set("task-form-blank-empty-ordered-first-item-checked", {
    blocks: ["ordered_list"],
    checked: true,
    emptyFirst: true,
    order: 1,
    path: [0, 0],
    words: ["nested CHARLIE"],
  });
  for (const type of ["ask", "check", "decision", "plan_task", "plan_role", "requirement"]) {
    wants.set(`task-form-typed-${type}`, {
      blocks: [type],
      checked: true,
      path: [0, 0],
      words: ["CHARLIE"],
    });
  }
  return wants;
}
const wants = formWants();

function at(node: Node, path: readonly number[]): Node {
  for (const index of path) {
    const child = node.content?.[index];
    if (child === undefined) throw new Error(`task path ${path.join(".")} stops at ${node.type}`);
    node = child;
  }
  return node;
}

function text(node: Node): string {
  if (node.type === "text") return node.text ?? "";
  if (node.type === "hardbreak") return "\n";
  return (node.content ?? []).map(text).join("");
}

function walk(node: Node, visit: (node: Node, path: number[]) => void, path: number[] = []): void {
  visit(node, path);
  for (const [index, child] of (node.content ?? []).entries()) walk(child, visit, [...path, index]);
}

/** A reading ignores minted block ids and the paste's line-break encoding, not words or marks. */
function reading(node: Node): { attrs: Record<string, unknown>; content: unknown[]; type: string } {
  const values = { ...node.attrs };
  if (node.type === "list_item") {
    values.label ??= "•";
    values.listType ??= "bullet";
  }
  if (node.type === "ordered_list") values.order ??= 1;
  if (node.type === "heading") values.level ??= 1;
  // The live-tree sentinels for null are "" and "none" (pmdoc/attrs.go:649-651,690-695;
  // visitAttr maps them back to null at attrs.go:517-529).
  if (node.type === "code_block") values.language ??= "";
  if (node.type === "table_header" || node.type === "table_cell") values.alignment ??= "none";
  const attrs = Object.fromEntries(
    ["checked", "order", "level", "value", "language", "alignment", "label", "listType"]
      .filter((key) => values[key] !== undefined && values[key] !== null)
      .map((key) => [key, values[key]])
  );
  const inline = (node.content ?? []).every((child) =>
    ["text", "html", "hardbreak", "image", "footnote_reference"].includes(child.type)
  );
  const content = inline
    ? (node.content ?? []).flatMap((child): unknown[] => {
        if (child.type === "hardbreak") return [];
        if (child.type !== "text") return [reading(child)];
        return (child.text ?? "")
          .split(/\s+/)
          .filter(Boolean)
          .map((word) => ({
            marks: (child.marks ?? []).map((mark) => ({
              attrs: Object.fromEntries(
                Object.entries(mark.attrs ?? {}).filter(
                  ([, value]) => value != null && value !== ""
                )
              ),
              type: mark.type,
            })),
            word,
          }));
      })
    : (node.content ?? []).map(reading);
  return { attrs, content, type: node.type };
}

/** Independent paste checks keep each item, its state and blocks, each list start and each word.
 *  Container placement and every attribute remain checked by the exact placed-tree oracle. */
function pasteReading(node: Node) {
  const items: { checked: unknown; blocks: string[] }[] = [];
  const starts: unknown[] = [];
  const texts: { type: string; tokens: unknown[] }[] = [];
  walk(node, (block) => {
    if (block.type === "list_item") {
      items.push({
        blocks: (block.content ?? []).map((child) => child.type),
        checked: block.attrs?.checked ?? null,
      });
    }
    if (block.type === "ordered_list") starts.push(block.attrs?.order ?? 1);
    if (["paragraph", "heading", "code_block"].includes(block.type)) {
      texts.push({ tokens: reading(block).content, type: block.type });
    }
  });
  return { items, starts, texts };
}

/** Keep source-authored ids and every non-null attribute value. A typed attribute with no
 *  written default reads null as absent (pmdoc/schema.go:518-549); the editor writes its server
 *  attributes as undefined (proof-editor/src/block-schema.ts:286-315). No other default is erased. */
function pasteComparable(
  value: unknown,
  sourceIds: ReadonlySet<string>,
  schema: BlockSchema
): unknown {
  if (Array.isArray(value)) {
    return value.map((child) => pasteComparable(child, sourceIds, schema));
  }
  if (value === null || typeof value !== "object") return value;
  const type = schema.types.find((candidate) => candidate.name === Reflect.get(value, "type"));
  const compared: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(value)) {
    if (key === "blockId" && (typeof held !== "string" || !sourceIds.has(held))) continue;
    const child = pasteComparable(held, sourceIds, schema);
    if (key === "attrs" && child !== null && typeof child === "object" && type !== undefined) {
      for (const [name, attribute] of Object.entries(type.attributes)) {
        const hasWrittenDefault =
          attribute.default != null &&
          !attribute.server &&
          (type.creatable_since ?? 1) <= schema.version &&
          (attribute.creatable_since ?? 1) <= schema.version;
        if (!hasWrittenDefault && Reflect.get(child, name) == null) {
          Reflect.deleteProperty(child, name);
        }
      }
    }
    if (
      key === "attrs" &&
      child !== null &&
      typeof child === "object" &&
      Object.keys(child).length === 0
    ) {
      continue;
    }
    compared[key] = child;
  }
  return compared;
}

/** Apply only the fixture's recorded hard-break, DOM and placement differences.
 *  Each before-value must match before the next recorded change is applied. */
function recordedPaste(entry: Entry, schema: BlockSchema): {
  tree: Node;
  sourceIds: ReadonlySet<string>;
  differences: readonly TaskFormPasteDifference[];
} {
  const live = liveOracles.get(entry.name);
  const placed = placedOracles.get(entry.name);
  if (live?.live_pm_json === undefined || placed === undefined || "refused" in placed) {
    throw new Error(`no accepted paste oracle for ${entry.name}`);
  }
  const sourceIds = new Set<string>();
  let next = 1;
  // The generator's stamp sequence is the one unstamped restores in tests/live-paste.ts:114-129.
  walk(live.live_pm_json, (node) => {
    const id = node.attrs?.blockId;
    if (id === `b-${String(next).padStart(6, "0")}`) next++;
    else if (typeof id === "string") sourceIds.add(id);
  });
  const tree = structuredClone(live.live_pm_json);
  for (const difference of placed.differences) {
    expect([
      "withHardBreaks",
      "DOMSerializer.serializeFragment, DOMParser.parseSlice",
      "Slice.maxOpen, replaceSelection",
    ]).toContain(difference.transform);
    const path = difference.path.split(".");
    const key = path.pop();
    if (key === undefined) throw new Error("a paste difference has no path");
    let parent: unknown = tree;
    for (const part of path) {
      if (parent === null || typeof parent !== "object") {
        throw new Error(`paste oracle path ${difference.path} stops at ${part}`);
      }
      parent = Reflect.get(parent, part);
    }
    if (parent === null || typeof parent !== "object") {
      throw new Error(`paste oracle path ${difference.path} has no parent`);
    }
    const before = Reflect.get(parent, key) ?? (["content", "marks"].includes(key) ? [] : null);
    expect(
      pasteComparable(before, sourceIds, schema),
      `${entry.name}: ${difference.transform} at ${difference.path}`
    ).toEqual(pasteComparable(difference.before, sourceIds, schema));
    // ProseMirror's toJSON omits empty content and marks; the diff compares them as empty lists.
    if (
      ["content", "marks"].includes(key) &&
      Array.isArray(difference.after) &&
      difference.after.length === 0
    ) {
      Reflect.deleteProperty(parent, key);
    } else {
      Reflect.set(parent, key, structuredClone(difference.after));
    }
  }
  return { differences: placed.differences, sourceIds, tree };
}

function bodyOracle(node: Node): Node {
  return {
    ...node,
    content: (node.content ?? [])
      .filter((child) => !(child.type === "html" && String(child.attrs?.value).startsWith("<!--")))
      .map(bodyOracle),
  };
}

/** One assertion for every reading, with an independent assertion of the comment-only form. */
function expectFormReading(
  node: Node,
  entry: Entry,
  mode: "document" | "body" | "paste" = "document",
  form = wants.get(entry.name)
): void {
  const body = mode === "body";
  if (mode === "paste") {
    expect(pasteReading(node), `${entry.name}: the paste keeps the fixture's reading`).toEqual(
      pasteReading(entry.pm_json)
    );
  } else {
    expect(reading(node), `${entry.name}: the fixture's reading`).toEqual(
      reading(body ? bodyOracle(entry.pm_json) : entry.pm_json)
    );
  }
  if (form === undefined) return;
  const check = (root: Node, want: FormWant): void => {
    const item = at(root, want.path);
    expect(item.type).toBe("list_item");
    expect(item.attrs?.checked).toBe(want.checked);
    expect((item.content ?? []).map((child) => child.type)).toEqual(["paragraph", ...want.blocks]);
    const first = at(item, [0]);
    if (body) expect(first.content ?? []).toEqual([]);
    else {
      expect(first.content).toHaveLength(1);
      expect(at(first, [0]).type).toBe("html");
      expect(at(first, [0]).attrs?.value).toBe("<!-- -->");
    }
    for (const [index, words] of want.words.entries())
      expect(text(at(item, [index + 1]))).toBe(words);
    if (want.order !== undefined) expect(at(item, [1]).attrs?.order ?? 1).toBe(want.order);
    if (want.emptyFirst) {
      const empty = at(item, [1, 0]);
      expect(empty.type).toBe("list_item");
      expect((empty.content ?? []).map((child) => child.type)).toEqual(["paragraph"]);
      expect(at(empty, [0]).content ?? []).toEqual([]);
    }
    if (want.nested) {
      check(item, {
        blocks: ["heading"],
        checked: !want.checked,
        path: [1, 0],
        words: ["Heading CHARLIE"],
      });
    }
  };
  if (mode === "paste") {
    let ordinal = -1;
    let next = 0;
    walk(entry.pm_json, (item, path) => {
      if (item.type !== "list_item") return;
      if (path.join(".") === form.path.join(".")) ordinal = next;
      next++;
    });
    const items: Node[] = [];
    walk(node, (item) => {
      if (item.type === "list_item") items.push(item);
    });
    const item = items[ordinal];
    if (item === undefined) throw new Error(`the pasted tree lost task item ${ordinal}`);
    check(item, { ...form, path: [] });
  } else {
    check(node, form);
  }
}

function countTasks(node: Node): { done: number; total: number } | null {
  let done = 0;
  let total = 0;
  walk(node, (item) => {
    if (
      item.type !== "list_item" ||
      typeof item.attrs?.checked !== "boolean" ||
      (item.content?.[0]?.content ?? []).length === 0
    ) {
      return;
    }
    total++;
    if (item.attrs.checked) done++;
  });
  return total === 0 ? null : { done, total };
}

/** Seed provenance only: the near table has JSON but, unlike the corpus, no saved Yjs update. */
function updateOf(entry: Entry): string {
  if ("yjs_update_v1_b64" in entry) return entry.yjs_update_v1_b64;
  const doc = new Y.Doc();
  try {
    const fill = (parent: Y.XmlFragment | Y.XmlElement, children: readonly Node[]): void => {
      for (const child of children) {
        if (child.type === "text") {
          const value = new Y.XmlText();
          parent.push([value]);
          value.insert(
            0,
            child.text ?? "",
            Object.fromEntries((child.marks ?? []).map((mark) => [mark.type, mark.attrs ?? {}]))
          );
        } else {
          const value = new Y.XmlElement(child.type);
          parent.push([value]);
          for (const [key, attr] of Object.entries(child.attrs ?? {})) {
            // Yjs stores the schema's JSON values; its XML type declares strings alone.
            value.setAttribute(key, attr as string);
          }
          fill(value, child.content ?? []);
        }
      }
    };
    doc.transact(() => fill(doc.getXmlFragment("prosemirror"), entry.pm_json.content ?? []));
    return Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
  } finally {
    doc.destroy();
  }
}

interface Refusal {
  refused: string;
  code: string;
  error: string;
  status: number;
}
/** A caller's text refusal is an answer to record; transport and server faults still fail. */
async function answered<T>(
  send: () => Promise<T>,
  statuses: readonly number[] = [400, 409, 422]
): Promise<T | Refusal> {
  try {
    return await send();
  } catch (error) {
    if (!(error instanceof Error)) throw error;
    const match = /failed: ([45]\d{2})\s+([\s\S]+)$/.exec(error.message);
    if (match === null || !statuses.includes(Number(match[1]))) throw error;
    const body: unknown = JSON.parse(match[2]);
    if (
      body === null ||
      typeof body !== "object" ||
      !("code" in body) ||
      typeof body.code !== "string" ||
      !("error" in body) ||
      typeof body.error !== "string"
    ) {
      throw error;
    }
    return {
      code: body.code,
      error: body.error,
      refused: error.message,
      status: Number(match[1]),
    };
  }
}

/** Read the physical version rows as well as the API answer, never the fixture writer's input. */
async function storedRows(
  id: string
): Promise<{ count: number; number: number; markdown: string }> {
  return JSON.parse(
    await sql(`
    select json_build_object('count', count(*), 'number', max(number), 'markdown',
      (array_agg(markdown order by number desc))[1])
    from artifact_versions where artifact_id = ${sqlLiteral(id)}
  `)
  );
}

/** Replay the same durable Yjs history the server loads; release this read's scratch document. */
async function durableReading(id: string) {
  const stored = await readStored(id);
  try {
    return storedForRecord(stored);
  } finally {
    stored.doc.destroy();
  }
}

interface RowRecord {
  check: "c-task-form";
  fixture: string;
  markdown: string;
  job: string | null;
  commit: string | null;
  control: string;
  reads: Record<string, unknown>;
  bodies: Record<string, unknown>;
  published_writes: Record<string, unknown>;
  failures: Record<string, string>;
}

function recordFor(entry: Entry): RowRecord {
  return {
    bodies: {},
    check: "c-task-form",
    commit: process.env.DISPATCH_TASK_FORM_COMMIT ?? process.env.GITHUB_SHA ?? null,
    control: process.env.DISPATCH_TASK_FORM_CONTROL ?? "head",
    failures: {},
    fixture: entry.name,
    job: process.env.DISPATCH_TASK_FORM_JOB ?? null,
    markdown: entry.markdown,
    published_writes: {},
    reads: {},
  };
}

async function attach(info: TestInfo, record: RowRecord): Promise<void> {
  await info.attach("c-task-form", {
    body: JSON.stringify(record, null, 2),
    contentType: "application/json",
  });
}

/** Finish independent reads after a failure so a mutant records every path it changes.
 *  The row fails on the collected errors; none is converted to a passing result. */
async function checked(record: RowRecord, name: string, run: () => Promise<void>): Promise<void> {
  try {
    await test.step(name, run);
  } catch (error) {
    record.failures[name] = error instanceof Error ? error.message : String(error);
  }
}

/** Read the actual EditorView retained by Chromium's bound selectionchange listener. */
async function editorTree(page: Page): Promise<Node> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as
      | { state: { doc: { toJSON(): Node } } }
      | undefined;
    if (view === undefined) throw new Error("keepDocumentView retained no editor");
    return view.state.doc.toJSON();
  });
}

/** Capture the receiver of an actual setMarkdown call without replacing the parser or its result.
 *  Dispose of the chunk rewrite route once the page has retained that receiver. */
async function keepMarkdownHandle(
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
    const response = await route.fetch();
    const source = await response.text();
    const body = source.replace(/\.setMarkdown\(/g, () => {
      sites++;
      return '["__taskFormMarkdown"](';
    });
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    await route.fulfill({ body, headers, status: response.status() });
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
async function loadWithSetMarkdown(
  page: Page,
  entry: Entry,
  latest?: Node
): Promise<{
  tree: Node;
  refusal?: string;
  readOnly?: { tree: Node; visible_text: string };
}> {
  const { dispose, sites } = await keepMarkdownHandle(page);
  const priority = await createPriority({
    description: fixture("paragraphs").markdown,
    owner: "alice",
    title: "Task form parser",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toBeEditable();
  await expect.poll(() => page.evaluate(() => window.__taskFormHandle !== undefined)).toBe(true);
  await dispose();
  expect(sites(), "an actual setMarkdown call site was instrumented").toBeGreaterThan(0);
  await keepDocumentView(page, "Description");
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
async function expectDrawn(editor: Locator, want: Node): Promise<void> {
  const states: boolean[] = [];
  const words: string[] = [];
  walk(want, (node) => {
    if (node.type === "list_item" && typeof node.attrs?.checked === "boolean") {
      states.push(node.attrs.checked);
    }
    if (node.type === "text") words.push(...(node.text ?? "").split(/\s+/).filter(Boolean));
  });
  const boxes = editor.locator('li[data-item-type="task"]');
  await expect(boxes).toHaveCount(states.length);
  for (const [index, checked] of states.entries()) {
    await expect(boxes.nth(index)).toHaveAttribute("data-checked", String(checked));
  }
  for (const word of words) await expect(editor).toContainText(word);
}

/** Version and live display readers may assign ids; neither may change any other tree field. */
function withoutIds(node: Node): Node {
  const attrs = { ...node.attrs };
  delete attrs.blockId;
  return {
    ...node,
    attrs: Object.keys(attrs).length === 0 ? undefined : attrs,
    content: node.content?.map(withoutIds),
  };
}

/** The hook's tree update arms settlement (docs/testhooks.go:224-238; websocket.go:929-960).
 *  Settlement opens the ask row and applies keptAskState (ask_blocks.go:960-999;
 *  ask_roll_window.go:111-115), removing the written open state, not the registry's open state
 *  (ask_text.go:281-297). A refused edit returns before versioning or commit
 *  (api/artifacts.go:2120-2129,2192-2203), so its response cannot own this background version. */
async function awaitAskReconciliation(
  id: string,
  entry: Entry,
  seededNumber: number,
  record: RowRecord
): Promise<void> {
  expect(seededNumber, "the hook appended the fixture after the empty version").toBe(2);
  const seed = await getArtifactVersion(id, 2, trees);
  const asks: Node[] = [];
  walk(entry.pm_json, (node) => {
    if (node.type === "ask") asks.push(node);
  });
  expect(asks).toHaveLength(1);
  const blockId = asks[0].attrs?.blockId;
  if (typeof blockId !== "string") throw new Error("the ask control has no source block id");
  expect(asks[0].attrs?.state).toBe("open");
  expect(seed.markdown).toBe(entry.markdown);
  const markdown = entry.markdown.replace(' state="open"', "");
  expect(markdown, "the fixture carries the historical open state").not.toBe(entry.markdown);
  const expectedTree = structuredClone(seed.markdown_tree as Node);
  walk(expectedTree, (node) => {
    if (node.type !== "ask") return;
    expect(node.attrs?.state).toBe("open");
    if (node.attrs !== undefined) delete node.attrs.state;
  });
  const expectedRows = { count: 3, markdown, number: 3 };
  const expectedRegistry = [{ block_id: blockId, state: "open" }];
  const reconciliation: Record<string, unknown> = {
    input_markdown: entry.markdown,
    seeded_version: seed,
    expected_rows: expectedRows,
    expected_registry: expectedRegistry,
  };
  record.reads.ask_reconciliation = reconciliation;
  await expect
    .poll(async () => {
      const live = await getArtifactText(id, trees);
      const rows = await storedRows(id);
      reconciliation.live = live;
      reconciliation.version_rows = rows;
      return { ...rows, asks: live.asks };
    })
    .toEqual({ ...expectedRows, asks: expectedRegistry });
  const registered = await getArtifactVersion(id, 3, trees);
  const durable = await durableReading(id);
  reconciliation.reconciled_version = registered;
  reconciliation.reconciled_durable = durable;
  expect(registered.markdown).toBe(markdown);
  expect(registered.markdown_tree).toEqual(expectedTree);
  expectFormReading(durable.tree, entry);
}

/** A quote edit is real: either one new version changes just its selected first paragraph,
 *  or a refusal leaves both the version rows and the live reading unchanged. */
async function taskBoxReading(id: string, entry: Entry, record: RowRecord): Promise<void> {
  const before = await getArtifactText(id, trees);
  const rows = await storedRows(id);
  const beforeVersion = await getArtifactVersion(id, rows.number, trees);
  const beforeDurable = await durableReading(id);
  const tree = before.markdown_tree as Node;
  expectFormReading(tree, entry);
  const candidates: { node: Node; path: number[]; prefix: string }[] = [];
  walk(entry.pm_json, (node, path) => {
    if (node.type === "list_item" && node.content?.[0]?.type === "paragraph") {
      candidates.push({
        node,
        path,
        prefix: at(entry.pm_json, path.slice(0, -1)).type === "ordered_list" ? "1. " : "- ",
      });
    }
  });
  const recordedMiss =
    entry.name.includes("noblank-ordered") ||
    entry.name.includes("noblank-empty-ordered") ||
    entry.name === "inline-two-spaces";
  const positive = candidates.find(({ node }) => {
    const first = text(at(node, [0]));
    return (
      typeof node.attrs?.checked === "boolean" &&
      first !== "" &&
      first.trim() === first &&
      !recordedMiss
    );
  });
  const literal =
    nearNames.has(entry.name) && entry.name !== "inline-escaped-box"
      ? undefined
      : candidates.find(
          ({ node }) => node.attrs?.checked == null && /^\[[ xX]\]/.test(text(at(node, [0])))
        );
  const chosen = positive ?? literal ?? candidates[0];
  const prefix = chosen?.prefix ?? "- ";
  const first = chosen === undefined ? "" : text(at(chosen.node, [0]));
  const isTask = typeof chosen?.node.attrs?.checked === "boolean";
  const box = chosen?.node.attrs?.checked === false ? "[ ]" : "[x]";
  const word = `TASKFORM_${entry.name.replaceAll(/[^A-Za-z0-9]/g, "_")}`;
  let quote = `${prefix}${box} <!-- -->`;
  if (nearNames.has(entry.name)) quote = `${prefix}${box} ${word}`;
  if (positive !== undefined || recordedMiss) quote = `${prefix}${box} ${first}`;
  if (positive === undefined && literal !== undefined) quote = `${prefix}${first.slice(0, 3)}`;
  const selected = positive !== undefined || literal !== undefined;
  const withText = selected ? `${prefix}${isTask ? `${box} ` : ""}${word}` : word;
  const answer = await answered(
    () =>
      editArtifact(id, {
        ops: [{ find: quote, occurrence: 0, op: "replace", with: withText }],
      }),
    [400, 404, 409, 422]
  );
  const after = await getArtifactText(id, trees);
  const stored = await storedRows(id);
  const version = await getArtifactVersion(id, stored.number, trees);
  const durable = await durableReading(id);
  record.reads.task_box = {
    method: "POST",
    route: `/api/v1/artifacts/${id}/edits`,
    after,
    answer,
    before,
    before_durable: beforeDurable,
    before_version: beforeVersion,
    quote,
    selected,
    stored,
    stored_tree: durable,
    stored_version: version,
    with: withText,
  };
  if (!selected) {
    expect(answer).toHaveProperty("refused");
    if (!("refused" in answer)) throw new Error("the expected edit refusal was accepted");
    expect(answer.code).toBe("TARGET_NOT_FOUND");
    expect(answer.status).toBe(404);
    expect(answer.error).toContain(`quote ${JSON.stringify(quote)} not found`);
    expect(stored).toEqual(rows);
    expect(after.markdown_tree).toEqual(before.markdown_tree);
    expect(version.markdown_tree).toEqual(beforeVersion.markdown_tree);
    expect(durable.tree).toEqual(beforeDurable.tree);
  } else {
    expect(answer).not.toHaveProperty("refused");
    if (isRefusal(answer)) throw new Error(answer.refused);
    expect(answer.applied).toBe(1);
    expect(answer.changed).toBe(true);
    expect(answer.version?.number).toBe(rows.number + 1);
    expect(stored.count).toBe(rows.count + 1);
    expect(stored.number).toBe(rows.number + 1);
    if (chosen === undefined) throw new Error("a positive box quote has no expected item");
    const changed = (root: Node): Node => {
      const expected = structuredClone(root);
      const item = at(expected, chosen.path);
      const paragraph = at(item, [0]);
      // structuredClone made these arrays the row's own; only their types remain readonly.
      const children = item.content as Node[];
      children[0] = {
        ...paragraph,
        content:
          positive !== undefined
            ? [{ text: word, type: "text" }]
            : paragraph.content?.map((child, index) =>
                index === 0 ? { ...child, text: word + (child.text ?? "").slice(3) } : child
              ),
      };
      return expected;
    };
    expect(withoutIds(after.markdown_tree as Node)).toEqual(withoutIds(changed(tree)));
    expect(withoutIds(version.markdown_tree as Node)).toEqual(withoutIds(changed(tree)));
    expect(durable.tree).toEqual(changed(beforeDurable.tree));
    if (entry.name === askControlName) {
      const markdown = entry.markdown.replace(' state="open"', "").replace(first, word);
      expect(rows).toEqual({
        count: 3,
        markdown: entry.markdown.replace(' state="open"', ""),
        number: 3,
      });
      expect(stored).toEqual({ count: 4, markdown, number: 4 });
      expect(answer.version?.number).toBe(4);
      expect(version.markdown).toBe(markdown);
      expect(after.markdown).toBe(markdown);
    }
  }
  expect(after.asks).toEqual(before.asks);
}

function isRefusal(answer: unknown): answer is Refusal {
  return answer !== null && typeof answer === "object" && "refused" in answer;
}

async function publishedWrites(
  entry: Entry,
  issueKey: string,
  record: RowRecord,
  stagedTypes: readonly string[]
): Promise<void> {
  const accept = async <T>(
    name: string,
    send: () => Promise<T>,
    artifact: (answer: T) => string
  ): Promise<void> => {
    await checked(record, `write:${name}`, async () => {
      const answer = await answered(send);
      record.published_writes[name] = { answer };
      if (stagedTypes.length > 0) {
        expect(isRefusal(answer), "a new document cannot create the staged type").toBe(true);
        if (!isRefusal(answer)) throw new Error("the staged-type write was accepted");
        expect(answer.error).toContain(
          `this Dispatch build reads typed block "${stagedTypes[0]}" but cannot write it yet. ` +
            "Remove it from your markdown, or write it again after the next release"
        );
        return;
      }
      if (isRefusal(answer)) return;
      const id = artifact(answer as T);
      const live = await getArtifactText(id, trees);
      const stored = await storedRows(id);
      const version = await getArtifactVersion(id, stored.number, trees);
      const durable = await durableReading(id);
      record.published_writes[name] = { answer, live, stored, stored_tree: durable, version };
      expectFormReading(live.markdown_tree as Node, entry);
      expectFormReading(version.markdown_tree as Node, entry);
      expectFormReading(durable.tree, entry);
    });
  };
  await accept(
    "issue-spec",
    () =>
      createIssue({
        force: true,
        project: "FORM",
        spec: entry.markdown,
        title: `Published ${entry.name}`,
      }),
    (answer) => answer.primary_artifact_id
  );
  await accept(
    "upload",
    () => createIssueArtifact(issueKey, { content: entry.markdown, name: "upload.md" }),
    (answer) => answer.artifact.id
  );
  const replacement = await createIssueArtifact(issueKey, {
    content: fixture("paragraphs").markdown,
    name: "replacement.md",
  });
  await accept(
    "replacement",
    async () =>
      createIssueArtifact(issueKey, {
        content: entry.markdown,
        name: "replacement.md",
        precondition: await documentBase(replacement.artifact.id),
      }),
    (answer) => answer.artifact.id
  );
  const inserted = await createIssueArtifact(issueKey, { content: "", name: "insert.md" });
  await accept(
    "insert",
    () =>
      editArtifact(inserted.artifact.id, {
        ops: [{ after: "end", markdown: entry.markdown, op: "insert" }],
      }),
    () => inserted.artifact.id
  );
  const anchor = fixture("escapes");
  const replaced = await createIssueArtifact(issueKey, {
    content: anchor.markdown,
    name: "replace.md",
  });
  // This fixture is one paragraph, so the replacement writes the whole document's new blocks.
  await accept(
    "replace",
    () =>
      editArtifact(replaced.artifact.id, {
        ops: [{ find: text(anchor.pm_json), op: "replace", with: entry.markdown }],
      }),
    () => replaced.artifact.id
  );
}

for (const entry of entries) {
  // An already unreadable child does not refuse an edit of its task's words
  // (docs/edits.go:3459-3465); finishBatch reads back the rendered tree, not a new Markdown parse
  // (docs/mutation.go:2344-2366 and docs/edits.go:1500-1507).
  const title =
    entry.name === "near-box-with-words"
      ? `${entry.name} (task-box edit keeps its already unreadable child)`
      : entry.name;
  // SLOW(>=2s): each fixture is read through storage, the API, a live paste and setMarkdown;
  // form rows also post three bodies, draw a version and exercise five published write paths.
  test(`task-form readings:${title}`, async ({ page }, info) => {
    const record = recordFor(entry);
    try {
      await createProject({ key: "FORM", name: "Task forms" });
      const issue = await createIssue({ force: true, project: "FORM", title: entry.name });
      const id = issue.primary_artifact_id;
      const schema = await installedSchema();
      const types = new Set<string>();
      const stagedTypes: string[] = [];
      // This is findCreatableType's predicate, not a fixture-name exception
      // (typed-block-commands.ts:60-64; block-schema.ts:41-44).
      walk(entry.pm_json, (node) => {
        types.add(node.type);
        const type = schema.types.find((candidate) => candidate.name === node.type);
        if (
          type !== undefined &&
          (type.creatable_since ?? 1) > schema.version &&
          !stagedTypes.includes(type.name)
        ) {
          stagedTypes.push(type.name);
        }
      });
      record.reads.creatability = { schema_version: schema.version, staged_types: stagedTypes };
      const seeded = await seedStoredVersion(id, {
        markdown: entry.markdown,
        yjs_update_v1_b64: stagedTypes.length === 0 ? updateOf(entry) : undefined,
      });
      record.reads.seed = {
        answer: seeded,
        tree_source:
          stagedTypes.length > 0
            ? "stored Markdown only: the build reads this type but cannot create its live tree"
            : "yjs_update_v1_b64" in entry
              ? "corpus update"
              : "near pm_json",
      };
      let versionTree: Node | undefined;
      let latestTree: Node | undefined;
      await checked(record, "version", async () => {
        const version = await getArtifactVersion(id, seeded.version.number, trees);
        record.reads.version = version;
        versionTree = version.markdown_tree as Node;
        expect(version.markdown).toBe(entry.markdown);
        expectFormReading(versionTree, entry);
      });
      if (stagedTypes.length === 0) {
        await checked(record, "latest", async () => {
          const latest = await getArtifactText(id, trees);
          record.reads.latest = latest;
          latestTree = latest.markdown_tree as Node;
          expectFormReading(latestTree, entry);
        });
      } else {
        record.reads.latest = {
          not_applicable: "the fixture is a stored version; its uncreatable live tree was not seeded",
        };
      }
      await checked(record, "version-blocks", async () => {
        const blocks = await answered(() =>
          getArtifactVersionBlocks(id, seeded.version.number, trees)
        );
        record.reads.version_blocks = blocks;
        const refusedBlocks =
          nearNames.has(entry.name) &&
          stagedTypes.length === 0 &&
          !["inline-escaped-box", "inline-two-spaces"].includes(entry.name);
        if ("refused" in blocks) {
          expect(refusedBlocks).toBe(true);
          expect(blocks.code).toBe("DOC_SCHEMA");
          expect(blocks.error).toContain("block HTML");
        } else {
          expect(refusedBlocks).toBe(false);
          expectFormReading(blocks.markdown_tree as Node, entry);
          // VersionBlocks lists typed blocks only, not the version's ordinary headings/lists.
          const typed: string[] = [];
          walk(entry.pm_json, (node) => {
            if (
              [
                "ask",
                "check",
                "decision",
                "plan_task",
                "plan_role",
                "requirement",
                "callout",
              ].includes(node.type)
            ) {
              typed.push(node.type);
            }
          });
          expect((blocks.blocks ?? []).map((block) => block.type)).toEqual(typed);
          for (const block of blocks.blocks ?? []) {
            expect(block.from).toBeGreaterThanOrEqual(0);
            expect(block.to).toBeGreaterThan(block.from);
            expect(block.to).toBeLessThanOrEqual(blocks.markdown.length);
            expect(blocks.markdown.slice(block.from, block.to)).toContain(`:::${block.type}`);
          }
        }
      });
      await checked(record, "progress", async () => {
        const cut = await sql(
          "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
        );
        const current = await getIssue(issue.key, trees);
        const past = await getIssueAtCut(issue.key, cut, trees);
        record.reads.progress = { cut, current, past };
        expect(current.progress.tasks).toEqual(countTasks(entry.pm_json));
        expect(past.progress.tasks).toEqual(countTasks(entry.pm_json));
      });
      if (stagedTypes.length === 0) {
        await checked(record, "task-box", async () => {
          if (types.has("ask")) {
            await awaitAskReconciliation(id, entry, seeded.version.number, record);
          }
          await taskBoxReading(id, entry, record);
        });
        if (entry.name === "task-form-typed-ask") {
          await checked(record, "task-box ordinary-task ask control", async () => {
            const control = fixture(askControlName);
            const controlRecord = recordFor(control);
            record.reads.ask_reconciliation_control = controlRecord;
            const controlIssue = await createIssue({
              force: true,
              project: "FORM",
              title: "Ordinary task before the same ask block",
            });
            const controlId = controlIssue.primary_artifact_id;
            const controlSeed = await seedStoredVersion(controlId, {
              markdown: control.markdown,
              yjs_update_v1_b64: updateOf(control),
            });
            controlRecord.reads.seed = { answer: controlSeed, tree_source: "corpus update" };
            await awaitAskReconciliation(
              controlId,
              control,
              controlSeed.version.number,
              controlRecord
            );
            await taskBoxReading(controlId, control, controlRecord);
          });
        }
      } else {
        record.reads.task_box = {
          not_applicable: "a box edit reads the live tree, which this build cannot create",
          version_rows: await storedRows(id),
          live_tree: await durableReading(id),
        };
      }

      const form = wants.get(entry.name);
      if (form !== undefined) {
        await checked(record, "bodies", async () => {
          const comment = await answered(() =>
            createComment(issue.key, { body: entry.markdown })
          );
          const replyParent = isRefusal(comment)
            ? await createComment(issue.key, { body: fixture("paragraphs").markdown })
            : comment;
          if (isRefusal(comment)) record.bodies.reply_parent = replyParent;
          const reply = await answered(() =>
            createComment(issue.key, { body: entry.markdown, reply_to: replyParent.id })
          );
          const message = await answered(() =>
            createMessage(issue.key, { body: entry.markdown })
          );
          const bodyRows = [
            {
              name: "comment",
              written: comment,
              read: async (id: string) => {
                const answer = await getComment(id, trees);
                return { answer, tree: answer.comment.body_tree as Node };
              },
            },
            {
              name: "reply",
              written: reply,
              read: async (id: string) => {
                const answer = await getComment(id, trees);
                return { answer, tree: answer.comment.body_tree as Node };
              },
            },
            {
              name: "message",
              written: message,
              read: async (id: string) => {
                const answer = await getMessage(issue.key, id, trees);
                return { answer, tree: answer.message.body_tree as Node };
              },
            },
          ];
          for (const body of bodyRows) {
            record.bodies[body.name] = { write: body.written };
            await checked(record, `body:${body.name}`, async () => {
              // Every body route uses itemblocks.Check; asks deliberately do not
              // (api/decision_block_test.go:321-327; decision_block_route_guard_test.go:48-57).
              if (types.has("ask")) {
                expect(body.written).toHaveProperty("refused");
                if (!isRefusal(body.written)) throw new Error("the ask block in a body was stored");
                expect(body.written.status).toBe(400);
                expect(body.written.code).toBe("DECISION_BLOCK_IN_BODY");
                return;
              }
              if (isRefusal(body.written)) throw new Error(body.written.refused);
              const read = await body.read(body.written.id);
              record.bodies[body.name] = { write: body.written, read: read.answer };
              expectFormReading(read.tree, entry, "body");
            });
          }
          if (types.has("ask")) {
            await checked(record, "body:ask-question", async () => {
              const written = await createAsk(issue.key, {
                question: entry.markdown,
                urgency: "med",
              });
              const read = await getAsk(written.id, trees);
              record.bodies.ask_question = { write: written, read };
              expectFormReading(read.ask.question_tree as Node, entry);
            });
          }
        });
      }
      if (form !== undefined || stagedTypes.length > 0) {
        await checked(record, "published-writes", () =>
          publishedWrites(entry, issue.key, record, stagedTypes)
        );
        await checked(record, "DisplayVersion drawing", async () => {
          await page.goto(`/issues/${issue.key}/spec`);
          await expect(connectedDot(page)).toHaveText("connected");
          await pickVersion(page, seeded.version.number);
          const editor = page
            .getByRole("region", {
              exact: true,
              name: `Document version ${seeded.version.number}`,
            })
            .getByRole("textbox", { name: "Document editor" });
          await expect(editor).toBeVisible();
          record.reads.display_version = {
            text: await editor.innerText(),
            tree: versionTree,
          };
          await expectDrawn(editor, entry.pm_json);
        });
      }

      await checked(record, "setMarkdown and read-only drawing", async () => {
        const loaded = await loadWithSetMarkdown(
          page,
          entry,
          stagedTypes.length > 0 ? versionTree : form === undefined ? undefined : latestTree
        );
        record.reads.setMarkdown = loaded;
        if (stagedTypes.length > 0) {
          expect(loaded.refusal).toBe(
            `Error: this editor cannot create typed block "${stagedTypes[0]}" yet`
          );
        } else {
          expect(loaded.refusal).toBeUndefined();
          expectFormReading(loaded.tree, entry);
        }
        if (form !== undefined || stagedTypes.length > 0) {
          const source = stagedTypes.length > 0 ? "DisplayVersion" : "DisplayLatest";
          record.reads.read_only_source = { mode: source, version: seeded.version.number };
          expect(loaded.readOnly, `the read-only editor drew the ${source} tree`).toBeDefined();
          if (loaded.readOnly === undefined) throw new Error(`no ${source} tree was drawn`);
          expectFormReading(loaded.readOnly.tree, entry);
          await expectDrawn(
            page.getByRole("textbox", { exact: true, name: "Description" }),
            entry.pm_json
          );
        }
      });
      await checked(record, "plain-text paste", async () => {
        const empty = await createIssue({
          force: true,
          project: "FORM",
          title: `Paste ${entry.name}`,
        });
        await page.goto(`/issues/${empty.key}/spec`);
        const editor = documentEditor(page);
        await expect(editor).toBeEditable();
        await expect(connectedDot(page)).toHaveText("connected");
        await keepDocumentView(page);
        const beforePaste = await editorTree(page);
        expect(text(beforePaste)).toBe("");
        const errors: string[] = [];
        page.on("pageerror", (error) => errors.push(error.message));
        await editor.focus();
        await paste(page, { html: "", text: entry.markdown });
        record.reads.paste = { errors, tree: await editorTree(page) };
        if (stagedTypes.length > 0) {
          const refusal = `this editor cannot create typed block "${stagedTypes[0]}" yet`;
          const oracle = placedOracles.get(entry.name);
          const live = liveOracles.get(entry.name);
          expect(oracle).toEqual({
            name: entry.name,
            refused: `Error: ${refusal}`,
            unchanged: true,
          });
          expect(live?.live_err).toBe(`Error: ${refusal}`);
          await expect.poll(() => errors).toContain(refusal);
          expect(await editorTree(page)).toEqual(beforePaste);
        } else {
          const oracle = recordedPaste(entry, schema);
          const expected = pasteComparable(oracle.tree, oracle.sourceIds, schema);
          record.reads.paste = {
            errors,
            tree: await editorTree(page),
            oracle: { tree: oracle.tree, differences: oracle.differences },
          };
          await expect
            .poll(async () => pasteComparable(await editorTree(page), oracle.sourceIds, schema))
            .toEqual(expected);
          const tree = await editorTree(page);
          record.reads.paste = {
            errors,
            tree,
            oracle: { tree: oracle.tree, differences: oracle.differences },
          };
          expectFormReading(tree, entry, "paste");
        }
      });
      expect(
        record.failures,
        "each recorded reading and write must satisfy its own assertion"
      ).toEqual({});
    } finally {
      await attach(info, record);
    }
  });
}

const controls = [
  ...near
    .filter(
      ({ name }) =>
        name.startsWith("next-line-") || ["near-escaped-box", "inline-escaped-box"].includes(name)
    )
    .map((entry) => ({
      entry,
      form: fixture(
        entry.name.startsWith("next-line-")
          ? entry.name.replace("next-line", "task-form")
          : "task-form-tab"
      ),
    })),
  ...entries
    .filter(({ name }) => name.startsWith("task-form-noblank-") && !name.includes("nested-task"))
    .map((entry) => ({
      entry,
      form: fixture(entry.name.replace("noblank", "blank")),
    })),
];
for (const { entry, form } of controls) {
  // SLOW(>=2s): the control loads the actual writable editor before rejecting a non-form reading.
  test(`task-form control:near:${entry.name}`, async ({ page }, info) => {
    const record = recordFor(entry);
    try {
      const loaded = await loadWithSetMarkdown(page, entry);
      const control = {
        ...loaded,
        asserted_form: form.name,
        rejection: null as string | null,
      };
      record.reads.control = control;
      expect(loaded.refusal).toBeUndefined();
      expect(() => {
        try {
          expectFormReading(loaded.tree, form);
        } catch (error) {
          control.rejection = error instanceof Error ? error.message : String(error);
          throw error;
        }
      }, "the form assertion must reject the non-form tree").toThrow();
    } finally {
      await attach(info, record);
    }
  });
}
