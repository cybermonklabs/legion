import type { WriteRequest } from "../../api/client";
import { isTreeNodeRoute, parseDispatchReference } from "../refs/routes";
import { asFirstSent, movedUnderKey } from "../writes/moved-address";
import { type AssembledTree, isRemoved, type TreeRow, wroteBy } from "./assemble";
import { type NodeOperation, nodeAddress, nodeOperationsRequest } from "./conversation-wire";
import { keptLinesEntry, LINE_PREFIX, ROW_LINE_PREFIX, rowLineKey } from "./kept-lines";
import { rowIdOf } from "./row-id";
import { TREE_WORDS } from "./tree-words";

const {
  changeMaybeSaved,
  firstChangeMaybeSaved,
  firstMaybeSaved,
  maybeSaved,
  savedElsewhere,
  textChanged,
} = TREE_WORDS.notes;

export type LineKind = "post" | "question" | "requirement" | "check";

export const LINE_KINDS: readonly LineKind[] = ["post", "question", "requirement", "check"];

export interface StoredNode {
  readonly kind: "comment" | "ask" | "requirement" | "check";
  readonly id: string;
  readonly revision?: string;
}

export interface FrozenWrite {
  readonly key: string;
  readonly text: string;
  readonly negative?: string;
  readonly request: WriteRequest;
  readonly reused?: true;
  readonly triedAt?: number;
}

export type LineWords = Pick<FrozenWrite, "text" | "negative">;

export interface FrozenEdit extends FrozenWrite {
  readonly clashed?: Partial<LineWords>;
  readonly mustName?: true;
  readonly over: readonly LineWords[];
  readonly readAt?: number;
  readonly secondTry?: true;
}

export interface Guess extends LineWords {
  readonly typedOver?: Partial<Record<keyof LineWords, true>>;
}

export interface Typed {
  readonly by: string;
  readonly at: number;
  readonly left?: true;
}

export interface Line {
  readonly key: string;
  readonly parent: string | null;
  readonly after: string | null;
  readonly kind: LineKind;
  readonly text: string;
  readonly negative?: string;
  readonly create?: FrozenWrite;
  readonly stored?: StoredNode;
  readonly edit?: FrozenEdit;
  readonly putBack?: string;
  readonly savedText?: string;
  readonly savedNegative?: string;
  readonly guess?: Guess;
  readonly refused?: readonly LineWords[];
  readonly clashed?: Partial<LineWords>;
  readonly clashedAt?: number;
  readonly failed?: string;
  readonly tried?: boolean;
  readonly typed?: Typed;
  readonly respondsTo?: string;
  readonly refusedOver?: readonly LineWords[];
  readonly secondTry?: true;
  readonly unsure?: true;
  readonly doubted?: FrozenWrite;
}

export function isLineKey(id: string): boolean {
  return id.startsWith(LINE_PREFIX);
}

export function newLineKey(): string {
  return `${LINE_PREFIX}${crypto.randomUUID()}`;
}

export function rowOfLineKey(key: string): string | undefined {
  return key.startsWith(ROW_LINE_PREFIX) ? key.slice(ROW_LINE_PREFIX.length) : undefined;
}

export function storedRowId(stored: StoredNode): string {
  return rowIdOf(stored.kind, stored.id);
}

export function editedRow(line: Line): string | undefined {
  if (line.stored === undefined) return undefined;
  const row = storedRowId(line.stored);
  return line.key === rowLineKey(row) ? row : undefined;
}

export function revisionOf({ node }: TreeRow): string | undefined {
  return node.kind === "comment" || node.kind === "ask" ? node.words_revision : node.revision;
}

export function isOlder(row: TreeRow, revision: string | undefined): boolean {
  const read = revisionOf(row);
  if (read === undefined || revision === undefined) return false;
  return Number(read) < Number(revision);
}

export function isPosted(stored: StoredNode): boolean {
  return stored.kind === "comment" || stored.kind === "ask";
}

const KIND_STORED_AS = {
  ask: "question",
  check: "check",
  comment: "post",
  requirement: "requirement",
} as const satisfies Record<StoredNode["kind"], LineKind>;

export function kindStoredAs({ kind }: StoredNode): LineKind {
  return KIND_STORED_AS[kind];
}

export function kindSentIn({ body, path }: WriteRequest): LineKind {
  const ops: unknown = Reflect.get(Object(body), "ops");
  if (Array.isArray(ops)) return ops[0]?.kind === "check" ? "check" : "requirement";
  return path.endsWith("/asks") ? "question" : "post";
}

