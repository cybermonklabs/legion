import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { statusGlyphElement } from "../../components/status-glyph";
import type { AgentText } from "../refs/AgentName";
import type { TextExtent } from "../refs/code-ranges";
import type { CopiedReference } from "../refs/copy-references";
import { issueReferenceName } from "../refs/issue-reference-name";
import { isPartyRoute } from "../refs/party-references";
import { citedPostName, citesPost } from "../refs/post-citation";
import { editedName } from "../refs/post-marks";
import type { KnownReferences } from "../refs/reference-names";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  parseNodeReference,
  referenceHref,
} from "../refs/routes";
import { readTextReferences, type TextReading } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { chipName } from "./first-line";
import { documentWord } from "./node-row-chip";

/**
 * What a node's words cite, and how a row of the issue page draws it.
 *
 * A row names every reference in its words by the one rule every plain line names one by
 * (`refs/plain-text.tsx`'s `useReferenceNames`): from the page's one batched read of what the
 * tree's references point at (`GET /api/v1/reference-targets`, `useIssueTree.ts`), which the
 * page publishes (`refs/reference-names.tsx`) - an issue by its status mark and its key, with its
 * title in its accessible name, as a rendered body draws one (`RefLink.tsx`), anything else by
 * its target's own words - and a party, which that read is never asked for, by its own read. It
 * asks the server nothing for a reference the page reads. The link pass every other body runs
 * reads one issue summary for
 * each key and one item for each comment or ask a text cites (`RefLink.tsx`,
 * `useTextReferences.ts`), which on an issue of 73 comments was 19 requests of a first load R21
 * holds to 40.
 *
 * The references are found by the one reader of what a text cites (`text-references.ts`), so a
 * row links exactly what the server indexed for the same words. An issue key links only where
 * the batched read answered that its issue exists: `UTF-16` and `SHA-256` are read as keys by
 * the grammar the web shares with the server, name no issue, and are drawn as the words they
 * are. A short reference the read answered ambiguous links nothing either and is drawn as
 * written (`KnownReferences.ambiguous`). A reference with no name yet - its target has not
 * answered, or Dispatch answered it has none - reads as the words its author wrote (R8,
 * issue page decision 350).
 *
 * A party - an agent's session, a role or a person - is never asked of the batched read: the
 * graph holds no node for one, so the batched read refuses the whole request that names one
 * (`INVALID_REFERENCE`). A row links one from its address alone, as every other sink of a
 * reference does (`referenceHref`): an agent to its live view and a role to its agents list,
 * and a person to nothing, since no page shows one (R5); and it names one as the party's own
 * read names it: an agent by its session's title, a role by its token and a person by their
 * login, each once Dispatch knows it (R5).
 */

/** One reference in a text, where it stands and what it names. */
export interface RowReference {
  readonly end: number;
  /** The address a link to it goes to (`referenceHref`); absent for a person, whom no page
   *  shows (R5), and whom a row names with no link. */
  readonly path?: string;
  /** The reference as the batched read is asked for it. */
  readonly reference: string;
  /** What it names: anything a page shows, and a person. */
  readonly route: DispatchReferenceRoute;
  readonly start: number;
  /** The reference as the text wrote it, which it reads as until it has a name. */
  readonly written: string;
}

/** How many texts' readings the page keeps. A link pass reads one text per painted text node,
 *  so a row reads several: its stored text, each paragraph, list item and inline run of its
 *  drawn words, its answer. The largest issue the page draws, with 86 comments, 11 messages and
 *  2,106 blocks over 56 documents, holds 11,907 distinct such texts, counted from its stored
 *  texts through the API by paragraph, list item and inline span; that is every text of every
 *  document, more than one outline and a second view draw. The cap is about twice that, so a
 *  draw that goes over the rows in the same order each time finds every text kept. */
const READINGS_KEPT = 24_576;

/** How many readings one text keeps, each by the list of issue keys it was read against and
 *  whether it was read as a whole text: the tree's citations read against none, as a piece and as
 *  a whole stored text, and a row against the keys the batched read names, which change as names
 *  arrive. */
