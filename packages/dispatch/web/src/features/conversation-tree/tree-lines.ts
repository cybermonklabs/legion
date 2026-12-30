import { apiErrorMessage, type WriteRequest } from "../../api/client";
import { type AssembledTree, isRemoved, rowIdOf, type TreeRow } from "./assemble";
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
  /** How a check could fail: the words the server keeps as the check's negative_control, which a
   *  check run before a merge must carry. */
  readonly negative?: string;
  readonly create?: FrozenCreate;
  readonly stored?: StoredNode;
  readonly savedText?: string;
  readonly failed?: string;
  /** True once the writer tried to save the line, or left it. A check says it needs its Fails when
   *  only from then on, not while the writer is still writing it. */
  readonly tried?: boolean;
  /** The post a line opened beside with Enter responds to. The line keeps it when Tab or Shift+Tab
   *  moves it before it is saved. */
  readonly respondsTo?: string;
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
  if (isRemoved(parent.state)) return ["post"];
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

/** The tag the writer typed: at the start of the row, or after any space, where the writer has just
 *  typed it (the prototype's kindToken, which reads the words before the caret). A tag deeper in
 *  words the writer has gone on past is plain text. */
const KIND_TAGS = [
  /^#(question|requirement|check)(?:[ \t]+|$)/u,
  /\s#(question|requirement|check)[ \t]?$/u,
];

const KIND_TYPING = /(^|\s)#([a-z]*)$/u;

export function readKindTag(
  text: string,
  allowed: readonly LineKind[]
): { readonly kind: LineKind; readonly rest: string } | undefined {
  for (const pattern of KIND_TAGS) {
    const found = pattern.exec(text);
    if (found === null) continue;
    const kind = found[1] as LineKind;
    if (!allowed.includes(kind)) continue;
    const at = found.index + found[0].indexOf("#");
    return { kind, rest: text.slice(0, at) + text.slice(found.index + found[0].length) };
  }
  return undefined;
}

/** True where a check line does not yet say how its run is shown able to fail. The server refuses
 *  such a check, so nothing sends it: the words stay in the line until the writer fills the field.
 *  A line already stored is the server's, and this is not asked of it again. */
export function needsFailsWhen(line: Line): boolean {
  return line.kind === "check" && line.stored === undefined && (line.negative ?? "").trim() === "";
}

/** True where the line says it needs its Fails when: the writer tried to save the check, or left
 *  it, with words and nothing in that field. */
export function saysNeedsFailsWhen(line: Line): boolean {
  return line.tried === true && needsFailsWhen(line);
}

/** The server names the op a refusal came from, "op 1 (create): ", which the writer of one row has
 *  no use for: one row is one op. The words after it say what the row needs. */
export function refusalWords(error: unknown, fallback: string): string {
  return apiErrorMessage(error, fallback).replace(/^op \d+ \([a-z]+\): /u, "");
}

/** True where the line holds nothing but a kind the writer is choosing: a # and the letters of a
 *  kind, with no words of its own. Such a line is not a thought, so no save stores it: a writer
 *  who reads the two choices for a moment would otherwise leave a post whose whole text is #,
 *  which wakes the people the issue reaches. */
export function onlyAKind(text: string): boolean {
  return /^#[a-z]*$/u.test(text.trim());
}

export function kindsTyped(text: string, allowed: readonly LineKind[]): readonly LineKind[] {
  const typing = KIND_TYPING.exec(text);
  if (typing === null) return [];
  const start = typing[2] ?? "";
  return allowed.filter((kind) => kind !== "post" && kind.startsWith(start));
}

/** Where a line tagged with a kind stands: "here" where its parent takes the kind; else right
 *  after the child it stood under, under the nearest row above that takes the kind (a check
 *  written under a check stands after that check, under the same requirement). Undefined where no
 *  row above takes the kind: the tag is then plain text. `parentOf` gives undefined for a row it
 *  does not draw, so a line never leaves the rows the tree draws. */
