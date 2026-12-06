import { hashKey, queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { createContext, useContext, useLayoutEffect, useMemo, useRef, useState } from "react";

import { api } from "../../api/client";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { ArtifactBlock, IssueDetails } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import {
  buildIssueTree,
  type DocumentBlocks,
  type IssueTreeReads,
  nodeWords,
  type TreeAsk,
  type TreeNode,
} from "./issue-tree";
import { addAskedReference, citedReferences } from "./row-references";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";
import { askState } from "./tree-drafts";
import { useLineRefusals } from "./useLineRefusals";

/** The issue's tree, and how far the reads it is built from have got. */
export interface IssueTreeView {
  /** Whether every document the tree reads (`treeDocumentIds`) holds blocks, which `root` is
   *  built from: what a view that draws from the blocks it holds waits on. A refetch that fails
   *  over blocks already read keeps them held - TanStack keeps a query's data through a failed
   *  refetch, and `root` is still built from it - so the view keeps the text it drew, which
   *  waiting on `blocksRead` would blank, since that failure turns it false. That is the one
   *  case where the two differ: both are false before a document's first answer and after a
   *  first read that fails. */
  readonly blocksHeld: boolean;
  /** Whether every blocks read of the tree's documents (`treeDocumentIds`) has answered with
   *  success. A read that fails, a first one or a refetch, turns it false, even where a first
   *  read's blocks are still held. It is what a view reads that must tell "not read yet" from
   *  "holds none": until it is true a typed block - the spec's summary among them - may be
   *  missing from `root` because it has not arrived rather than because its document holds
   *  none. A view that draws from the blocks it holds reads `blocksHeld` instead. */
  readonly blocksRead: boolean;
  /** The names line's state while the names stand failed (`useLineRefusals`), and none while
   *  they do not: what a view reads to draw the page's line that the names failed. The names
   *  reads are the batched one and the one more that names what a typed block's words cite
   *  (`useIssueTree`); the names stand failed from a failure of one that holds no answer under
   *  its set of addresses until every one of them asked for holds an answer under its set. The
   *  names in hand still stand meanwhile - the tree and what the page publishes are built from
   *  the last answer each read gave - so a view keeps every row's words and every chip's name
   *  beside that line. A first read that fails holds none; a read under a new set of addresses
   *  that fails stands failed while the tree keeps the last names. The line stays while a read
   *  that failed runs again; while another read the tree is built from runs again after it
   *  failed, which holds the batched read back - it keeps the set it was last given meanwhile
   *  (`useIssueTree`); while a names read is out under a new set of addresses, whichever read
   *  failed - that other read answered with words that cite an address the tree did not hold,
   *  say, or a comment brought the address the one more read failed on into the batched read's
   *  set; and while one read answers and another does not. It says a failure again only for a
   *  new one (`NamesFailure.failure`). A refresh that fails over an answer a read holds counts
   *  nothing (`standsFailed`). */
  readonly namesFailure: NamesFailure | undefined;
  /** Whether the names the tree is built from are held: the batched names read has answered
   *  (`useIssueTree`). That read is always made: the root's words write the issue's own key
   *  (`issue-tree.ts`'s `assemble`), and a key written bare is an address the read names
   *  (`row-references.ts`'s `citedReferences`). It alone gives a plan task's and a callout's
   *  words, as what it answers for the block's own address, which it is given (`tree-drafts.ts`'s
   *  `addDocumentBlocks`): until it answers such a node has none, and a view that reads the
   *  nodes' words - a words filter's count, or its line that nothing holds the words - waits on
   *  it. The one more read is no part of this: it names only what a block's words cite that the
   *  batched read was not given, which is no node's own address, so it gives no node its words.
   *  The batched read's last answer stands while its read of a new set of addresses is out or
   *  has failed (`namesFailure`), so the names stay held then; where its very first read fails
   *  it holds none, and this is false until it answers. */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched read (`usePublishReferenceNames`), which the view
   *  that draws the tree's rows hands them as well, in the render that draws them
   *  (`PublishedReferenceNames`), so no row reads a reference the page is asking for. */
  readonly published: PublishedReferences;
  readonly root: TreeNode;
}

/** The names line's state while the tree's names stand failed (`IssueTreeView.namesFailure`). */
export interface NamesFailure {
  /** How many failures of the names reads the line has counted while the tree's slot lives,
   *  each once under its set of addresses (`useLineRefusals`): one for each failure of a read that
   *  holds no answer under its set, as TanStack Query's `errorUpdateCount` rises under that set.
   *  A read back on a set the line has counted adds only a failure new to that set, and
   *  one read answering while another does not takes none away, so the count changes only with
   *  a new failure, and the line draws its alert again only then. It is no read's own
   *  `errorUpdateCount`. */
  readonly failure: number;
  /** Asks again each names read that holds no answer under its set of addresses (its own
   *  `refetch`), and no other read. */
  readonly retry: () => void;
  /** Whether one of those reads runs, again or under a new set of addresses (TanStack Query's
   *  `isFetching`). */
  readonly retrying: boolean;
  /** Whether the line speaks: not where it stands again for a failure it already said. */
  readonly speaks: boolean;
}

/**
 * The documents whose blocks the tree reads: the spec and the plan and Verification documents,
 * whose typed blocks are the ones the page draws (the root spec's R2), each the one the issue
 * read names by its id (`primarySpec`, `roleDocument`). That id is the server's own answer to
 * which document plays the part - the one in that role, or a role-less one under the role's
 * slug, which is how a row a rolling deploy left with no role still plays it
 * (`api/artifacts.go`'s `documentPlays`) - and the coverage and results reads find the
 * document by the same rule. The artifact's own `role` is no answer: the server omits it on
 * such a row, so a plan read by its role would leave that plan's tasks out of the tree while
 * the coverage counts them. A decision is a `decision` block of the spec or of another of the
 * issue's documents, so the spec's own blocks carry its decisions, and the decisions read names
 * every decision of every document (`IssueTreeReads.decisions`); no decisions document plays a
 * part, and one an earlier release stored is read no more than any other document. A block read
 * for every document of the issue was 25 of a first load's 47 requests, so no other document's
 * blocks are read: three reads at most, and fewer where one document plays two parts or the
 * issue holds none in a part.
 */
export function treeDocumentIds(issue: IssueDetails): string[] {
  const ids = new Set<string>();
  for (const document of [
    primarySpec(issue),
    roleDocument(issue, "plan"),
    roleDocument(issue, "verification"),
  ]) {
    if (document !== undefined) ids.add(document.id);
  }
  return [...ids];
}

/**
 * Every `dispatch://` address the tree holds: each node's own, so a block's words can be read,
 * each chip's, so a chip can name its target, and each one a node's words or its answer cite, so
 * a row links what its words name from this read and makes none per mention
 * (`row-references.ts`). This is what the batched reference read is given, which is why the page
 * draws every chip and every link in one request rather than one per node (R21); a block whose
 * words come from that read's own answer cites what nothing else cites, which one more read
 * names (`useIssueTree`). It is here, beside the reads it is the key of, and not beside the
 * model, which makes no read; what a text cites is read by `citedReferences`
 * (`row-references.ts`), over the one reader of a text's citations (`text-references.ts`).
 *
 * Beside an issue's whole spec goes the issue's own address. A link titles the spec by the
 * issue's title (`issueOrDocumentTitle`), which the read answers only under that address, so
 * without it a plain line the page feeds would name another issue's spec by the page's word for
 * a document, where a link and a line's own read name it by that title (`tree-drafts.ts`'s
 * `treeContext`).
 *
 * The note a person wrote as they declined an ask is drawn under the ask's row in the Decisions
 * view (`DecisionsRow.tsx`'s `Declined`) from the asks read, not from a node, so what each note
 * cites (`asks`) is asked for here too. An ask is declined by the tree's own rule (`askState`):
 * the server stores a decline as a `resolved` ask whose resolution is of kind `declined`.
 */
function treeReferences(root: TreeNode, asks?: readonly TreeAsk[]): readonly string[] {
  let byAsks = referencesOfTree.get(root);
  if (byAsks === undefined) {
    byAsks = new Map();
    referencesOfTree.set(root, byAsks);
  }
  let held = byAsks.get(asks);
  if (held === undefined) {
    held = collectTreeReferences(root, asks ?? []);
    byAsks.set(asks, held);
  }
  return held;
}

/** What `treeReferences` answered for each tree, under each asks read it was given: a tree is
 *  shared by every caller that reads the same answers (`sharedTree`), so the walk is made once
 *  for all of them. The answer is read-only, as the tree is. */
const referencesOfTree = new WeakMap<
  TreeNode,
  Map<readonly TreeAsk[] | undefined, readonly string[]>
>();

function collectTreeReferences(root: TreeNode, asks: readonly TreeAsk[]): string[] {
  const refs = new Set<string>();
  const walk = (node: TreeNode): void => {
    if (node.reference !== undefined) addAskedReference(refs, node.reference);
    for (const chip of [...node.chips, ...node.alsoUnder]) addAskedReference(refs, chip.ref);
    for (const reference of citedReferences(nodeWords(node))) addAskedReference(refs, reference);
    for (const reference of citedReferences(node.answer?.text ?? "")) {
      addAskedReference(refs, reference);
    }
    for (const child of node.children) walk(child);
  };
  walk(root);
  for (const ask of asks) {
    if (askState(ask) !== "declined") continue;
    for (const reference of citedReferences(ask.resolution?.reason ?? "")) {
      addAskedReference(refs, reference);
    }
  }
  return [...refs];
}

/** How many trees `sharedTree` keeps: the three one set of the reads builds (`unnamed`,
 *  `firstTree` and `root` in `useIssueTree`) and those of the set before it, which a page
 *  moving from one set of answers to the next still draws from, and two to spare. */
const TREES_KEPT = 8;

/** How many namings `sharedNaming` keeps, and how many published values `sharedPublished` keeps:
 *  one set of answers makes one of each, the set before it is the one a page moving on to the
 *  next still draws from, and two to spare. */
const NAMINGS_KEPT = 4;

function sameEntries<T>(
  one: readonly T[] | undefined,
  other: readonly T[] | undefined,
  same: (one: T, other: T) => boolean
): boolean {
  if (one === other) return true;
  if (one === undefined || other === undefined || one.length !== other.length) return false;
  return one.every((entry, index) => {
    const against = other[index];
    return against !== undefined && same(entry, against);
  });
}

/**
 * How a field of the reads a tree or a naming is built from (`sharedTree`, `sharedNaming`) is
 * told to be the same as another caller's. A read is the same by reference: the answers' own
 * data, which every caller of one query holds as one value. The documents are the same entry by
 * entry, each by its artifact and its blocks by reference (`useDocumentBlocks`), and the names
 * list entry by entry, since each caller makes its own list (`useIssueTree`'s `first` and
 * `named`) of targets that are the reads' own, in one order. A field `IssueTreeReads` gains must
 * be given its rule here, or this does not compile.
 */
const SAME_READ: {
  readonly [Field in keyof IssueTreeReads]-?: (
    one: IssueTreeReads[Field],
    other: IssueTreeReads[Field]
  ) => boolean;
} = {
  asks: Object.is,
  comments: Object.is,
  coverage: Object.is,
  decisions: Object.is,
  documents: (one, other) =>
    sameEntries(
      one,
      other,
      (document, against) =>
        document.artifactId === against.artifactId && document.blocks === against.blocks
    ),
  issue: Object.is,
  messages: Object.is,
  results: Object.is,
  targets: (one, other) => sameEntries(one, other, Object.is),
  viewer: Object.is,
};

const READ_FIELDS = Object.keys(SAME_READ) as (keyof IssueTreeReads)[];

/** The rule of `field`, which TypeScript reads as one function taking every field's type at once
 *  where `Field` is a union, so it is given the one field's type here. */
function sameRead<Field extends keyof IssueTreeReads>(
  field: Field,
  one: IssueTreeReads,
  other: IssueTreeReads
): boolean {
  const same = SAME_READ[field] as (
    one: IssueTreeReads[Field],
    other: IssueTreeReads[Field]
  ) => boolean;
  return same(one[field], other[field]);
}

/** What `sharedAnswer` keeps of one answer: the reads it was made of, and the answer. */
interface Made<Answer> {
  readonly answer: Answer;
  readonly reads: IssueTreeReads;
}

/**
 * The answer `make` gives `reads`, made once for every caller that gives it the same `fields` of
 * them, each by its rule in `SAME_READ`. `kept` holds the answers made, the oldest first, and
 * drops the oldest once it holds more than `limit`.
 */
function sharedAnswer<Answer>(
  kept: Made<Answer>[],
  limit: number,
  fields: readonly (keyof IssueTreeReads)[],
  reads: IssueTreeReads,
  make: (reads: IssueTreeReads) => Answer
): Answer {
  const held = kept.find((made) => fields.every((field) => sameRead(field, made.reads, reads)));
  if (held !== undefined) return held.answer;
  const answer = make(reads);
  kept.push({ answer, reads });
  if (kept.length > limit) kept.shift();
  return answer;
}

/** The trees `sharedTree` keeps, the oldest first, each with the reads it was built from. */
const builtTrees: Made<TreeNode>[] = [];

/**
 * The tree `buildIssueTree` makes of `reads`, made once for every caller that gives it the same
 * reads. The page's components each call `useIssueTree` and read the same answers from the same
 * query client, so each of them built the same whole tree in its own `useMemo`, and the page
 * built it many times in one commit. The trees are kept in `builtTrees` (`TREES_KEPT` of them,
 * the oldest dropped first); the callers' own `useMemo`s stay, so a caller's tree keeps its
 * identity between renders.
 *
 * A tree is shared, so it is read-only: its types are `readonly` throughout, and every reader
 * that sorts, reverses or appends to a list of its nodes does so on a copy of the list.
 */
function sharedTree(reads: IssueTreeReads): TreeNode {
  return sharedAnswer(builtTrees, TREES_KEPT, READ_FIELDS, reads, buildIssueTree);
}

/** What the page publishes of its batched names read, but for the addresses it asks for
 *  (`targetNaming`). */
type PageNaming = Omit<PublishedReferences, "asked">;

/** The fields of the reads a naming is built from: a chip's reading is read from the issue, the
 *  documents' blocks and the names alone (`treeContext`), so an answer of any other read gives
 *  the same naming. */
const NAMING_FIELDS: readonly (keyof IssueTreeReads)[] = ["documents", "issue", "targets"];

/**
 * The namings `targetNaming` made, the oldest first, each with the reads it was built from
 * (`NAMING_FIELDS`). A naming is made once for every caller that reads the same documents, issue
 * and names, as a tree is (`sharedTree`), where each caller built a chip for every target of the
 * batched read in its own `useMemo`; `useIssueTree` takes it from here with `sharedAnswer`, and
 * `NAMINGS_KEPT` of them are kept, the oldest dropped first.
 *
 * A naming is shared, so it is read-only: its sets and maps are `ReadonlySet`s and
 * `ReadonlyMap`s, and the store that takes them (`refs/reference-names.tsx`) joins them into sets
 * and maps of its own and writes into none of them.
 */
const builtNamings: Made<PageNaming>[] = [];

/** The values `sharedPublished` keeps, the oldest first, each with what it was made of. */
const builtPublished: {
  readonly extra: readonly string[];
  readonly naming: PageNaming;
  readonly published: PublishedReferences;
  readonly refs: readonly string[];
}[] = [];

/**
 * What the page publishes: `naming` with every address the page asks the read for, the tree's
 * (`refs`) and those the one more read names (`extra`). Made once for every caller that gives it
 * the same naming, which is the one `builtNamings` holds for the same answers, and the same
 * addresses entry by entry, so such callers publish one value, and the set of addresses is made
 * once. The values are kept in `builtPublished` (`NAMINGS_KEPT` of them, the oldest dropped
 * first). It is read-only as `naming` is.
 */
function sharedPublished(
  naming: PageNaming,
  refs: readonly string[],
  extra: readonly string[]
): PublishedReferences {
  const held = builtPublished.find(
    (built) =>
      built.naming === naming &&
      sameEntries(built.refs, refs, Object.is) &&
      sameEntries(built.extra, extra, Object.is)
  );
  if (held !== undefined) return held.published;
  const published: PublishedReferences = { ...naming, asked: new Set([...refs, ...extra]) };
  builtPublished.push({ extra, naming, published, refs });
  if (builtPublished.length > NAMINGS_KEPT) builtPublished.shift();
  return published;
}

/**
 * `make`, remembered for each set of addresses it is given, by the set itself: a set is shared
 * by every caller whose tree is shared (`treeReferences`), so the answer is made once for all of
 * them, and again only for a set made anew. The answer is shared, so a caller must not change
 * it.
 */
function remembered<Value>(
  make: (refs: readonly string[]) => Value
): (refs: readonly string[]) => Value {
  const made = new WeakMap<readonly string[], Value>();
  return (refs) => {
    let held = made.get(refs);
    if (held === undefined) {
      held = make(refs);
      made.set(refs, held);
    }
    return held;
  };
}

/** The names read of a set of addresses (`referenceTargetsQuery`), its options made once for
 *  each set. They sort the whole set and hold it as their key, and the observers of the answers
 *  held (`enabled: false`) asked for them on every render of every caller. A query reads its
 *  options and writes none. */
const namesQuery = remembered(referenceTargetsQuery);

/** The set of addresses the batched names read is given until the gate first opens: none, and
 *  the same empty set on every render, so the read's options are made once meanwhile. */
const NO_REFS: readonly string[] = [];

/**
 * Where a caller of `useIssueTree` tells the page that the names its tree is built from have
 * settled: answered or failed (`useIssueTree`). The batched names read is asked under the set of
 * addresses the whole tree holds, which only a tree can say, so what that read has done is known
 * where a tree is built; the page's first frame waits on it (`slots/first-frame.tsx`) and builds
 * no tree, so it is told, through the one function `FirstFrameGate` provides here. A caller with
 * no page above it tells nobody.
 */
export const NamesSettledContext = createContext<(() => void) | undefined>(undefined);

/**
 * The last value given other than undefined: the one given while there is one, and the last one
 * given before while undefined is. The batched names read keeps by it the set of addresses it
 * was last given while the gate that holds it back is shut (`useIssueTree`'s `askedFor`). It
 * keeps a set of addresses and never a names answer: a correction's marks are written into the
 * answer the cache holds (`markCorrectedPost`), and a ref holding the answer itself would go on
 * drawing it as it was kept, a deleted post's words among them, so the answer is read from the
 * cache under the set it was last answered for (`useLastAnswered`). The ref is written during
 * render only with the value given in that render, so it never stands over a newer one.
 */
function useLastAnswer<T>(value: T | undefined): T | undefined {
  const last = useRef(value);
  if (value !== undefined) last.current = value;
  return last.current;
}

/**
 * The set of addresses a names read answered last: `refs` while its read under them holds an
 * answer (`answered`), and the set it last held one for while its read under a new set is out or
 * has failed. The page draws that set's answer as the cache holds it now, through an observer
 * that never fetches (`enabled: false`): a write into the cached answer, as a correction's marks
 * are (`markCorrectedPost`), draws again, and the observer keeps the query from garbage
 * collection, where a ref holding the answer itself would go on drawing it as it was kept.
 * TanStack's `placeholderData` would hold the last answer only while the read is out: a read
 * under a new key that fails holds no data, where a refetch that fails under the same key keeps
 * its own. The ref is written during render only with the set the read answers in that render,
 * so it never stands over a newer one.
 */
function useLastAnswered(refs: readonly string[], answered: boolean): readonly string[] {
  const last = useRef<readonly string[]>([]);
  if (answered) last.current = refs;
  return last.current;
}

/** The blocks of a document whose read holds no answer: the one empty list, so two callers
 *  whose read holds none give `sharedTree` the same value. */
const NO_BLOCKS: readonly ArtifactBlock[] = [];

/**
 * One entry per document `ids` names, each with its answer's own data, and the same list for as
 * long as no document's data changes. The answers' data is the one value every observer of a
 * query holds, so the reads of two callers are the same by reference (`sharedTree`); a `combine`
 * of `useQueries` is no way to it, since TanStack gives its answer the last one's references
 * where they hold the same (`replaceEqualDeep`), which copies a list of blocks that grew or
 * changed into an array of that observer's own. A document with no data holds `NO_BLOCKS`.
 * The ref is written during render only with the list of that render, as `useLastAnswer`'s is.
 */
function useDocumentBlocks(
  ids: readonly string[],
  answers: readonly { readonly data: readonly ArtifactBlock[] | undefined }[]
): readonly DocumentBlocks[] {
  const last = useRef<readonly DocumentBlocks[]>([]);
  const same =
    last.current.length === ids.length &&
    last.current.every(
      (document, index) =>
        document.artifactId === ids[index] &&
        document.blocks === (answers[index]?.data ?? NO_BLOCKS)
    );
  if (!same) {
    last.current = ids.map((id, index) => ({
      artifactId: id,
      blocks: answers[index]?.data ?? NO_BLOCKS,
    }));
  }
  return last.current;
}

/** The issue's comments as the tree reads them (`listComments`), under the key the feed's rules
 *  refresh (`["comments", key]`); a view of the same read takes its key from here. */
export const issueCommentsQuery = (key: string) =>
  queryOptions({
    queryKey: ["comments", key],
    queryFn: () => api.listComments(key),
  });

/** The issue's messages as the tree reads them (`listIssueMessages`), under the key the feed's
 *  rules refresh (`["issue-messages", key]`); a view of the same read takes its key from here. */
export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
  });