const KEY_LISTS_KEPT = 4;

/** One text's reading, and the references of it a row links, read once it is first asked. */
interface Reading {
  linked?: readonly RowReference[];
  readonly reading: TextReading;
}

/** Each text's readings, the least recently asked text first, by the small id of the list of
 *  issue keys it was read against (`keyListId`) and whether it was read as a whole text
 *  (`readingOf`), the least recently asked reading first. The text itself is the key, so an entry
 *  holds no copy of it or of the keys. The readings were read against `readOrigins`, the origins
 *  whoami named (`dispatchOrigins`), and are forgotten when a newer answer names others. Nothing
 *  else a reading depends on changes while the page is open: the references read ambiguous are
 *  left out after the reading (`rowReferences`), so a new set of them draws no stale link. */
const readings = new Map<string, Map<number, Reading>>();
let readOrigins: readonly string[] | undefined;

/** The id of each list of issue keys a caller has passed, by the list itself, and by its keys
 *  for a new list of the same keys. `0` is no list. */
let listIds = new WeakMap<readonly string[], number>();
const keySetIds = new Map<string, number>();
let lastKeySetId = 0;

/** How many distinct sets of keys are kept an id before they are forgotten: a set the batched
 *  read has moved on from is asked no more, and a new one takes a new id. */
const KEY_SETS_KEPT = 64;

/** Forgets every reading and every id of a list of keys: the unit-test preload, around each test.
 *  No caller passes one array in two tests: the page makes its list of keys anew for each draw,
 *  and each test makes its own. `listIds` starts afresh for a caller that would: its array would
 *  keep the id of a set the reset forgot, while a new array of the same keys took another. */
export function resetRowReferenceReadings(): void {
  readings.clear();
  readOrigins = undefined;
  listIds = new WeakMap();
  keySetIds.clear();
}

/** The small id of the list of keys `issues` holds: the same id for the same keys. */
function keyListId(issues: readonly string[] | undefined): number {
  if (issues === undefined) return 0;
  const known = listIds.get(issues);
  if (known !== undefined) return known;
  const joined = issues.join(" ");
  let id = keySetIds.get(joined);
  if (id === undefined) {
    if (keySetIds.size >= KEY_SETS_KEPT) keySetIds.clear();
    lastKeySetId += 1;
    id = lastKeySetId;
    keySetIds.set(joined, id);
  }
  listIds.set(issues, id);
  return id;
}

/**
 * `text` read by `readTextReferences` against `issues`, the bare keys it may link, as a whole text
 * or a piece as `extent` says, once per distinct text, set of keys and extent while the reading is
 * kept. The page read every row's words again on each draw, and encoded each reference's block id
 * again with them, which was about 650 ms of a draw of the outline after a view change on a
 * production-size issue.
 */
function readingOf(
  text: string,
  issues: readonly string[] | undefined,
  { wholeText = false }: TextExtent = {}
): Reading {
  const origins = dispatchOrigins();
  if (origins !== readOrigins) {
    readings.clear();
    readOrigins = origins;
  }
  // A whole text's reading and a piece's of the same characters part where they start with a
  // byte order mark, so each list of keys keeps one of each.
  const key = keyListId(issues) * 2 + (wholeText ? 1 : 0);
  let byKeys = readings.get(text);
  if (byKeys === undefined) {
    byKeys = new Map();
    if (readings.size >= READINGS_KEPT) {
      const oldest = readings.keys().next();
      if (oldest.done !== true) readings.delete(oldest.value);
    }
  } else {
    readings.delete(text);
  }
  readings.set(text, byKeys);
  const held = byKeys.get(key);
  if (held !== undefined) {
    // The reading asked is its text's newest, so a fifth reading evicts the one asked longest ago.
    byKeys.delete(key);
    byKeys.set(key, held);
    return held;
  }
  const read: Reading = {
    reading: readTextReferences(text, issues === undefined ? { origins } : { issues, origins }, {
      wholeText,
    }),
  };
  if (byKeys.size >= KEY_LISTS_KEPT) {
    const oldest = byKeys.keys().next();
    if (oldest.done !== true) byKeys.delete(oldest.value);
  }
  byKeys.set(key, read);
  return read;
}