export function placeOfKind(
  key: string,
  kind: LineKind,
  parentOf: (id: string) => string | null | undefined,
  kindsAt: (parent: string | null) => readonly LineKind[]
): "here" | { readonly parent: string | null; readonly after: string } | undefined {
  let parent = parentOf(key);
  if (parent === undefined) return undefined;
  if (kindsAt(parent).includes(kind)) return "here";
  const seen = new Set([key]);
  while (parent !== null && !seen.has(parent)) {
    seen.add(parent);
    const child: string = parent;
    parent = parentOf(child);
    if (parent === undefined) return undefined;
    if (kindsAt(parent).includes(kind)) return { after: child, parent };
  }
  return undefined;
}

/** The kinds a tag gives a line: those its parent takes, and those a row above it takes. */
export function kindsReachable(
  key: string,
  parentOf: (id: string) => string | null | undefined,
  kindsAt: (parent: string | null) => readonly LineKind[]
): readonly LineKind[] {
  return LINE_KINDS.filter((kind) => placeOfKind(key, kind, parentOf, kindsAt) !== undefined);
}

/** The lines, with one moved to stand right after `place.after` under `place.parent`. The tree
 *  draws the lines after one row in the order the list holds them, so the moved line goes before
 *  any line that already stood there, and those lines keep their places on the page. */
export function placedFirst(
  lines: readonly Line[],
  key: string,
  place: { readonly parent: string | null; readonly after: string },
  change: Partial<Line>
): readonly Line[] {
  const line = lines.find((each) => each.key === key);
  if (line === undefined) return lines;
  const moved: Line = { ...line, ...change, after: place.after, parent: place.parent };
  const rest = lines.filter((each) => each.key !== key);
  const at = rest.findIndex((each) => each.after === place.after);
  if (at === -1) return lines.map((each) => (each.key === key ? moved : each));
  return [...rest.slice(0, at), moved, ...rest.slice(at)];
}

/** The lines with a new one added. A node written after another stands right after it, above any
 *  written there before, so the new line goes before the lines that already stood after the same
 *  row: it is drawn where the store will keep it. */
