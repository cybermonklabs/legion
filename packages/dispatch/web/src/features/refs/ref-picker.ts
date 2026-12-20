import { mentionName } from "@legion/contracts/dispatch-mention-sign";
import type {
  DispatchWriting,
  DispatchWritingBoxRow,
} from "@legion/contracts/dispatch-writing-boxes";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { DisplayTree, SearchResultKind } from "../../api/types";
import { partyLink } from "./party-mention";
import type { AgentStateWords } from "./SessionName";
import type { TaskCommentScope } from "./task-comments";
import type { TextSource } from "./text-references";

/**
 * The reference picker's rows, their order and the text a pick inserts: one module, so the three
 * hosts that draw it - the shared text field, the document body and the agent live conversation -
 * cannot drift into three pickers. It owns no textarea and no ProseMirror: a host reads the text
 * before its caret, draws the rows in the order this module ranks them, passes each key to it,
 * and applies the insertion it hands back.
 *
 * `useRefPicker.ts` reads the server for the rows; `RefPickerList.tsx` draws them.
 */

/** Every kind the picker reaches, which is every kind a reference can name, in every box. A block
 *  is its holder's kind in its own right: its rows come from another read (the holder's `part_of`
 *  backlinks) and are rows of their own kind. A document of an agent's conversation is a
 *  `document` like an issue's or a project's, reached by opening the agent's row
 *  (`GET /api/v1/agents/{session_id}/artifacts`) as a block is reached by opening its holder's:
 *  the search index holds no such file. */