/**
 * Every reference `text` cites, as the batched read is asked for it: each `dispatch://`
 * reference and dashboard address it writes, and each issue key it writes bare, which is asked
 * as that issue's own reference so the read answers whether the issue exists. An address that
 * writes an item id or a block id short is asked as written too: the read resolves the short id
 * in the owner the reference names and answers under the reference as the request wrote it,
 * which is the reference a row links it by (`rowReferences`); where no item or two of them carry
 * the prefix it answers the reference gone, and `ambiguous` where two do. `extent` says whether
 * `text` is a whole stored text - an answer, a reason, a stored field - read past the byte order
 * mark it may start with (`TextExtent.wholeText`), or a piece such as a node's words.
 */
export function citedReferences(text: string, extent: TextExtent = {}): string[] {
  if (text === "") return [];
  const { needs, references } = readingOf(text, undefined, extent).reading;
  const cited = new Set<string>();
  for (const found of references) {
    if (found.form !== "address" || found.reference === undefined) continue;
    if (found.route !== undefined && isPartyRoute(found.route)) continue;
    cited.add(found.reference);
  }
  for (const key of needs.keys) cited.add(`dispatch://${key}`);
  return [...cited];
}

/** Adds `reference` to the set `asked` the batched read is given, and beside an issue's whole
 *  spec the issue's own address: a link titles the spec by the issue's title
 *  (`issueOrDocumentTitle`), which the read answers only under that address. The tree asks the
 *  read so (`useIssueTree.ts`'s `treeReferences`), and so does Dashboard (`useDashboardNames`). */
export function addAskedReference(asked: Set<string>, reference: string): void {
  asked.add(reference);
  const route = parseNodeReference(reference);
  if (route?.kind === "spec" && route.block === undefined) {
    asked.add(buildDispatchReference({ key: route.key, kind: "issue" }));
  }
}

/** An issue's own reference, which is the form the batched read answers a bare key under. */
const ISSUE_REFERENCE = /^dispatch:\/\/([A-Z][A-Z0-9]*-[1-9][0-9]*)$/u;

/** The issue keys `names` holds an issue for: the keys a row may link where they stand bare. */
export function knownIssueKeys(names: ReadonlyMap<string, string>): string[] {
  const keys: string[] = [];
  for (const reference of names.keys()) {
    const key = ISSUE_REFERENCE.exec(reference)?.[1];
    if (key !== undefined) keys.push(key);
  }
  return keys;
}

/** No reference read as ambiguous: what a caller that hands no set of them reads by. */
const NO_AMBIGUOUS: ReadonlySet<string> = new Set();

/** No reference read as edited: what a caller that hands no set of them reads by. */
const NO_EDITED: ReadonlySet<string> = new Set();

/** What a row names the references of its words by (`linkRowReferences`): their names and each
 *  issue's status, the keys it links where they stand bare, and the references the page read as
 *  ambiguous and as edited (`KnownReferences`), with what the row's own reads answered
 *  (`RowText.tsx`'s `useRowNames`). A plain line reads the names and the edited references alone
 *  (`plainReferenceWords`), since it draws no status mark. */
export interface RowReferenceNaming {
  /** The references the batched read answered that two or more targets carry the short id of
   *  (`KnownReferences.ambiguous`), which a row links none of and draws as written. None where
   *  left out. */
  readonly ambiguous?: ReadonlySet<string>;
  /** The references whose post its author edited, which a row marks ` · edited` after the cut
   *  (`KnownReferences.edited`). None where left out. */
  readonly edited?: ReadonlySet<string>;
  /** The keys the page's batched read named an issue for: a row links one where it stands bare
   *  (`knownIssueKeys`). */
  readonly issues: readonly string[];
  /** The name each reference is drawn by (`rowReferenceNames`): an issue's title, which a row
   *  draws apart from its key, and a block's first block of words, which a chip in place names
   *  it by (`rowReferenceWords`). */
  readonly names: ReadonlyMap<string, string>;
  /** Each issue's status, by its reference, whose mark a row draws before its key
   *  (`ReferenceName.status`). */
  readonly statuses: ReadonlyMap<string, string>;
}