export function withOpened(lines: readonly Line[], line: Line): readonly Line[] {
  const at = line.after === null ? -1 : lines.findIndex((each) => each.after === line.after);
  return at === -1 ? [...lines, line] : [...lines.slice(0, at), line, ...lines.slice(at)];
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

export function storedAddress(issueKey: string, stored: StoredNode): string {
  return stored.kind === "comment" || stored.kind === "ask"
    ? `dispatch://${issueKey}/${stored.kind}/${stored.id}`
    : nodeAddress(stored);
}

export function afterAddress(
  issueKey: string,
  line: Line,
  under: string,
  tree: AssembledTree,
  lines: readonly Line[]
): string | undefined {
  let after = line.after;
  const seen = new Set<string>([line.key]);
  while (after !== null && isLineKey(after)) {
    if (seen.has(after)) return undefined;
    seen.add(after);
    const key = after;
    const above = lines.find((each) => each.key === key);
    if (above === undefined) return undefined;
    if (above.stored !== undefined) return storedAddress(issueKey, above.stored);
    after = above.after;
  }
  if (after === null || nodeRowOf(after) !== after) return under;
  return underAddress(issueKey, after, tree);
}

/** The post a new row responds to, as the store takes it: a saved comment beside the row, with the
 *  same parent. After Tab the row stands under that post, after Shift+Tab a level above it, and
 *  its place alone says what it answers there. */
export function respondsToAddress(
  issueKey: string,
  line: Line,
  parent: string | null,
  tree: AssembledTree
): string | undefined {
  const named = line.respondsTo === undefined ? undefined : tree.rows.get(line.respondsTo);
  if (named === undefined || named.node.kind !== "comment" || isRemoved(named.state)) {
    return undefined;
  }
  const level = (id: string | null) => (id === null ? null : nodeRowOf(id));
  if (level(named.parent) !== level(parent)) return undefined;
  return underAddress(issueKey, named.id, tree);
}

export function createRequest(
  issueKey: string,
  line: Line,
  under: string,
  after?: string,
  respondsTo?: string
): WriteRequest | undefined {
  const text = line.text.trim();
  const issue = encodeURIComponent(issueKey);
  const place = after === undefined ? { under } : { after, under };
  const responds = respondsTo === undefined ? {} : { responds_to: respondsTo };
  switch (line.kind) {
    case "post":
      return {
        body: { body: text, ...place, ...responds },
        method: "POST",
        path: `/api/v2/issues/${issue}/comments`,
      };
    case "question":
      return {
        body: { question: text, ...place, ...responds },
        method: "POST",
        path: `/api/v2/issues/${issue}/asks`,
      };
    case "requirement":
      return nodeOperationsRequest(issueKey, [
        { kind: "requirement", op: "create", text, ...place },
      ]);
    case "check": {
      if (!under.startsWith("dispatch://requirement/")) return undefined;
      const negative = line.negative?.trim() ?? "";
      return nodeOperationsRequest(issueKey, [
        {
          kind: "check",
          op: "create",
          serves: [under],
          text,
          ...(negative === "" ? {} : { fields: { negative_control: negative } }),
          ...place,
        },
      ]);
    }
  }
}

export function editRequest(stored: StoredNode, text: string): WriteRequest | undefined {
  const id = encodeURIComponent(stored.id);
  if (stored.kind === "comment") {
    return { body: { body: text.trim() }, method: "PATCH", path: `/api/v1/comments/${id}` };
  }
  /** A question's words are reworded while it is open; a requirement or a check goes through
   *  node-operations, which carries the revision the writer read. */
  if (stored.kind === "ask") {
    return { body: { question: text.trim() }, method: "PATCH", path: `/api/v2/asks/${id}` };
  }
  return undefined;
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
  folded: ReadonlySet<string>
): readonly DrawnItem[] {
  const drawn: DrawnItem[] = [];
  const first = new Map<string | null, Line[]>();
  const after = new Map<string, Line[]>();
  const standing = new Map<string, Line>();
  for (const line of lines) {
    if (line.stored !== undefined) standing.set(storedRowId(line.stored), line);
    if (line.after === null) {
      first.set(line.parent, [...(first.get(line.parent) ?? []), line]);
    } else {
      after.set(line.after, [...(after.get(line.after) ?? []), line]);
    }
  }
  const seen = new Set<string>();
  const placeLine = (line: Line, depth: number, parent: string | null): void => {
    if (seen.has(line.key)) return;
    seen.add(line.key);
    drawn.push({ depth, id: line.key, parent });
    const rowId = line.stored === undefined ? undefined : storedRowId(line.stored);
    const row = rowId === undefined ? undefined : tree.rows.get(rowId);
    walk(row === undefined || folded.has(row.id) ? [] : row.children, depth + 1, line.key);
    for (const next of after.get(line.key) ?? []) placeLine(next, depth, parent);
    if (rowId !== undefined) {
      for (const next of after.get(rowId) ?? []) placeLine(next, depth, parent);
    }
  };
  const walk = (ids: readonly string[], depth: number, parent: string | null): void => {
    for (const line of [...(first.get(parent) ?? [])].reverse()) placeLine(line, depth, parent);
    for (const id of ids) {
      const row = tree.rows.get(id);
      if (row === undefined || standing.has(id)) continue;
      drawn.push({ depth, id, parent });
      if (!folded.has(id)) walk(row.children, depth + 1, id);
      for (const next of after.get(id) ?? []) placeLine(next, depth, parent);
    }
  };
  walk(tree.roots, 0, null);
  for (const line of lines) {
    if (!seen.has(line.key)) placeLine(line, 0, null);
  }
  return drawn;
}
