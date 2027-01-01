import type { DisplayTree, SearchResultKind } from "@legion/contracts";
import { mentionName } from "@legion/contracts/dispatch-mention-sign";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import type {
  DispatchWriting,
  DispatchWritingBoxRow,
} from "@legion/contracts/dispatch-writing-boxes";
import { AGENT_LIST_REFILLING } from "../../api/client";
import { issueNumber, issueProject } from "../../lib/issue-key";
import { partyLink } from "./party-mention";
import type { AgentStateWords } from "./SessionName";
import type { TaskCommentScope } from "./task-comments";
import type { TextSource } from "./text-references";

export const REF_PICKER_KINDS = [
  "issue",
  "document",
  "requirement",
  "check",
  "document-block",
  "ask",
  "ask-part",
  "comment",
  "comment-block",
  "message",
  "message-block",
  "component",
  "agent",
  "role",
  "person",
] as const;

export type RefPickerKind = (typeof REF_PICKER_KINDS)[number];

const REF_PICKER_PARTY_KINDS = ["person", "agent", "role"] as const;

export type RefPickerPartyKind = (typeof REF_PICKER_PARTY_KINDS)[number];

function isPartyKind(kind: RefPickerRow["kind"]): kind is RefPickerPartyKind {
  return REF_PICKER_PARTY_KINDS.some((party) => party === kind);
}

export const REF_PICKER_SEARCHED_KINDS: readonly SearchResultKind[] = [
  "issue",
  "document",
  "ask",
  "comment",
  "message",
];

export const REF_PICKER_QUERY_MIN = 2;

export const REF_PICKER_SEARCH_LIMIT = 8;

export const REF_PICKER_TEXT_MAX = 120;

export const REF_PICKER_KIND_NAMES: Record<RefPickerKind, string> = {
  agent: "Agent",
  ask: "Ask",
  "ask-part": "Ask part",
  check: "Check",
  comment: "Comment",
  "comment-block": "Comment block",
  component: "Component",
  document: "Artifact",
  "document-block": "Document block",
  issue: "Issue",
  message: "Message",
  "message-block": "Message block",
  person: "Person",
  requirement: DISPATCH_NAMES.statement,
  role: "Role",
};

export type RefPickerDoor = "all" | "parties" | "issues";

export const REF_PICKER_DOORS: readonly RefPickerDoor[] = ["all", "parties", "issues"];

export const REF_PICKER_TRIGGERS: readonly {
  readonly chars: string;
  readonly door: RefPickerDoor;
}[] = [
  { chars: "[[", door: "all" },
  { chars: "@", door: "parties" },
  { chars: "#", door: "issues" },
];

export function matchesPickerDoor(kind: RefPickerRow["kind"], door: RefPickerDoor): boolean {
  return (
    kind !== "date" &&
    (door === "all" || (door === "issues" ? kind === "issue" : isPartyKind(kind)))
  );
}

export type RefPickerParts =
  | { readonly kind: "blocks"; readonly address: string }
  | { readonly kind: "documents"; readonly session: string };

export interface RefPickerAgent {
  readonly sessionId: string;
  readonly storedTitle: string;
  readonly words: string;
}

export interface RefPickerRow {
  readonly id: string;
  readonly kind: RefPickerKind | "date";
  readonly label: string;
  readonly detail: string;
  readonly seen?: string;
  readonly reference: string;
  readonly held?: boolean;
  readonly parts?: RefPickerParts;
  readonly prose?: {
    readonly markdown: string;
    readonly tree: DisplayTree;
    readonly source: TextSource | undefined;
    readonly taskComments: TaskCommentScope;
  };
  readonly agent?: RefPickerAgent;
}

function pickerName(value: string, kind?: RefPickerRow["kind"]): string {
  const name = kind === "document" ? value.replace(/\.[a-z0-9]+$/iu, "") : value;
  return name
    .toLocaleLowerCase()
    .replace(/[-_.\s]+/gu, " ")
    .trim();
}

function issueNumberOf(query: string): number | undefined {
  const text = query.trim();
  if (!/^[0-9]{1,9}$/u.test(text)) return undefined;
  const number = Number(text);
  return number > 0 ? number : undefined;
}

