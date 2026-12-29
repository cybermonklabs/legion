import type { WriteRequest } from "../../api/client";
import { type AssembledTree, rowIdOf, type TreeRow } from "./assemble";
import { nodeAddress, nodeOperationsRequest } from "./conversation-wire";

export type LineKind = "post" | "question" | "requirement" | "check";

export const LINE_KINDS: readonly LineKind[] = ["post", "question", "requirement", "check"];

export interface StoredNode {
  readonly kind: "comment" | "ask" | "requirement" | "check";
  readonly id: string;
}

export interface FrozenCreate {
  readonly key: string;
  readonly text: string;
  readonly request: WriteRequest;
}

export interface Line {
  readonly key: string;
  readonly parent: string | null;
  readonly after: string | null;
  readonly kind: LineKind;
  readonly text: string;
  readonly create?: FrozenCreate;
  readonly stored?: StoredNode;
  readonly savedText?: string;
  readonly failed?: string;
}

const LINE_PREFIX = "line:";

export function isLineKey(id: string): boolean {
  return id.startsWith(LINE_PREFIX);
}

export function newLineKey(): string {
  return `${LINE_PREFIX}${crypto.randomUUID()}`;
}

export function storedRowId(stored: StoredNode): string {
  return rowIdOf(stored.kind, stored.id);
}

export function nodeRowOf(id: string): string {
  return id.endsWith("/answer") ? id.slice(0, -"/answer".length) : id;
}

export function kindsUnder(parent: TreeRow | undefined, parentLine?: Line): readonly LineKind[] {
  if (parentLine !== undefined) {
    if (parentLine.kind === "requirement") return ["post", "question", "check"];
    if (parentLine.kind === "check") return ["post", "question"];
    if (parentLine.kind === "question") return [];
    return ["post", "question", "requirement"];
  }
  if (parent === undefined) return ["post", "question"];
  if (parent.state === "gone") return ["post"];
  switch (parent.kind) {
    case "question":
      return parent.node.answer === undefined ? [] : ["post", "question", "requirement"];
    case "answer":
      return ["post", "question", "requirement"];
    case "requirement":
      return ["post", "question", "check"];
    case "check":
      return ["post", "question"];
    case "constraint":
      return ["post", "question", "requirement"];
    default:
      if (parent.node.kind === "message") return [];
      return parent.person ? ["post", "question", "requirement"] : ["post", "question"];
  }
}

const KIND_TAG = /^#(question|requirement|check)(?:\s+|$)/u;

const KIND_TYPING = /^#([a-z]*)$/u;

export function readKindTag(
  text: string,
  allowed: readonly LineKind[]
): { readonly kind: LineKind; readonly rest: string } | undefined {
  const found = KIND_TAG.exec(text);
  if (found === null) return undefined;
  const kind = found[1] as LineKind;
  if (!allowed.includes(kind)) return undefined;
  return { kind, rest: text.slice(found[0].length) };
}

export function kindsTyped(text: string, allowed: readonly LineKind[]): readonly LineKind[] {
  const typing = KIND_TYPING.exec(text);
  if (typing === null) return [];
  const start = typing[1] ?? "";
  return allowed.filter((kind) => kind !== "post" && kind.startsWith(start));
}

export function underAddress(
  issueKey: string,
  parent: string | null,
  tree: AssembledTree
): string | undefined {
  if (parent === null) return `dispatch://${issueKey}`;
  const row = tree.rows.get(parent);
  if (row === undefined) return undefined;
  const node = row.node;
  switch (node.kind) {
    case "comment":
    case "ask":
    case "message":
      return `dispatch://${issueKey}/${node.kind}/${node.id}`;
    case "requirement":
    case "check":
    case "constraint":
      return nodeAddress(node);
    default:
      return undefined;
  }
}

export function createRequest(
  issueKey: string,
  line: Line,
  under: string
): WriteRequest | undefined {
  const text = line.text.trim();
  const issue = encodeURIComponent(issueKey);
  switch (line.kind) {
    case "post":
      return {
        body: { body: text, under },
        method: "POST",
        path: `/api/v2/issues/${issue}/comments`,
      };
    case "question":
      return {
        body: { question: text, under },
        method: "POST",
        path: `/api/v2/issues/${issue}/asks`,
      };
    case "requirement":
      return nodeOperationsRequest(issueKey, [{ kind: "requirement", op: "create", text, under }]);
    case "check":
      if (!under.startsWith("dispatch://requirement/")) return undefined;
      return nodeOperationsRequest(issueKey, [
        { kind: "check", op: "create", serves: [under], text, under },
      ]);
  }
}

