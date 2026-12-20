/** Fixture oracles and independent tree assertions for the task-form rows. */
import type { BlockSchema } from "@legion/contracts/generated/block-schema";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import {
  type PmdocFixture,
  pmdocFixtures,
  type TaskFormNearFixture,
  type TaskFormPasteDifference,
  taskFormNearFixtures,
  taskFormPasteOracles,
} from "../../web/src/__tests__/pmdoc-fixtures";
import { expect } from "../test";
export type Entry = PmdocFixture | TaskFormNearFixture;
export type Node = DocumentJSON;
export const trees = { headers: { "Dispatch-Trees": "1" } };
export const near = taskFormNearFixtures();
export const nearNames = new Set(near.map(({ name }) => name));
export const entries: readonly Entry[] = [
  ...pmdocFixtures.filter(({ name }) => name.startsWith("task-")),
  ...near,
];
const pasteOracles = taskFormPasteOracles();
export const liveOracles = new Map(pasteOracles.live.map((entry) => [entry.name, entry]));
export const placedOracles = new Map(pasteOracles.paste.map((entry) => [entry.name, entry]));
export const askControlName = "task-before-ask-reconciliation-control";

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
  wants.set("task-form-checked-aligned-table", {
    blocks: ["table"],
    checked: true,
    path: [0, 0],
    words: ["abcLEFTCENTERRIGHT"],
  });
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
export const wants = formWants();

export function at(node: Node, path: readonly number[]): Node {
  for (const index of path) {
    const child = node.content?.[index];
    if (child === undefined) throw new Error(`task path ${path.join(".")} stops at ${node.type}`);
    node = child;
  }
  return node;
}

export function text(node: Node): string {
  if (node.type === "text") return node.text ?? "";
  if (node.type === "hardbreak") return "\n";
  return (node.content ?? []).map(text).join("");
}

export function walk(
  node: Node,
  visit: (node: Node, path: number[]) => void,
  path: number[] = []
): void {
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
export function pasteComparable(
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
export function recordedPaste(
  entry: Entry,
  schema: BlockSchema
): {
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
export function expectFormReading(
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

export function countTasks(node: Node): { done: number; total: number } | null {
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

/** Version and live display readers may assign ids; neither may change any other tree field. */
export function withoutIds(node: Node): Node {
  const attrs = { ...node.attrs };
  delete attrs.blockId;
  return {
    ...node,
    attrs: Object.keys(attrs).length === 0 ? undefined : attrs,
    content: node.content?.map(withoutIds),
  };
}