/**
 * The issue's tree, from the page's reads. This hook is where the reads are; `buildIssueTree` is
 * pure and holds none of them, so the model is testable without a server and the page makes no
 * request per node.
 *
 * The reads are the issue's own (handed in, because the page already has it), the coverage, the
 * decisions, the results, the issue's asks, and the blocks of the spec and of the plan and
 * Verification documents (`treeDocumentIds`) - ids, types and
 * attributes, never text, which is how a `serves` edge is held without reading a document the
 * reader has not opened (R20). Every one of them is a key another surface of this issue already
 * reads, so opening the Conversation or the Decisions panel after the tree finds them answered
 * rather than fetching again. The conversation's comments and messages are nodes of this tree
 * too, its turns, and the comments also say which decisions a person asked to change
 * (`tree-drafts.ts`'s `treeDrafts`, `decision-review.ts`). No document is a node of the tree
 * (R3), so nothing here reads a document's own text. The reader's login says which open
 * questions wait on the reader (`IssueTreeReads.viewer`).
 *
 * The names come last and all at once: the tree is built, every address it holds is read in one
 * batched request (`referenceTargetsQuery`; a tree holding more addresses than the server reads
 * at once costs one request per batch of them, which no ordinary issue reaches), and the tree is
 * built again with the names in it. A typed block that is no statement, check, ask or decision -
 * a plan task, a callout - has no words until that read answers, so what its words cite is in
 * no address the read was given: one more read names those addresses alone, made only where
 * such words cite one, and the tree is built with both answers. That is the last read of a
 * round: a node's words come from the names of node addresses, every one of which the first
 * read holds, so the second's answer changes no node's words. Until the names answer the tree
 * draws, with a chip naming its target's address and a block of a document carrying no words
 * yet; on every read after the first the names already in hand stand while the new set loads,
 * and after its read fails (`IssueTreeView.namesFailure`).
 */