function keyedIssue(
  row: RefPickerRow,
  key: string,
  number: number | undefined,
  numberProject: string | undefined
): boolean {
  if (row.kind !== "issue") return false;
  if (row.detail.replace(/-/gu, "").toLocaleLowerCase() === key) return true;
  return (
    number !== undefined &&
    Number(issueNumber(row.detail)) === number &&
    (numberProject === undefined ||
      numberProject === "" ||
      issueProject(row.detail) === numberProject)
  );
}

export function rankPickerRows(
  rows: readonly RefPickerRow[],
  query: string,
  numberProject?: string
): RefPickerRow[] {
  const needle = pickerName(query);
  if (needle === "") return [...rows];
  const key = query.replace(/[-\s]+/gu, "").toLocaleLowerCase();
  const number = issueNumberOf(query);
  const exactKey: RefPickerRow[] = [];
  const exactName: RefPickerRow[] = [];
  const prefix: RefPickerRow[] = [];
  const other: RefPickerRow[] = [];
  for (const row of rows) {
    const name = pickerName(row.label, row.kind);
    if (keyedIssue(row, key, number, numberProject)) {
      exactKey.push(row);
    } else if (name === needle) {
      exactName.push(row);
    } else if (name.startsWith(needle)) {
      prefix.push(row);
    } else {
      other.push(row);
    }
  }
  return [...exactKey, ...exactName, ...prefix, ...other];
}

export function matchesQuery(row: RefPickerRow, query: string): boolean {
  if (query === "") return true;
  const needle = query.trim().toLocaleLowerCase();
  const name = pickerName(query);
  return (
    (name !== "" && pickerName(row.label, row.kind).includes(name)) ||
    row.label.toLocaleLowerCase().includes(needle) ||
    row.detail.toLocaleLowerCase().includes(needle) ||
    row.reference.toLocaleLowerCase().includes(needle)
  );
}

export interface RefPickerTrigger {
  readonly door: RefPickerDoor;
  readonly chars: string;
  readonly start: number;
  readonly query: string;
  readonly inAddress: boolean;
}