/** The references of `text` a row draws by name, in the order it holds them: every address that
 *  names something a page shows (`referenceHref`), which is every node, an agent and a role, a
 *  person, whom no page shows and a row names with no link (R5), and each bare key among
 *  `issues`. A `#id` is left as written: its question map is a read of its own, one per
 *  document, which a row does not make. A reference in `ambiguous` - one the batched read
 *  answered that two or more targets carry the short id of, which the page publishes
 *  (`KnownReferences.ambiguous`) - is left out too, so the row draws it as the text it is and
 *  links nothing, as the tree's chip draws it (`NodeChip.ambiguous`): it names no one target. */
export function rowReferences(
  text: string,
  issues: readonly string[],
  ambiguous: ReadonlySet<string> = NO_AMBIGUOUS
): RowReference[] {
  if (text === "") return [];
  const read = readingOf(text, issues);
  read.linked ??= read.reading.references.flatMap((one) => {
    if (one.form === "question" || one.reference === undefined || one.route === undefined) {
      return [];
    }
    const path = referenceHref(one.route);
    return path === undefined && one.route.kind !== "person"
      ? []
      : [
          {
            end: one.end,
            ...(path === undefined ? {} : { path }),
            reference: one.reference,
            route: one.route,
            start: one.start,
            written: text.slice(one.start, one.end),
          },
        ];
  });
  return read.linked.filter((one) => !ambiguous.has(one.reference));
}

/** No reference: what a row whose texts cite none reads names for. */
const NO_CITATIONS: ReadonlySet<string> = new Set();

/**
 * Every reference a row drawing `tree`, or `markdown` where its body falls back to the stored
 * text's own characters, can read anything of from the page's names, whatever the names hold:
 * every reference in its words (`wordsOf`), which it names, and in every text its body paints as
 * characters, which its pass reads on its own (`linkRowReferences`) - a text run, a raw HTML
 * node's characters, a typed block's attribute in its header and an array of them as its JSON -
 * read as `citeIn` says, from any string `tree` holds. A key is cited whether the names name its
 * issue or not, so a key they come to name is cited before they do.
 */
export function rowCitations(tree: DisplayTree, markdown: string): ReadonlySet<string> {
  const cited = new Set<string>();
  citeIn(markdown, cited);
  citeIn(wordsOf(tree), cited);
  citeInTree(tree, cited);
  return cited.size === 0 ? NO_CITATIONS : cited;
}

function citeInTree(node: DisplayTree, cited: Set<string>): void {
  if (typeof node.text === "string") citeIn(node.text, cited);
  citeInValue(node.attrs, cited);
  if (Array.isArray(node.marks)) {
    for (const mark of node.marks as readonly DisplayTree[]) citeInValue(mark.attrs, cited);
  }
  if (Array.isArray(node.content)) {
    for (const child of node.content as readonly DisplayTree[]) citeInTree(child, cited);
  }
}

function citeInValue(value: unknown, cited: Set<string>): void {
  if (typeof value === "string") {
    citeIn(value, cited);
  } else if (Array.isArray(value)) {
    citeIn(JSON.stringify(value), cited);
    for (const one of value) citeInValue(one, cited);
  } else if (typeof value === "object" && value !== null) {
    for (const one of Object.values(value)) citeInValue(one, cited);
  }
}

/**
 * Adds to `cited` each address `text` writes, a party's too, and each key it writes bare, as
 * that issue's own reference; and so again for each piece of `text` around them, which the row's
 * pass reads on its own once it has linked them: a key written right before an address stands
 * alone in its piece, and reads as a key there.
 */