export function useIssueTree(issue: IssueDetails): IssueTreeView {
  const key = issue.key;
  // Every read here takes `EVENT_FRESH`: events refresh it, and a slot mounted again reads
  // nothing.
  // The page's stage mounts the tree's slot again on every press of a view, so under the app's
  // 30 s `staleTime` (`main.tsx`) a press more than 30 s after the load would read each one
  // again, though nothing it holds had changed.
  //
  // Of the feed's rules (`api/event-refresh.ts`), these refresh the reads the tree is built from:
  // `["comments", key]` on a comment event and on a document's upload or new version;
  // `["asks", key]` on an ask event, a reply on an ask, a review of a document and a block
  // repaired or found invalid; `["decisions", key]` on an ask event, a Keep and a document's new
  // version; `["issue-messages", key]` on a message event; `["issue", key, "coverage"]` on a
  // document's upload or new version; `["issue", key, "results"]` on those too, on a result
  // recorded or retracted and on a pull request moved to another issue; `["artifact", id]`, a
  // prefix of the document's blocks read (`["artifact", id, "blocks"]`), on its new version, its
  // rename, removal or review, and an ask or comment in it; and a names read
  // (`["reference-targets", …]`) on an event that changes the words or the name under an address
  // its key holds, on the issue or project document that address is of: a comment's or an issue
  // message's edit or delete, an ask's edit, a document's creation, new version, rename or
  // removal, and an issue's write that changes its title (`referenceNameTargets`). A post's edit
  // or delete also reaches a read that names the post by its whole id under another owner
  // (`correctedPostAddresses`), and `markCorrectedPost` writes the post's marks into the answers
  // the cache holds. A names read's key is the set of addresses it names, so a tree that comes to
  // hold another set reads again under a key of its own, and only a change under an address the
  // tree already names needs a rule. No rule names `["whoami"]`, which the tree reads with
  // `EVENT_FRESH` too: the reader's login does not change while a page is open.
  const coverage = useQuery({ ...issueCoverageQuery(key), ...EVENT_FRESH });
  const decisions = useQuery({ ...issueDecisionsQuery(key, true), ...EVENT_FRESH });
  const results = useQuery({ ...issueResultsQuery(key), ...EVENT_FRESH });
  const asks = useQuery({ ...issueAsksQuery(key), ...EVENT_FRESH });
  // Under the keys the margin, the history and the focused row's facts read too, so a reader
  // opening the panel after the tree finds them answered rather than read a second time.
  const comments = useQuery({ ...issueCommentsQuery(key), ...EVENT_FRESH });
  const messages = useQuery({ ...issueMessagesQuery(key), ...EVENT_FRESH });
  // The reader, whose own turn an open question may be (`IssueTreeReads.viewer`): the shell's
  // one read of who is signed in, so it costs no request of its own.
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  const documentIds = treeDocumentIds(issue);
  // The answers are read as they are: a `combine` would hand the tree's key a copy of each
  // document's blocks of the observer's own (`useDocumentBlocks`). The blocks, whether any
  // document is still waiting - which is part of what holds the one batched name read back below
  // - whether every one holds blocks the tree draws (`IssueTreeView.blocksHeld`), and whether
  // every one has answered with its blocks (`IssueTreeView.blocksRead`), come from them.
  const documentAnswers = useQueries({
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  const documents = {
    blocks: useDocumentBlocks(documentIds, documentAnswers),
    held: documentAnswers.every((answer) => answer.data !== undefined),
    pending: documentAnswers.some((answer) => answer.isPending),
    read: documentAnswers.every((answer) => answer.isSuccess),
  };
  // One value, so the model is given the reads and nothing else.
  const reads = useMemo<IssueTreeReads>(
    () => ({
      asks: asks.data,
      comments: comments.data,
      coverage: coverage.data,
      decisions: decisions.data,
      documents: documents.blocks,
      issue,
      messages: messages.data,
      results: results.data,
      viewer,
    }),
    [
      asks.data,
      comments.data,
      coverage.data,
      decisions.data,
      documents.blocks,
      issue,
      messages.data,
      results.data,
      viewer,
    ]
  );
  // One request for every name, not one per read that landed. Each of these reads adds nodes to
  // the tree as it arrives, so asking while any is still out would ask for the addresses known
  // so far and ask again for the rest: measured on this pod, that cost the first load two reads
  // and sometimes three, where the design is "the names come last and all at once" (above) and
  // the first load's budget is 40 requests. The reader's login
  // is one of the reads this gate waits on: it adds no node, but the tree is built again when
  // it answers, since it says which questions wait on the reader. Every one of these reads is
  // always enabled, so each ends in an answer or an error and none of them holds the names for
  // good. Nothing waits on the names: until they land the tree draws with each chip naming its
  // target's address.
  const treeRead =
    !asks.isPending &&
    !comments.isPending &&
    !coverage.isPending &&
    !decisions.isPending &&
    !messages.isPending &&
    !results.isPending &&
    !who.isPending &&
    !documents.pending;
  // No tree is built from a part of the reads: until `treeRead` first holds, no row draws (the
  // page's first frame waits on it, `slots/first-frame.tsx`) and no address is asked for, so a
  // tree built from each read as it lands - and walked for its addresses - would be built for
  // nothing, once per read of a cold load. The tree stands at the issue alone meanwhile, one tree
  // for every caller (`sharedTree`). Once `treeRead` has held it stays latched, so a read that
  // runs again later (a Retry, a refresh) never puts the tree back: the page builds from every
  // read that has answered, as it does for each later one.
  const [everRead, setEverRead] = useState(treeRead);
  if (treeRead && !everRead) setEverRead(true);
  const built = treeRead || everRead;
  const unnamed = useMemo(
    () => sharedTree(built ? reads : { documents: [], issue }),
    [built, issue, reads]
  );
  const refs = useMemo(
    () => (built ? treeReferences(unnamed, asks.data) : NO_REFS),
    [asks.data, built, unnamed]
  );
  // The last answer stands while the next one loads and after it fails, because the key is the
  // set of addresses itself: one comment, message, ask or block arriving changes that set, and
  // without this the whole page would fall back to no names at all - every block row drawn with
  // empty text and every chip with its raw address - until the new read lands, and for as long
  // as it keeps failing. The answer that stands is the one the cache holds now for the set the
  // read answered last, read by an observer that never fetches (`useLastAnswered`). Merging the
  // two answers by `ref` would say no more than this does: the new read names every address the
  // tree now holds, so the only names it lacks are the ones the previous answer carries, which is
  // what is kept here. A name that moved is a stale word until a read under the new key
  // succeeds, where a dropped one is the whole page's words at once; while that read stands
  // failed - until its Retry, window focus or an event reads it again (`EVENT_FRESH`) - the view
  // says so (`IssueTreeView.namesFailure`), and goes on saying so while a read under a new set is
  // out, until every names read holds an answer under its set (`useLineRefusals`).
  //
  // The gate shuts again while a read that holds no answer runs again - a failed read's Retry,
  // window focus or an event's refresh of it, which TanStack puts back in `pending` - and the
  // names read keeps the set it was last given until the gate opens, by `useLastAnswer`, which
  // holds the last value given other than undefined: it keeps the set, and the answer is read
  // from the cache, as above. Moved to the set of none, which is no read, the line's Retry would
  // ask the read of that empty set, which names nothing, and the set it failed under would be
  // read again each time the gate opened on it once more. Kept, the line says that read's state
  // while another read runs: whether it runs again, and a Retry that asks it again. Where the
  // read that ran answers with words that cite an address the tree did not hold, the gate opens
  // on a new set, and the line stays while the read under it is out, with the same alert and the
  // focus its Retry holds (`useLineRefusals`). Until the gate first opens the set is none.
  const askedFor = useLastAnswer(treeRead ? refs : undefined) ?? NO_REFS;
  const targetsQuery = namesQuery(askedFor);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = targets.data !== undefined;
  const firstAnsweredSet = useLastAnswered(askedFor, targetsAnswered);
  const firstHeld = useQuery({
    ...namesQuery(firstAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const firstAnswer = targets.data ?? firstHeld.data;
  const first = useMemo(
    () => (firstAnswer === undefined ? undefined : (firstAnswer.targets ?? [])),
    [firstAnswer]
  );
  const firstTree = useMemo(
    () => (first === undefined ? unnamed : sharedTree({ ...reads, targets: first })),
    [first, reads, unnamed]
  );
  // What the named tree's words cite that the first read was not given: a typed block's words
  // come from that read's answer, so what they cite is known only now (above). An empty set is
  // no request; the names already in hand stand while a new non-empty set loads and after its
  // read fails, and the line stays while a read under a new set is out, as above
  // (`useLineRefusals`).
  //
  // An address leaves this set only once the first read is asked for it (`askedFor`), not once
  // the tree holds it some other way (`refs`): while the gate is shut, a comment that cites it
  // brings it into the tree's own set and not into the first read's, which keeps the set it was
  // given until the gate opens, and an address measured against the tree's set left the one
  // more read with no read asked for it - every read then held an answer, and the line left the
  // page with the focus its Retry held. An address the tree holds some other way comes into this
  // set only as before, where it was in it already: the first read names it once the gate opens,
  // and no second read is asked for it meanwhile. The set this held last (`kept`) is written
  // during render, as `useLastAnswer`'s ref is, with the set of that render.
  const kept = useRef<readonly string[]>([]);
  const extra = useMemo(() => {
    if (first === undefined) return [];
    const asked = new Set(askedFor);
    const held = new Set(refs);
    const before = new Set(kept.current);
    return treeReferences(firstTree).filter(
      (reference) => !asked.has(reference) && (!held.has(reference) || before.has(reference))
    );
  }, [askedFor, first, firstTree, refs]);
  kept.current = extra;
  const moreQuery = namesQuery(extra);
  const moreHash = useMemo(() => hashKey(moreQuery.queryKey), [moreQuery]);
  const more = useQuery({ ...moreQuery, ...EVENT_FRESH });
  // Both answers, the second's standing for an address both name that it is asked for now
  // (`extra`), and the first's for every other: an answer the second gave for an older set,
  // kept while its new set loads or after that read fails, may name an address the first read
  // has taken over since, whose name it holds from before. Where nothing is left for the second
  // read to name, the answer it gave before is dropped, as the set it answered last becomes none,
  // which holds no answer: its query is disabled and never answers again, so that answer would
  // have the page publish for good a name for an address no read asks for any more. A link
  // beside the tree draws a published name in place of the one it reads of its own, and the
  // feed refreshes a names read only for an address its key holds (`referenceNameTargets`), so
  // no event would ever move that name.
  const moreAnswered = extra.length === 0 || more.data !== undefined;
  const moreAnsweredSet = useLastAnswered(extra, moreAnswered);
  const moreHeld = useQuery({
    ...namesQuery(moreAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const moreAnswer = more.data ?? moreHeld.data;
  const named = useMemo(() => {
    const added = moreAnswer?.targets ?? [];
    if (first === undefined || added.length === 0) return first;
    const asked = new Set(extra);
    const ordered = [
      ...added.filter((target) => !asked.has(target.ref)),
      ...first,
      ...added.filter((target) => asked.has(target.ref)),
    ];
    return [...new Map(ordered.map((target) => [target.ref, target])).values()];
  }, [extra, first, moreAnswer]);
  // Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): the first
  // read holds an answer. It is always made, since the root's words cite the issue's own key.
  // The one more read is no part of it: it names only what a block's words cite, and gives no
  // node its words.
  const namesHeld = first !== undefined;
  // The names stand failed, the names in hand standing through it (above), from a failure of a
  // names read that holds no answer under its set until every one of them asked for holds one,
  // by one count of their failures (`useLineRefusals`), so the line says a failure again only
  // for a new one: neither a read back on a set it has counted nor one read answering while
  // another does not changes it. The second read holds an answer where nothing is left for it to
  // name (`moreAnswered`): its query is disabled then and would never run again to answer, so
  // a line that waited on it would stay for good. Where a comment cites the address the second
  // read failed on, that read goes on naming it until the first read is asked for it (`extra`),
  // which it is not while the gate is shut, so the line stays on the second read's failure
  // meanwhile; once the first read is asked for the address, the line stays on the first read's
  // read of that set, until that read answers. The Retry asks again each names read that holds
  // no answer under its set, and the line is busy while one of those runs.
  const [{ refusals: failure, speaks, stands }] = useLineRefusals([
    [
      { errorUpdateCount: targets.errorUpdateCount, failing: !targetsAnswered, hash: targetsHash },
      { errorUpdateCount: more.errorUpdateCount, failing: !moreAnswered, hash: moreHash },
    ],
  ]);
  const retrying = (!targetsAnswered && targets.isFetching) || (!moreAnswered && more.isFetching);
  const { refetch: refetchTargets } = targets;
  const { refetch: refetchMore } = more;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            failure,
            retry: () => {
              if (!targetsAnswered) void refetchTargets();
              if (!moreAnswered) void refetchMore();
            },
            retrying,
            speaks,
          }
        : undefined,
    [failure, moreAnswered, refetchMore, refetchTargets, retrying, speaks, stands, targetsAnswered]
  );
  // The same answer every surface of this page would otherwise read one pointer at a time, which
  // a link in a document, in a decision's card or in a comment's preview shows, a row's in-place
  // chip and every one line of a node too (`refs/reference-names.tsx`, R20). The page publishes
  // how each target is named, by the one rule a chip of the tree is named by (`targetNaming`),
  // and the store projects each once, so every one of them draws a target in the same words.
  // Beside the readings go the references the read answered ambiguous and those it answered
  // gone, read by that same rule, each of which a surface draws as its author wrote it rather
  // than reading it itself; those it answered with nothing to name them by, which a surface reads
  // itself, as a link to one does; each named issue's status, which the mark beside a reference
  // to it draws; the references whose post its author edited, which a link marks ` · edited`
  // after it cuts the name to its own length, so no cut takes the mark, and those whose post its
  // author deleted, by the delete, which a row's words draw as the deleted line with its actor
  // named as the page names an author; and every reference the page asks the read for, which a
  // surface waits on the page's answer for rather than reading it itself, from before the first
  // answer on. A chip's reading is read from the issue, the documents' blocks and the names alone
  // (`treeContext`), so it is built from those and nothing else: an answer of any other read - an
  // ask, a comment, the coverage, the reader's login - names nothing new.
  // One naming for every caller that reads the same documents, issue and names (`builtNamings`):
  // each caller built a chip for every target of the batched read from them.
  const naming = useMemo(
    () =>
      named === undefined
        ? NO_TARGET_NAMING
        : sharedAnswer(
            builtNamings,
            NAMINGS_KEPT,
            NAMING_FIELDS,
            { documents: documents.blocks, issue, targets: named },
            targetNaming
          ),
    [documents.blocks, issue, named]
  );
  // The tree is read anew whenever any of its reads answers, and so is each set of references
  // published from it; the store hands readers the set it already holds where a new one holds
  // the same references (`refs/reference-names.tsx`'s `merged`), so such a set draws nothing
  // again. Callers that read the same answers publish one value (`sharedPublished`).
  const published = useMemo<PublishedReferences>(
    () => sharedPublished(naming, refs, extra),
    [extra, naming, refs]
  );
  usePublishReferenceNames(published);
  // The page's first frame waits until the names the tree is built from have settled, so no row
  // draws with a reference's address and then again with its name, and no sentence of In short
  // draws after the first row: both batched names reads, the one more that names what a typed
  // block's words cite included, whose answer builds the whole tree again (`root`) and every row
  // with it. A names read that failed leaves no names to wait for (`namesFailure`). Told in the
  // layout phase of the commit that holds the answer, which is also the commit that publishes it.
  const namesSettled = namesFailure !== undefined || (namesHeld && moreAnswered);
  const tellNamesSettled = useContext(NamesSettledContext);
  useLayoutEffect(() => {
    if (namesSettled) tellNamesSettled?.();
  }, [namesSettled, tellNamesSettled]);
  const root = useMemo(
    () =>
      named === undefined || named === first ? firstTree : sharedTree({ ...reads, targets: named }),
    [first, firstTree, named, reads]
  );
  return useMemo(
    () => ({
      blocksHeld: documents.held,
      blocksRead: documents.read,
      namesFailure,
      namesHeld,
      published,
      root,
    }),
    [documents.held, documents.read, namesFailure, namesHeld, published, root]
  );
}