export function rowLine(row: TreeRow): Line | undefined {
  const { kind, node } = row;
  if (kind === "answer" || kind === "constraint") return undefined;
  if (
    node.kind !== "comment" &&
    node.kind !== "ask" &&
    node.kind !== "requirement" &&
    node.kind !== "check"
  ) {
    return undefined;
  }
  const negative = node.kind === "check" ? node.attributes.negative_control : undefined;
  const revision = revisionOf(row);
  return {
    after: null,
    key: rowLineKey(row.id),
    kind,
    parent: null,
    savedText: row.text,
    stored: { id: node.id, kind: node.kind, ...(revision === undefined ? {} : { revision }) },
    text: row.text,
    ...(negative === undefined ? {} : { negative, savedNegative: negative }),
  };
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

export function needsFailsWhen(line: Line): boolean {
  return line.kind === "check" && line.stored === undefined && (line.negative ?? "").trim() === "";
}

function asSent(words = ""): string {
  return words.trim();
}

export function sameWords(line: LineWords, written: LineWords): boolean {
  return (
    asSent(line.text) === asSent(written.text) && asSent(line.negative) === asSent(written.negative)
  );
}

export function asSaved(line: Line): LineWords {
  return line.guess ?? { negative: line.savedNegative, text: line.savedText ?? "" };
}

function clashes(line: Line, field: keyof LineWords): boolean {
  const refused = line.clashed?.[field];
  return refused !== undefined && asSent(line[field]) === asSent(refused);
}

export function goingOut(line: Line): LineWords {
  const saved = asSaved(line);
  return {
    negative: clashes(line, "negative") ? saved.negative : line.negative,
    text: clashes(line, "text") ? saved.text : line.text,
  };
}

export function stillClashed(line: Line): Partial<LineWords> | undefined {
  const { clashed } = line;
  if (clashed === undefined) return undefined;
  return {
    ...(clashes(line, "negative") ? { negative: clashed.negative } : {}),
    ...(clashes(line, "text") ? { text: clashed.text } : {}),
  };
}

function isChange(line: Line, field: keyof LineWords): boolean {
  const refused = line.clashed?.[field];
  if (refused === undefined && line.guess?.typedOver?.[field] === true) return true;
  return asSent(line[field]) !== asSent(refused ?? asSaved(line)[field]);
}

function changes(line: Line): boolean {
  return isChange(line, "text") || isChange(line, "negative");
}

export function onlyClashes(line: Line): boolean {
  return unsaved(line) && !changes(line);
}

export function saysMore(line: LineWords, written: LineWords): boolean {
  const { negative = "", text } = line;
  const otherNegative = negative.trim() !== (written.negative ?? "").trim();
  if (text.trim() === "") return otherNegative && negative.trim() !== "";
  return otherNegative || text.trim() !== written.text.trim();
}

export function wordsOf(line: LineWords): LineWords {
  return { negative: line.negative, text: line.text };
}

export function wordsPastBoth(line: Line, sent: LineWords): boolean {
  const past = (now?: string, was?: string, saved?: string) =>
    asSent(now) !== asSent(was) && asSent(now) !== asSent(saved);
  const saved = asSaved(line);
  return (
    past(line.text, sent.text, saved.text) || past(line.negative, sent.negative, saved.negative)
  );
}

export function holdsNoWords(line: Line): boolean {
  if (line.text.trim() !== "" && !onlyAKind(line.text)) return false;
  return line.kind !== "check" || (line.negative ?? "").trim() === "";
}

export function rowHolds(
  row: TreeRow,
  words: LineWords,
  withheld: Partial<LineWords> = {}
): boolean {
  const holdsText = withheld.text !== undefined || asSent(row.text) === asSent(words.text);
  const holdsNegative =
    withheld.negative !== undefined ||
    asSent(row.node.attributes.negative_control) === asSent(words.negative);
  return holdsText && holdsNegative;
}

export function firstTryRead(
  { rows }: AssembledTree,
  login: string,
  create: FrozenWrite,
  now: number
): number {
  const kind = kindSentIn(create.request);
  const words = kind === "check" ? create : { text: create.text };
  const made = [...rows.values()]
    .filter((row) => row.kind === kind && wroteBy(row, login) && rowHolds(row, words))
    .map(({ at }) => Date.parse(at ?? "") || 0);
  return Math.min(now, ...made);
}

export function noteOf({ failed, refused, stored, unsure, ...line }: Line): string | undefined {
  const isStored = stored !== undefined;
  if (unsure !== true || failed !== (isStored ? textChanged : savedElsewhere)) return failed;
  const standsAsSent = refused?.some((words) => sameWords(line, words)) === true;
  if (isStored) return standsAsSent ? changeMaybeSaved : firstChangeMaybeSaved;
  return standsAsSent ? maybeSaved : firstMaybeSaved;
}

export function unsaved(line: Line): boolean {
  return !sameWords(line, asSaved(line)) || changes(line);
}

export function isAtRest(line: Line): boolean {
  return (
    line.stored !== undefined &&
    line.failed === undefined &&
    line.edit === undefined &&
    !unsaved(line)
  );
}

export function withoutRested(lines: readonly Line[]): readonly Line[] {
  const rows = new Map<string, string>();
  for (const line of lines) {
    if (line.stored !== undefined && isAtRest(line)) rows.set(line.key, storedRowId(line.stored));
  }
  if (rows.size === 0) return lines;
  const standing = (place: string | null) => (place === null ? null : (rows.get(place) ?? place));
  return lines
    .filter((line) => !rows.has(line.key))
    .map((line) => ({ ...line, after: standing(line.after), parent: standing(line.parent) }));
}

export function saysNeedsFailsWhen(line: Line): boolean {
  return line.tried === true && needsFailsWhen(line);
}

export function onlyAKind(text: string): boolean {
  return /^#[a-z]*$/u.test(text.trim());
}

export function kindsTyped(text: string, allowed: readonly LineKind[]): readonly LineKind[] {
  const typing = KIND_TYPING.exec(text);
  if (typing === null) return [];
  const start = typing[2] ?? "";
  return allowed.filter((kind) => kind !== "post" && kind.startsWith(start));
}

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

export function kindsReachable(
  key: string,
  parentOf: (id: string) => string | null | undefined,
  kindsAt: (parent: string | null) => readonly LineKind[]
): readonly LineKind[] {
  return LINE_KINDS.filter((kind) => placeOfKind(key, kind, parentOf, kindsAt) !== undefined);
}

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

export function withOpened(lines: readonly Line[], line: Line): readonly Line[] {
  const at = line.after === null ? -1 : lines.findIndex((each) => each.after === line.after);
  return at === -1 ? [...lines, line] : [...lines.slice(0, at), line, ...lines.slice(at)];
}

export function asStoredRow(line: Line, { id, kind }: StoredNode, guess: LineWords): Line {
  const { after, key, negative, parent, savedNegative, savedText = "", text, typed } = line;
  const revision = line.stored?.revision;
  return {
    after,
    guess: wordsOf(guess),
    key,
    kind: KIND_STORED_AS[kind],
    negative,
    parent,
    savedNegative,
    savedText,
    stored: revision === undefined ? { id, kind } : { id, kind, revision },
    text,
    typed,
  };
}

export function inPlace(
  kept: readonly Line[],
  own: readonly Line[],
  before: readonly Line[]
): readonly Line[] {
  const lines = [...kept];
  for (const line of [...own].reverse()) {
    const below = before.slice(before.findIndex(({ key }) => key === line.key) + 1);
    const at = lines.findIndex(({ key }) => below.some((each) => each.key === key));
    lines.splice(at === -1 ? lines.length : at, 0, line);
  }
  return lines;
}

export function withoutLine(lines: readonly Line[], key: string): readonly Line[] {
  const gone = lines.find((each) => each.key === key);
  if (gone === undefined) return lines;
  return lines
    .filter((each) => each.key !== key)
    .map((each) => {
      if (each.after === key) return { ...each, after: gone.after, parent: gone.parent };
      if (each.parent !== key) return each;
      return { ...each, after: each.after ?? gone.after, parent: gone.parent };
    });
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

export function placeAmong(
  issueKey: string,
  tree: AssembledTree,
  parent: string | null,
  above: string | null
): { readonly under: string; readonly after: string } | undefined {
  const under = underAddress(issueKey, parent, tree);
  if (under === undefined) return undefined;
  const after = above === null ? under : underAddress(issueKey, above, tree);
  return after === undefined ? undefined : { after, under };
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
      if (parseDispatchReference(under)?.kind !== "requirement") return undefined;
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

export function editLineRequest(
  issueKey: string,
  stored: StoredNode,
  line: Line
): WriteRequest | undefined {
  const words = goingOut(line);
  if (stored.kind === "comment" || stored.kind === "ask") return editRequest(stored, words.text);
  if (stored.revision === undefined) return undefined;
  const node = { node: nodeAddress(stored), revision: stored.revision };
  const text = asSent(words.text);
  const negative = asSent(words.negative);
  const texts: NodeOperation[] = isChange(line, "text") ? [{ ...node, op: "text", text }] : [];
  const fields: NodeOperation[] = isChange(line, "negative")
    ? [{ ...node, fields: { negative_control: negative }, op: "set" }]
    : [];
  return nodeOperationsRequest(issueKey, [...texts, ...fields]);
}

export function editRequest(stored: StoredNode, text: string): WriteRequest | undefined {
  const id = encodeURIComponent(stored.id);
  const named = stored.revision === undefined ? {} : { words_revision: stored.revision };
  if (stored.kind === "comment") {
    return {
      body: { body: text.trim(), ...named },
      method: "PATCH",
      path: `/api/v2/comments/${id}`,
    };
  }
  if (stored.kind === "ask") {
    return {
      body: { question: text.trim(), ...named },
      method: "PATCH",
      path: `/api/v2/asks/${id}`,
    };
  }
  return undefined;
}

export function storedFrom(kind: LineKind, answer: unknown): StoredNode | undefined {
  if (typeof answer !== "object" || answer === null) return undefined;
  if (kind === "post" || kind === "question") {
    const id = Reflect.get(answer, "id");
    if (typeof id !== "string") return undefined;
    const revision: unknown = Reflect.get(answer, "words_revision");
    return {
      id,
      kind: kind === "post" ? "comment" : "ask",
      ...(typeof revision === "string" ? { revision } : {}),
    };
  }
  const nodes = Reflect.get(answer, "nodes");
  if (!Array.isArray(nodes)) return undefined;
  const address: unknown = nodes[0]?.address;
  if (typeof address !== "string") return undefined;
  const route = parseDispatchReference(address);
  if (!isTreeNodeRoute(route)) return undefined;
  const revision: unknown = nodes[0]?.revision;
  return {
    id: route.id,
    kind: route.kind,
    ...(typeof revision === "string" ? { revision } : {}),
  };
}

type KeptLine = Line & { readonly typedAt?: unknown };

export function namelessTab(key: string, at: number): string {
  return `${key} ${at}`;
}

export function isNameless({ key, typed }: Line): boolean {
  return typed !== undefined && typed.by === namelessTab(key, typed.at);
}

function withTyped({ typedAt, ...line }: KeptLine): Line {
  if (typeof typedAt !== "number" || (line.typed?.at ?? Number.NEGATIVE_INFINITY) >= typedAt) {
    return line;
  }
  return { ...line, typed: { at: typedAt, by: namelessTab(line.key, typedAt) } };
}

function withTypedAt(line: Line): KeptLine {
  const { typed } = line;
  if (typed === undefined || typed.left === true) return line;
  return { ...line, typed: isNameless(line) ? undefined : typed, typedAt: typed.at };
}

type InForm = (request: WriteRequest, key: string) => WriteRequest;

const inForm = <W extends FrozenWrite>(frozen: W, form: InForm): W => ({
  ...frozen,
  request: form(frozen.request, frozen.key),
});

const requestsInForm = ({ create, edit, ...line }: KeptLine, form: InForm): KeptLine => ({
  ...line,
  ...(create === undefined ? {} : { create: inForm(create, form) }),
  ...(edit === undefined ? {} : { edit: inForm(edit, form) }),
});

const lineToKeep = (line: Line) => requestsInForm(withTypedAt(line), asFirstSent);

export function keptText(lines: readonly Line[]): string {
  return JSON.stringify(lines.map(lineToKeep));
}

export function keptTextWithoutName(lines: readonly Line[], tab: string): string {
  return JSON.stringify(
    lines.map((line) =>
      line.typed?.by === tab ? { ...lineToKeep(line), typed: undefined } : lineToKeep(line)
    )
  );
}

export function linesOfKept(raw: string | null): readonly Line[] {
  if (raw === null) return [];
  try {
    const held: unknown = JSON.parse(raw);
    if (!Array.isArray(held)) return [];
    const kept = (held as KeptLine[]).filter((line) => isLineKey(line.key));
    return withoutRested(kept.map((line) => requestsInForm(withTyped(line), movedUnderKey)));
  } catch {
    return [];
  }
}

export function readLines(login: string | undefined, issueKey: string): readonly Line[] {
  if (login === undefined) return [];
  try {
    return linesOfKept(window.localStorage.getItem(keptLinesEntry(login, issueKey)));
  } catch {
    return [];
  }
}

export function keepLines(
  login: string | undefined,
  issueKey: string,
  lines: readonly Line[]
): void {
  if (login === undefined) return;
  try {
    const key = keptLinesEntry(login, issueKey);
    if (lines.length === 0) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, keptText(lines));
  } catch {
    return;
  }
}

export interface DrawnItem {
  readonly id: string;
  readonly depth: number;
  readonly parent: string | null;
}

export interface SiblingPlaces {
  readonly siblings: ReadonlyMap<string | null, readonly string[]>;
  readonly position: ReadonlyMap<string, number>;
}

export function siblingPlaces(items: readonly DrawnItem[]): SiblingPlaces {
  const siblings = new Map<string | null, string[]>();
  const position = new Map<string, number>();
  for (const item of items) {
    const list = siblings.get(item.parent) ?? [];
    list.push(item.id);
    position.set(item.id, list.length);
    siblings.set(item.parent, list);
  }
  return { position, siblings };
}

export function drawnItems(
  tree: AssembledTree,
  kept: readonly Line[],
  folded: ReadonlySet<string>
): readonly DrawnItem[] {
  const lines = kept.filter((line) => {
    const row = editedRow(line);
    return row === undefined || (!tree.rows.has(row) && !isAtRest(line));
  });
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