function citeIn(text: string, cited: Set<string>): void {
  if (text === "") return;
  let at = 0;
  const pieces: string[] = [];
  for (const one of readingOf(text, undefined).reading.references) {
    if (one.form === "question" || one.start < at) continue;
    if (one.form === "key") cited.add(buildDispatchReference({ key: one.text, kind: "issue" }));
    else if (one.reference !== undefined) cited.add(one.reference);
    else continue;
    pieces.push(text.slice(at, one.start));
    at = one.end;
  }
  if (pieces.length === 0) return;
  pieces.push(text.slice(at));
  for (const piece of pieces) citeIn(piece, cited);
}

/** What a row draws one reference as (`rowReferenceWords`): the words it draws, or, for an issue
 *  whose name and status the page read, its key, drawn after its status's mark, and its title,
 *  which the row draws in the reference's accessible name alone. */
type RowReferenceWords =
  | { readonly key: undefined; readonly words: string }
  | { readonly key: string; readonly status: string; readonly title: string };

/**
 * The name each reference of `found` is drawn by (`rowReferenceWords`), by the one rule a row
 * and every plain line of the page name one by: a post - a comment, an ask, a part of an ask, a
 * message, or a block of a comment or a message - by its citation (`citedPostName`), from what
 * the page's read answered of it (`KnownReferences.cited`), its author and the actor of its
 * delete, where the page read it as deleted, named by `label`, the page's rule for an author
 * (`AgentText.author`), in place of the published name, which names them as no registry knows
 * them; else the line the page's store projects beside the name (`KnownReferences.lines`), a
 * block's first block of words and a whole document's word; else, for anything but a whole
 * document, whose own name no chip draws, the name `named` gives it. A post the page's read
 * names nothing of is named by `named` too. A reference with no name is left out, so it reads as
 * the words its author wrote. `issue` is the issue the words belong to, by which a whole document
 * is told (`documentWord`). A row's `named` is the page's published name or a party's own read
 * (`RowText.tsx`); a plain line's is the published name alone (`one-line.ts`).
 */
export function rowReferenceNames(
  found: readonly Pick<RowReference, "reference" | "route">[],
  { cited, deleted, lines }: Pick<KnownReferences, "cited" | "deleted" | "lines">,
  named: (reference: string) => string | undefined,
  issue: string | undefined,
  label: AgentText["author"]
): ReadonlyMap<string, string> {
  const names = new Map<string, string>();
  const text = { author: label, label };
  for (const one of found) {
    const deletion = deleted.get(one.reference);
    const post = cited.get(one.reference);
    const name = citesPost(one.route)
      ? post === undefined && deletion === undefined
        ? named(one.reference)
        : citedPostName(one.route, post, text, { deleted: deletion })
      : (lines.get(one.reference) ??
        (documentWord(one.route, issue) === undefined ? named(one.reference) : undefined));
    if (name !== undefined) names.set(one.reference, name);
  }
  return names;
}

/**
 * What a row draws a reference as, from `names`, the name each reference has as a link reads it
 * (`rowReferenceNames`), and `statuses`, each issue's status the same names answer
 * (`ReferenceName.status`): a whole document by the page's word for it, which a chip draws in
 * place of its name (decision 39) and which `names` holds for it instead - the line the page's
 * store projects beside its name (`KnownReferences.lines`, from `target-naming.ts`'s
 * `documentWord`) - or, until it has, the word the same rule gives it by its
 * address and `issue`, the issue the row belongs to (`node-row-chip.ts`'s `documentWord`); an
 * issue - its own address or a tab of its page (`issueOfRoute`) - by its status mark and its
 * key, with its key, its status's words and its title its accessible name (`issueReferenceName`),
 * since a row opens no peek; the key, the status and the title each held apart; a party by the name
 * its own read gives it; a post by its citation, whole (`postCitation`: no cut takes its author),
 * and anything else as a chip in place, by its target's own words cut as a tie's chip cuts them
 * (`chipName`), each then ` · edited` where the read answered that the target's post was edited
 * (`edited`, `KnownReferences.edited`), after any cut as a link's title takes it (`editedName`),
 * so no cut takes the mark. A reference with no name - its target has not answered yet, or
 * Dispatch answered it has none - reads as the words its author wrote, as a link of any other
 * body reads until its title resolves (R8, issue page decision 350, which replaces decision 95's
 * short form), and so does an issue whose status the read did not answer.
 */