function atWordBoundary(before: string, start: number): boolean {
  if (start === 0) return true;
  return /[\s([{"']/u.test(before.charAt(start - 1));
}

const LINK_WORDS_AHEAD = /^(?:[^[\]\\\n]|\\.)*\]\(/u;

const LINK_ADDRESS_BEHIND = /\]\([^\s)]*$/u;

const ADDRESS_END_AHEAD = /^(?:[\s)]|$)/u;

export type RefPickerLinks = "markdown" | "marks";

export function readTrigger(
  text: string,
  caret = text.length,
  links: RefPickerLinks = "markdown",
  doors: readonly RefPickerDoor[] = REF_PICKER_DOORS
): RefPickerTrigger | undefined {
  const markdown = links === "markdown";
  if (markdown && LINK_WORDS_AHEAD.test(text.slice(caret))) return undefined;
  const before = text.slice(0, caret);
  const opened = markdown ? LINK_ADDRESS_BEHIND.exec(before) : null;
  if (opened !== null && !ADDRESS_END_AHEAD.test(text.slice(caret))) return undefined;
  const address = opened === null ? undefined : opened.index + "](".length;
  let found: RefPickerTrigger | undefined;
  for (const { chars, door } of REF_PICKER_TRIGGERS) {
    if (!doors.includes(door)) continue;
    const start = before.lastIndexOf(chars);
    if (start < 0 || (found !== undefined && start < found.start)) continue;
    if (address !== undefined && start < address) continue;
    if (markdown && address === undefined && LINK_ADDRESS_BEHIND.test(before.slice(0, start))) {
      continue;
    }
    if (!atWordBoundary(before, start)) continue;
    const query = before.slice(start + chars.length);
    if (!/^\s|[^\S ]|\]/u.test(query)) {
      found = { chars, door, inAddress: address !== undefined, query, start };
    }
  }
  return found;
}

export interface RefPickerInsertion {
  readonly text: string;
  readonly start: number;
  readonly end: number;
  readonly trigger: string;
  readonly link?: { readonly href: string; readonly words: string };
}

export function insertionText(
  row: RefPickerRow,
  trigger: Pick<RefPickerTrigger, "inAddress">
): string {
  return isPartyKind(row.kind) && !trigger.inAddress
    ? partyLink(row.label, row.reference)
    : row.reference;
}

export function insertionFor(
  row: RefPickerRow,
  trigger: RefPickerTrigger,
  caret: number
): RefPickerInsertion {
  const text = insertionText(row, trigger);
  const insertion = { end: caret, start: trigger.start, text, trigger: trigger.chars };
  return text === row.reference
    ? insertion
    : { ...insertion, link: { href: row.reference, words: mentionName(row.label) } };
}

export function applyInsertion(
  text: string,
  insertion: RefPickerInsertion
): { readonly text: string; readonly caret: number } {
  return {
    caret: insertion.start + insertion.text.length,
    text: text.slice(0, insertion.start) + insertion.text + text.slice(insertion.end),
  };
}

export type RefPickerKeyResult =
  | { readonly action: "ignored" }
  | { readonly action: "moved" }
  | { readonly action: "closed" }
  | { readonly action: "opened-date" }
  | { readonly action: "opened-parts" }
  | { readonly action: "took"; readonly insertion: RefPickerInsertion };

export type RefPickerState = "rows" | "loading" | "empty" | "unreachable";

export const REF_PICKER_WORDS: Record<Exclude<RefPickerState, "rows">, string> = {
  empty: "No reference matches.",
  loading: "Loading references…",
  unreachable: "Could not load references — Dispatch unreachable.",
};

export type RefPickerParties = "listed" | "loading" | "refilling" | "unreachable";

export const REF_PICKER_PARTY_WORDS: Record<"loading" | "unreachable", string> = {
  loading: "Loading live agents…",
  unreachable: "Could not load live agents — Envoy listener unreachable.",
};

export const REF_PICKER_PARTS_WORDS: Record<
  RefPickerParts["kind"],
  { readonly control: string; readonly none: string }
> = {
  blocks: { control: "Blocks", none: "No blocks." },
  documents: { control: "Artifacts", none: "No artifacts." },
};

export const REF_PICKER_INSTRUCTION = "Type to search.";

const REF_PICKER_STOPPED_ROLE = "not running, not told";

export const REF_PICKER_COMMENT_STOPPED_ROLE = "not running: a mention waits an hour for it";

export interface RefPickerWords {
  readonly label: string;
  readonly kinds: Readonly<Record<RefPickerKind, string>>;
  readonly instruction: string;
  readonly parts: Readonly<
    Record<RefPickerParts["kind"], { readonly control: string; readonly none: string }>
  >;
  readonly states: Readonly<Record<Exclude<RefPickerState, "rows">, string>>;
  readonly parties: Readonly<Record<Exclude<RefPickerParties, "listed">, string>>;
  readonly stoppedRole: string;
  readonly commentStoppedRole: string;
  readonly marks?: AgentStateWords;
  readonly sessionNames?: "shown";
}

export const REF_PICKER_DEFAULT_WORDS: RefPickerWords = {
  commentStoppedRole: REF_PICKER_COMMENT_STOPPED_ROLE,
  instruction: REF_PICKER_INSTRUCTION,
  kinds: REF_PICKER_KIND_NAMES,
  label: "References",
  parties: { ...REF_PICKER_PARTY_WORDS, refilling: AGENT_LIST_REFILLING },
  parts: REF_PICKER_PARTS_WORDS,
  states: REF_PICKER_WORDS,
  stoppedRole: REF_PICKER_STOPPED_ROLE,
};

const KEEPS_ROLE_MENTIONS: Partial<Record<DispatchWriting, true>> = {
  comment: true,
  suggestion: true,
};

const COMMENT_WORDS = new WeakMap<RefPickerWords, RefPickerWords>();

export function pickerWordsFor(
  words: RefPickerWords,
  writing: DispatchWritingBoxRow
): RefPickerWords {
  if (!writing.delivers || KEEPS_ROLE_MENTIONS[writing.write] !== true) return words;
  let comment = COMMENT_WORDS.get(words);
  if (comment === undefined) {
    comment = { ...words, stoppedRole: words.commentStoppedRole };
    COMMENT_WORDS.set(words, comment);
  }
  return comment;
}

export const REF_PICKER_ASK_ANSWER_WORDS: RefPickerWords = {
  ...REF_PICKER_DEFAULT_WORDS,
  stoppedRole: "not running: an answer and Ask back wait for it",
};