export function editRequest(stored: StoredNode, text: string): WriteRequest | undefined {
  if (stored.kind !== "comment") return undefined;
  return {
    body: { body: text.trim() },
    method: "PATCH",
    path: `/api/v1/comments/${encodeURIComponent(stored.id)}`,
  };
}

export function storedFrom(kind: LineKind, answer: unknown): StoredNode | undefined {
  if (typeof answer !== "object" || answer === null) return undefined;
  if (kind === "post" || kind === "question") {
    const id = Reflect.get(answer, "id");
    return typeof id === "string" ? { id, kind: kind === "post" ? "comment" : "ask" } : undefined;
  }
  const nodes = Reflect.get(answer, "nodes");
  if (!Array.isArray(nodes)) return undefined;
  const address: unknown = nodes[0]?.address;
  if (typeof address !== "string") return undefined;
  const found = /^dispatch:\/\/(requirement|check)\/([^/?#\s]+)$/u.exec(address);
  if (found === null) return undefined;
  return { id: found[2] ?? "", kind: found[1] as "requirement" | "check" };
}

const STORE_PREFIX = "dispatch.tree-lines.v1.";

export function readLines(issueKey: string): readonly Line[] {
  try {
    const raw = window.localStorage.getItem(`${STORE_PREFIX}${issueKey}`);
    if (raw === null) return [];
    const held: unknown = JSON.parse(raw);
    return Array.isArray(held) ? (held as Line[]).filter((line) => isLineKey(line.key)) : [];
  } catch {
    return [];
  }
}

export function keepLines(issueKey: string, lines: readonly Line[]): void {
  try {
    const key = `${STORE_PREFIX}${issueKey}`;
    if (lines.length === 0) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, JSON.stringify(lines));
  } catch {
    return;
  }
}

export interface DrawnItem {
  readonly id: string;
  readonly depth: number;
  readonly parent: string | null;
}

export function drawnItems(
  tree: AssembledTree,
  lines: readonly Line[],
  folded: ReadonlySet<string>,
  replaced: ReadonlyMap<string, string>
): readonly DrawnItem[] {
  const drawn: DrawnItem[] = [];
  const atEnd = new Map<string | null, Line[]>();
  const after = new Map<string, Line[]>();
  const byKey = new Map(lines.map((line) => [line.key, line]));
  for (const line of lines) {
    if (line.after !== null) {
      const list = after.get(line.after) ?? [];
      list.push(line);
      after.set(line.after, list);
    } else {
      const list = atEnd.get(line.parent) ?? [];
      list.push(line);
      atEnd.set(line.parent, list);
    }
  }
  const seen = new Set<string>();
  const placeLine = (line: Line, depth: number, parent: string | null): void => {
    if (seen.has(line.key)) return;
    seen.add(line.key);
    drawn.push({ depth, id: line.key, parent });
    for (const child of atEnd.get(line.key) ?? []) placeLine(child, depth + 1, line.key);
    for (const next of after.get(line.key) ?? []) placeLine(next, depth, parent);
  };
  const walk = (ids: readonly string[], depth: number, parent: string | null): void => {
    for (const id of ids) {
      const row = tree.rows.get(id);
      if (row === undefined) continue;
      const lineKey = replaced.get(id);
      const line = lineKey === undefined ? undefined : byKey.get(lineKey);
      if (line !== undefined && !seen.has(line.key)) {
        seen.add(line.key);
        drawn.push({ depth, id: line.key, parent });
        walk(row.children, depth + 1, line.key);
        for (const child of atEnd.get(line.key) ?? []) placeLine(child, depth + 1, line.key);
        for (const next of after.get(line.key) ?? []) placeLine(next, depth, parent);
      } else {
        drawn.push({ depth, id, parent });
        if (!folded.has(id)) walk(row.children, depth + 1, id);
      }
      for (const next of after.get(id) ?? []) placeLine(next, depth, parent);
    }
    for (const line of atEnd.get(parent) ?? []) placeLine(line, depth, parent);
  };
  walk(tree.roots, 0, null);
  for (const line of lines) {
    if (!seen.has(line.key)) placeLine(line, 0, null);
  }
  return drawn;
}