export function rowReferenceWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  {
    edited = NO_EDITED,
    names,
    statuses,
  }: Pick<RowReferenceNaming, "edited" | "names" | "statuses">,
  issue: string | undefined
): RowReferenceWords {
  const key = issueOfRoute(one.route);
  if (key === undefined) return { key: undefined, words: otherWords(one, names, issue, edited) };
  const title = nameOf(names, one.reference);
  const status = statuses.get(one.reference);
  return title === "" || status === undefined
    ? { key: undefined, words: one.written }
    : { key, status, title };
}

/** What a row draws, and a plain line writes, a reference to anything but an issue
 *  (`issueOfRoute`) as, from the name `names` holds for it, its runs of white space one space
 *  each: a whole document by that name, else the page's word for it; anything else with no name
 *  as written; a party by its name; a post by its citation, whole; and anything else as a chip
 *  in place, each then ` · edited` where `edited` holds it (`rowReferenceWords`). */
function otherWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  names: ReadonlyMap<string, string>,
  issue: string | undefined,
  edited: ReadonlySet<string>
): string {
  const name = nameOf(names, one.reference);
  const word = documentWord(one.route, issue);
  if (word !== undefined) return name === "" ? word : name;
  if (name === "") return one.written;
  if (isPartyRoute(one.route)) return name;
  const cut = citesPost(one.route) ? name : chipName(one.route, name);
  return editedName(cut, edited.has(one.reference));
}

/** The name `names` holds for `reference`, its runs of white space one space each, none at its
 *  ends. */
function nameOf(names: ReadonlyMap<string, string>, reference: string): string {
  return (names.get(reference) ?? "").replace(/\s+/gu, " ").trim();
}

/**
 * What a plain line writes a reference as, from `names`, the name each reference has as a link
 * reads it (`rowReferenceNames`). A row draws an issue by its status mark and its key
 * (`rowReferenceWords`), and a plain line holds no markup, so it writes an issue - its own
 * address or a tab of its page (`issueOfRoute`) - by its key alone, with no mark and no title. It
 * writes the key once `names` holds a name for the issue, and until then the words its author
 * wrote, as a row draws an issue with no name. It writes anything else as a row draws it: a whole
 * document by the page's word for it, a party by the name its own read gives it, a post by its
 * citation, whole, and any other target by its own words cut as a chip cuts them, each then
 * ` · edited` where `edited` holds its post. `issue` is the issue the words belong to.
 */
export function plainReferenceWords(
  one: Pick<RowReference, "reference" | "route" | "written">,
  { edited = NO_EDITED, names }: Pick<RowReferenceNaming, "edited" | "names">,
  issue: string | undefined
): string {
  const key = issueOfRoute(one.route);
  if (key === undefined) return otherWords(one, names, issue, edited);
  return (names.get(one.reference) ?? "").trim() === "" ? one.written : key;
}

/** The mark a row's own reference carries: the reference it names, by which a later pass gives
 *  it the name it has come to have since. */
const ROW_REFERENCE = "data-row-reference";

/** The words a row's own reference was made over, as the text wrote them, which a later pass
 *  puts back where the reference is read as ambiguous since (`linkRowReferences`). */
const ROW_WRITTEN = "data-row-written";

/** A link the page draws in its words' own ink: underlined in the bullets' grey, as `styles.css`
 *  draws a link in a node's drawn words. */
export const ROW_LINK = "underline decoration-page-bullet underline-offset-[3px]";

/** Writes `element`'s words, and for an issue its status mark before its key, on one line, with
 *  its key, its status's words and its title as its accessible name, as a link to an issue reads
 *  everywhere (`RefLink.tsx`). The mark is the one every surface draws (`statusGlyphElement`). An
 *  element that already reads them is left as it is: only this writes a row's reference, so a
 *  mark and a name built from the same key, status and title tell it holds them, and a pass
 *  whose names changed nothing writes nothing. `issue` is the issue the row belongs to. */