export const REF_PICKER_KINDS = [
  "issue",
  "document",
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

/** The parties: the kinds whose pick inserts a worded link rather than a bare address (R4),
 *  anywhere but a link's address (`insertionText`). */
const REF_PICKER_PARTY_KINDS = ["person", "agent", "role"] as const;

export type RefPickerPartyKind = (typeof REF_PICKER_PARTY_KINDS)[number];

function isPartyKind(kind: RefPickerKind): kind is RefPickerPartyKind {
  return REF_PICKER_PARTY_KINDS.some((party) => party === kind);
}

/** The kinds the search route ranks. The picker searches them once the reader has typed a query;
 *  before that it lists only the issues and documents the reader opened lately (`readRecents`). */
export const REF_PICKER_SEARCHED_KINDS: readonly SearchResultKind[] = [
  "issue",
  "document",
  "ask",
  "comment",
  "message",
];

/** The shortest query the picker searches, which is the shortest the search route takes but for
 *  one digit: the `#` door searches a single digit as an issue's number (`useRefPicker`). */
export const REF_PICKER_QUERY_MIN = 2;

/** How many hits one keystroke's search asks for. The picker is a list to pick from, not a
 *  search results page: a reader who cannot see their target in eight rows types another letter.
 */
export const REF_PICKER_SEARCH_LIMIT = 8;

/** How much of a snippet or of a block's text a row shows: enough to tell two rows apart, short
 *  enough that a row stays one line. */
export const REF_PICKER_TEXT_MAX = 120;

/** What one row of each kind is, which is the label its icon carries for a reader who cannot
 *  see it (`RefKindIcon`), and the kind a row is read as wherever its host has no words of its
 *  own (`RefPickerWords.kinds`). */
export const REF_PICKER_KIND_NAMES: Record<RefPickerKind, string> = {
  agent: "Agent",
  ask: "Ask",
  "ask-part": "Ask part",
  comment: "Comment",
  "comment-block": "Comment block",
  component: "Component",
  document: "Document",
  "document-block": "Document block",
  issue: "Issue",
  message: "Message",
  "message-block": "Message block",
  person: "Person",
  role: "Role",
};

/** The trigger selects the kinds a picker lists. */
export type RefPickerDoor = "all" | "parties" | "issues";

/** The characters that open each door, longest first so `[[` is read before the `[` of nothing.
 *  A door opens only at a word boundary (`readTrigger`). */
export const REF_PICKER_TRIGGERS: readonly {
  readonly chars: string;
  readonly door: RefPickerDoor;
}[] = [
  { chars: "[[", door: "all" },
  { chars: "@", door: "parties" },
  { chars: "#", door: "issues" },
];

export function matchesPickerDoor(kind: RefPickerKind, door: RefPickerDoor): boolean {
  return door === "all" || (door === "issues" ? kind === "issue" : isPartyKind(kind));
}

/** What a row opens, for a row that holds anything a reference can name on its own, by what it
 *  holds: a node's blocks, read as the `part_of` backlinks of the node's address, or an agent's
 *  documents, read as its conversation's artifacts by its session. A host opens them with
 *  `openParts`. */
export type RefPickerParts =
  | { readonly kind: "blocks"; readonly address: string }
  | { readonly kind: "documents"; readonly session: string };

/** The session a party's row names: a session's row its own, and a role's row the session that
 *  holds the role. The list draws it through `AgentName`, with its running state, in place of
 *  `words` (`RefRowLabel`, `RefRowDetail`). */
export interface RefPickerAgent {
  readonly sessionId: string;
  /** The session's title as the agent list gave it: its name when the registry has none. */
  readonly storedTitle: string;
  /** The row's own words for the session, as `useAgentText` names it: the whole label of a
   *  session's row, and the head of a role's detail. */
  readonly words: string;
}

/** One row of the picker. `id` is unique within one open: it is the row's React key and the
 *  value a host puts in `aria-activedescendant`. */
export interface RefPickerRow {
  readonly id: string;
  readonly kind: RefPickerKind;
  /** The row's own words - an issue's title, a party's name, a block's first words - which the
   *  browser-side filter matches and the list draws. A row worded with a record's own text is
   *  that text - as written, or for a comment or a message its words without its HTML comments
   *  (`hitLabel`) - cut where no reference crosses the cut (`headRefs`). */
  readonly label: string;
  /** The line under the label: where the row is, or what it is. Empty for a row with nothing to
   *  add. */
  readonly detail: string;
  /** For a party's row, when the session it names was last seen, ISO: the list draws it after
   *  `detail` as a relative `<Timestamp>`, the exact time on its `title` (`RefRowDetail`). It is
   *  no search term (`matchesQuery`): a reader finds a session by its name or its folder. */
  readonly seen?: string;
  /** The `dispatch://` address the row names. */
  readonly reference: string;
  /** Visible while a newer query is pending, but not selectable. */
  readonly held?: boolean;
  readonly parts?: RefPickerParts;
  /** For a row worded with a record's own text - a hit's matched words, the head of a block - that
   *  text whole, the tree the server read it into, which the list draws as its plain words
   *  (`RefRowLabel`), and the record it is, whose document names a `#id` in it. Absent where the
   *  server sent no tree, and the list draws `label` as written. Each such tree is a cut of its
   *  record's text, so `taskComments` is the cut's scope, which says which of its `<!-- -->`
   *  nodes are the task form's comment (`TaskCommentScope`). */
  readonly prose?: {
    readonly markdown: string;
    readonly tree: DisplayTree;
    readonly source: TextSource | undefined;
    readonly taskComments: TaskCommentScope;
  };
  /** For a party's row that names an agent, that agent (`RefPickerAgent`). */
  readonly agent?: RefPickerAgent;
}

function pickerName(value: string, kind?: RefPickerKind): string {
  const name = kind === "document" ? value.replace(/\.[a-z0-9]+$/iu, "") : value;
  return name
    .toLocaleLowerCase()
    .replace(/[-_.\s]+/gu, " ")
    .trim();
}

/** The issue number a query is when it is a bare number, as the search route reads one
 *  (`searchKeyForms`): one to nine digits naming a number above zero. A blank, a zero or any
 *  other character is no number. */
function issueNumberOf(query: string): number | undefined {
  const text = query.trim();
  if (!/^[0-9]{1,9}$/u.test(text)) return undefined;
  const number = Number(text);
  return number > 0 ? number : undefined;
}

/** Whether an issue's row is the issue the query names by key: its key in any case, compact or
 *  with a space for the hyphen, or a bare number, which names that number's issue of
 *  `numberProject`, or of every project when the box has none (an empty one is none, as the
 *  route reads `number_project`). An issue row's detail is its key. */
function keyedIssue(
  row: RefPickerRow,
  key: string,
  number: number | undefined,
  numberProject: string | undefined
): boolean {
  if (row.kind !== "issue") return false;
  if (row.detail.replace(/-/gu, "").toLocaleLowerCase() === key) return true;
  const dash = row.detail.lastIndexOf("-");
  return (
    number !== undefined &&
    dash > 0 &&
    Number(row.detail.slice(dash + 1)) === number &&
    (numberProject === undefined ||
      numberProject === "" ||
      row.detail.slice(0, dash) === numberProject)
  );
}

/** The rows in display and keyboard order. The caller supplies search hits before local
 *  matches. `numberProject` is the project a bare number is read in, as the search request's
 *  `number_project` names it. */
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

/** Whether a row the browser filters - a party, a component, a block, all of them listed whole -
 *  matches what the reader has typed. The search hits are not filtered again here: the server
 *  ranked them for this query by meaning, and a second match on the letters alone would drop the
 *  hits meaning search found. */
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

/** The door a trigger opened, the characters that opened it, where its first character sits in
 *  the text the host read, and what the reader has typed after it. */
export interface RefPickerTrigger {
  readonly door: RefPickerDoor;
  /** The door's own characters, as the reader typed them: `@`, `#` or `[[`. A host whose
   *  document can move under an open list refuses a pick whose stretch no longer starts with
   *  them (`@legion/proof-editor`'s `insertReference`). */
  readonly chars: string;
  readonly start: number;
  /** The words after the trigger, including spaces typed between or after words. */
  readonly query: string;
  /** Whether the trigger stands in a written link's address (`[the plan](#pl`): a pick there
   *  writes the address alone, since the link around it already has its words and a mention
   *  there would be a link inside a link. */
  readonly inAddress: boolean;
}

/** A trigger opens only at a word boundary - the start of the text, or after a space, a line
 *  break or an opening bracket or quote - so `issue#5` opens nothing, and a `#` that starts a
 *  line is still the Markdown heading it becomes as soon as the reader types the space. */
function atWordBoundary(before: string, start: number): boolean {
  if (start === 0) return true;
  return /[\s([{"']/u.test(before.charAt(start - 1));
}

/** The text after a caret that stands in a link's words: the rest of those words, then the `](`
 *  that closes them. The words hold no line break and no bracket but an escaped one
 *  (`partyLink`), so text after a caret that only comes before some later link does not match. */
const LINK_WORDS_AHEAD = /^(?:[^[\]\\\n]|\\.)*\]\(/u;

/** The text before a caret that stands in a link's address: the `](` that opens it, then no
 *  space and no `)` since. Read of the text before a trigger, it says the trigger was typed in a
 *  link's address. */
const LINK_ADDRESS_BEHIND = /\]\([^\s)]*$/u;

/** The text after a caret that ends the address the caret stands in: the space, the line break
 *  or the `)` that ends it, or the end of the text. */
const ADDRESS_END_AHEAD = /^(?:[\s)]|$)/u;

/** How a host's text holds a link. `markdown`: a textarea or an assistant-ui composer,
 *  whose text is the Markdown the reader types, so a link's words and its address are
 *  characters of it. `marks`: a ProseMirror document, where a link is a mark over its words and
 *  the address is the mark's, so the text holds neither, and a `[` or a `](` in it is only the
 *  characters the reader typed. */
export type RefPickerLinks = "markdown" | "marks";

/**
 * The door open at `caret` in `text`, read from the text before it: the last trigger the reader
 * typed that still stands - at a word boundary, with no space typed since. Undefined when none
 * does, which is how the picker closes on a space and how it never opens mid-word. Nor does it
 * stand past a `]`, nor, in a host whose links are Markdown, anywhere in a written link's words:
 * the `@` a mention's words start with (`[@Planner](dispatch://agent/…)`) follows a `[`, and the
 * picker must open neither over the mention it has just written nor where the reader moves the
 * caret into one, since a pick there would write a link inside a link. In such a link's address
 * a door opens on a trigger typed in that address - `[the plan](#pl`, `[the plan](@`,
 * `[the plan]([[go` - and says so (`inAddress`), so its pick writes the address alone; a trigger
 * before the address's first character is not this door, which is why the caret in a mention's
 * own address opens nothing. A pick writes over the trigger through the caret and no further, so
 * such a door stands only where the caret ends the address - at the end of the text, or before
 * the space or the `)` that ends it - where the pick writes the address whole: before the rest
 * of an address it would leave that rest behind its own (`[the plan](dispatch://CORE-1an)`),
 * and once the caret is past the `)` that closes an address, a trigger in that address is no
 * door at all (`[the plan](#plan)` with the caret at its end). A host whose links are marks has
 * no link in its text to stand in, so none of this reads it and no trigger stands in an
 * address. The caret defaults to the end of the text.
 */
export function readTrigger(
  text: string,
  caret = text.length,
  links: RefPickerLinks = "markdown"
): RefPickerTrigger | undefined {
  const markdown = links === "markdown";
  if (markdown && LINK_WORDS_AHEAD.test(text.slice(caret))) return undefined;
  const before = text.slice(0, caret);
  // The address the caret stands in begins after the `](` that opens it.
  const opened = markdown ? LINK_ADDRESS_BEHIND.exec(before) : null;
  if (opened !== null && !ADDRESS_END_AHEAD.test(text.slice(caret))) return undefined;
  const address = opened === null ? undefined : opened.index + "](".length;
  let found: RefPickerTrigger | undefined;
  for (const { chars, door } of REF_PICKER_TRIGGERS) {
    const start = before.lastIndexOf(chars);
    if (start < 0 || (found !== undefined && start < found.start)) continue;
    if (address !== undefined && start < address) continue;
    // A trigger typed in an address the caret has since left, past its `)`.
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

/** What a pick writes into the draft, and the stretch of it the write replaces: the trigger the
 *  reader typed and the query after it, through the caret. The text after the caret is untouched,
 *  which is what keeps a pick in the middle of a sentence from eating the rest of it. */
export interface RefPickerInsertion {
  readonly text: string;
  readonly start: number;
  readonly end: number;
  /** The characters the picker opened on, which `[start, end)` begins with: a host whose
   *  document other writers share hands them on, so a stretch that has moved under the open
   *  list is refused rather than written over (`RefPickerTrigger.chars`). */
  readonly trigger: string;
  /** A mention's pick, for a host that writes marks rather than Markdown: the words the mention
   *  shows and the address it names (R4). `text` is that same mention written as Markdown,
   *  which is what a textarea host writes; a ProseMirror host writes these two instead, a
   *  link mark over the words, since plain text holding that Markdown is stored escaped. A party
   *  picked in a link's address is its bare address, as any other pick is, and carries none. */
  readonly link?: { readonly href: string; readonly words: string };
}

/** The text a pick of `row` at `trigger` inserts: a party as its mention (`partyLink`); every
 *  other kind, and any kind in a link's address, as the bare address, which the renderer draws by
 *  its target's own title (R8) and which there completes the link the reader is writing. */
export function insertionText(
  row: RefPickerRow,
  trigger: Pick<RefPickerTrigger, "inAddress">
): string {
  return isPartyKind(row.kind) && !trigger.inAddress
    ? partyLink(row.label, row.reference)
    : row.reference;
}

/** The insertion a pick of `row` makes in a draft whose caret is at `caret`. */
export function insertionFor(
  row: RefPickerRow,
  trigger: RefPickerTrigger,
  caret: number
): RefPickerInsertion {
  const text = insertionText(row, trigger);
  const insertion = { end: caret, start: trigger.start, text, trigger: trigger.chars };
  // A pick that writes more than its bare address writes a mention, which a host that writes
  // marks takes apart. Its words are the characters of the mark's text, which the document's own
  // Markdown writer escapes as it stores them, so they are the name as it is.
  return text === row.reference
    ? insertion
    : { ...insertion, link: { href: row.reference, words: mentionName(row.label) } };
}

/** `insertion` applied to a plain string, with the caret that follows it: what a textarea
 *  host writes back. A ProseMirror or assistant-ui host maps the same offsets into its own
 *  document instead. */
export function applyInsertion(
  text: string,
  insertion: RefPickerInsertion
): { readonly text: string; readonly caret: number } {
  return {
    caret: insertion.start + insertion.text.length,
    text: text.slice(0, insertion.start) + insertion.text + text.slice(insertion.end),
  };
}

/** What the picker did with a key the host handed it. Anything but `ignored` is the picker's:
 *  the host stops the key, and on `took` applies the insertion. */
export type RefPickerKeyResult =
  | { readonly action: "ignored" }
  | { readonly action: "moved" }
  | { readonly action: "closed" }
  | { readonly action: "opened-parts" }
  | { readonly action: "took"; readonly insertion: RefPickerInsertion };

/** What the list is, while it is not a list of rows. A host draws the words below. */
export type RefPickerState = "rows" | "loading" | "empty" | "unreachable";

/** The words of each state the list has no rows for, in the composer's own shapes
 *  (`MentionComposer.tsx`: "Loading live agents…", "No live agents match.", "Could not load live
 *  agents — Envoy listener unreachable."). `unreachable` is a Dispatch read that failed: the
 *  agent list is Envoy's, and where it stands is said by its own line (`RefPickerParties`). */
export const REF_PICKER_WORDS: Record<Exclude<RefPickerState, "rows">, string> = {
  empty: "No reference matches.",
  loading: "Loading references…",
  unreachable: "Could not load references — Dispatch unreachable.",
};

/** What the live registry read behind the agent and role rows is, while it is not a list the
 *  picker can draw from. Every view that reads that list says which of these holds where it
 *  would otherwise look like an absence - the Agents page, the live view, an ask's recipients -
 *  and the picker, where the agents and the roles would be, is one of them. `listed` is a read
 *  that answered: the rows are the list. */
export type RefPickerParties = "listed" | "loading" | "refilling" | "unreachable";

/** The words of the two party states the shared refilling notice does not own, in the shapes
 *  the composer's own suggestion list used before the picker replaced it. */
export const REF_PICKER_PARTY_WORDS: Record<"loading" | "unreachable", string> = {
  loading: "Loading live agents…",
  unreachable: "Could not load live agents — Envoy listener unreachable.",
};

/** The words of each kind of parts: the control on a row that holds them (`RefPartsControl`),
 *  and the line under a row whose parts the reader opened and whose read answered none - an
 *  agent's conversation that holds no file, or a node that holds no block. Without that line an
 *  opened row that lists nothing reads as a control that did nothing. */
export const REF_PICKER_PARTS_WORDS: Record<
  RefPickerParts["kind"],
  { readonly control: string; readonly none: string }
> = {
  blocks: { control: "Blocks", none: "No blocks." },
  documents: { control: "Documents", none: "No documents." },
};

/** What the picker shows while it needs a query. */
export const REF_PICKER_INSTRUCTION = "Type to search.";

/** What a role's row says after its role where no running session holds it, in the picker's own
 *  words, for a write that tells nobody it names: a message reaches its one target alone, an ask
 *  keeps its mentions as references, an edit of a comment changes its words and delivers nothing,
 *  and so on. A comment of the issue says `REF_PICKER_COMMENT_STOPPED_ROLE` instead
 *  (`pickerWordsFor`), and the ask card's answer box `REF_PICKER_ASK_ANSWER_WORDS`'s words. */
const REF_PICKER_STOPPED_ROLE = "not running, not told";

/** What a role's row says of a role no running session holds while the box writes a comment of
 *  the issue the role is of (`pickerWordsFor`, which every `MentionField` applies to its write):
 *  the conversation's composer of an issue, a reply in an ask's thread, a decision's Change, the
 *  broadcast box in comment mode, and the issue page's box (`BOX_PICKER_LINES.stopped_role_kept`,
 *  the same words). Every role such a box offers as not running is one of the issue's own
 *  (`stoppedRoleOptions`), and Dispatch keeps a comment's mention of an unheld role of the
 *  comment's own issue for the role's first holder, whom the listener hands it within its one-hour
 *  keep (`keptForIssueRole` in the Go API's comment_delivery.go), as the ask card's answer box says
 *  of an answer. */
export const REF_PICKER_COMMENT_STOPPED_ROLE = "not running: a mention waits an hour for it";

/**
 * The picker's words, including the kind names a screen reader reads for its flat list.
 * The issue page supplies its own words through `OutlineLook.picker`. The ask card's answer
 * box uses `REF_PICKER_ASK_ANSWER_WORDS` for its stopped-role notice. Other hosts use
 * `REF_PICKER_DEFAULT_WORDS`.
 */
export interface RefPickerWords {
  readonly label: string;
  /** The kind of each row, read after the row's own words, since the flat list draws no heading
   *  over a kind's rows (`RefPickerList`). */
  readonly kinds: Readonly<Record<RefPickerKind, string>>;
  readonly instruction: string;
  readonly parts: Readonly<
    Record<RefPickerParts["kind"], { readonly control: string; readonly none: string }>
  >;
  readonly states: Readonly<Record<Exclude<RefPickerState, "rows">, string>>;
  readonly parties: Readonly<Record<Exclude<RefPickerParties, "listed">, string>>;
  /** What a role's row says of a role no running session holds, for a write that tells nobody it
   *  names. */
  readonly stoppedRole: string;
  /** What it says instead while the box writes a comment of the issue, which keeps its mention for
   *  the role's next session (`pickerWordsFor`). */
  readonly commentStoppedRole: string;
  /** What the state mark before the agent a party's row names says (`AgentName`'s
   *  `stateWords`); with none - `REF_PICKER_DEFAULT_WORDS` gives none - `AgentName`'s own. */
  readonly marks?: AgentStateWords;
  /** What a party's row names its agent by, as the image the row draws that agent as
   *  (`RowAgent`) and at the head of a role's detail: `"shown"`, the name the row draws
   *  (`AgentText.sessionShown`), which inside `NoTooltips` is the page's word for a session nobody
   *  titled; with none - `REF_PICKER_DEFAULT_WORDS` gives none - the session's text
   *  (`AgentText.sessionText`), its short form `session:<8>…` for a session nobody titled. */
  readonly sessionNames?: "shown";
}

/** The picker's own words: the constants above, and the refilling notice every view of the agent
 *  list says (`AGENT_LIST_REFILLING`). Every host draws them but the issue page's box, which has
 *  its own, and the ask card's answer box, which says its own of a stopped role. A box draws them
 *  as its write chooses (`pickerWordsFor`, in `MentionField`). */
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

/** The writes Dispatch keeps a mention of: a comment of the issue, and a suggestion, which it
 *  takes as one. Its mention of a role of its own issue that no session holds is kept for the
 *  role's next session (`keptForIssueRole`). Every other write tells such a role nothing. A reply
 *  to a message is a message, which reaches its one target alone (`messages.go` in the Go API). An
 *  ask keeps its mentions as references and delivers to nobody (`asks.go`). An edit of a comment
 *  changes its words and delivers nothing (`editCommentAs`). */
const KEEPS_ROLE_MENTIONS: Partial<Record<DispatchWriting, true>> = {
  comment: true,
  suggestion: true,
};

/** Each host's words as a box draws them while it writes a comment of the issue, made once per
 *  host's words, so a render hands the picker the same words it handed it before. */
const COMMENT_WORDS = new WeakMap<RefPickerWords, RefPickerWords>();

/** `words` as a box draws them for the write its row of the writing list names (`writing`, the
 *  row `MentionField` takes): a stopped role's row says the host's `commentStoppedRole` where the
 *  write is a comment of the issue and the box's parties are told (`delivers`: a suggestion's
 *  replacement is words for the document, which tell nobody), and its `stoppedRole` for every
 *  other write. */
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

/** The picker's own words in the ask card's answer box, but for what a role's row says of a role
 *  no running session holds. That box makes two writes, and both keep what they send for such a
 *  role. Answer goes to each agent and role its text names (`answerPartiesOf` in the Go API's
 *  ask_transitions.go), and the outbox keeps the answer for a role nobody holds, so a session that
 *  claims the role within three hours is handed it (`maxRoleKeeps` in outbox/role_expiry.go, of
 *  the listener's one-hour `roleKeepWindow`). Ask back is a comment of the ask's issue, and every
 *  role the box offers as not running is one of that issue's own, so its mention is kept for the
 *  role's first holder within the listener's one-hour keep (`keptForIssueRole`). So `not told`
 *  would be false of both. */
export const REF_PICKER_ASK_ANSWER_WORDS: RefPickerWords = {
  ...REF_PICKER_DEFAULT_WORDS,
  stoppedRole: "not running: an answer and Ask back wait for it",
};