function nameReference(
  element: HTMLElement,
  one: Pick<RowReference, "reference" | "route" | "written">,
  naming: Pick<RowReferenceNaming, "edited" | "names" | "statuses">,
  issue: string | undefined
): void {
  const drawn = rowReferenceWords(one, naming, issue);
  const marked = element.querySelector("svg[data-status-glyph]") !== null;
  if (drawn.key === undefined) {
    if (marked || element.textContent !== drawn.words) element.textContent = drawn.words;
    element.removeAttribute("aria-label");
    return;
  }
  const label = issueReferenceName(drawn.key, drawn.status, drawn.title);
  if (marked && element.getAttribute("aria-label") === label) return;
  const line = document.createElement("span");
  line.className = "whitespace-nowrap";
  line.append(statusGlyphElement(document, drawn.status), " ", drawn.key);
  element.replaceChildren(line);
  element.setAttribute("aria-label", label);
}

/**
 * The row's own pass over words a reading painted into `root` (`RowText.tsx`): every reference
 * its text holds outside a link and outside code becomes a link to its target - a person, whom
 * no page shows, words with no link (R5) - named from `naming`'s `names` and `statuses` and
 * marked from its `edited` (`rowReferenceWords`), and a reference an earlier pass made takes the
 * name and the status it has come to have since. A bare key is read as one only where it is
 * among its `issues`, the keys the page's batched read named an issue for. `issue` is the issue
 * the row belongs to, whose spec a chip in place names as the Spec. A reference in its
 * `ambiguous` links nothing (`rowReferences`), and one an earlier pass made for a reference the
 * read has answered ambiguous since is put back as the words it was made over, so it is drawn as
 * written. Out of the tab order, as everything inside a row is (R9). Run again after every paint
 * and whenever `naming` or `issue` changes; it finds nothing to do twice.
 */
export function linkRowReferences(
  root: HTMLElement,
  naming: RowReferenceNaming,
  issue: string | undefined
): void {
  const { ambiguous = NO_AMBIGUOUS, issues } = naming;
  for (const element of root.querySelectorAll<HTMLElement>(`[${ROW_REFERENCE}]`)) {
    const reference = element.getAttribute(ROW_REFERENCE) ?? "";
    const written = element.getAttribute(ROW_WRITTEN) ?? reference;
    if (ambiguous.has(reference)) {
      element.replaceWith(written);
      continue;
    }
    const route = parseNodeReference(reference);
    if (route !== undefined) {
      nameReference(element, { reference, route, written }, naming, issue);
    }
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (
      node instanceof Text &&
      node.parentElement?.closest(`a, code, pre, [${ROW_REFERENCE}]`) == null
    ) {
      texts.push(node);
    }
  }
  for (const text of texts) {
    const value = text.data;
    const found = rowReferences(value, issues, ambiguous);
    if (found.length === 0) continue;
    const pieces: (HTMLElement | string)[] = [];
    let at = 0;
    for (const one of found) {
      pieces.push(value.slice(at, one.start));
      const element = document.createElement(one.path === undefined ? "span" : "a");
      if (one.path !== undefined) {
        element.setAttribute("href", one.path);
        element.tabIndex = -1;
      }
      element.setAttribute(ROW_REFERENCE, one.reference);
      element.setAttribute(ROW_WRITTEN, one.written);
      nameReference(element, one, naming, issue);
      pieces.push(element);
      at = one.end;
    }
    pieces.push(value.slice(at));
    text.replaceWith(...pieces);
  }
}

/**
 * Each reference the row's pass drew under `root` (`linkRowReferences`), as the page's one copy
 * handler writes it (`copy-references.ts`): its address, the reference it names, in place of the
 * name it is drawn as, as a bare reference of a body is copied. Read at the copy, so a reference
 * named, made or put back as its words since the last paint is read as it stands.
 */
export function drawnRowReferences(root: HTMLElement): CopiedReference[] {
  return Array.from(
    root.querySelectorAll(`[${ROW_REFERENCE}]`),
    (element): CopiedReference => ({
      address: element.getAttribute(ROW_REFERENCE) ?? "",
      element,
      reads: "name",
    })
  );
}
