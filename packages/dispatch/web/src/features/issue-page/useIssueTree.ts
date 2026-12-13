import type { CitedReferenceTarget } from "@legion/contracts";
import {
  hashKey,
  type QueryKey,
  queryOptions,
  type UseQueryResult,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { useCallback, useMemo, useRef } from "react";

import { api } from "../../api/client";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueCheckResultsQuery,
  type ReferenceTargetsAnswer,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { AskRead, CommentRead, MessageRead, ReferenceTarget } from "../../api/types";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { askQuery, commentQuery, EVENT_FRESH, standsFailed } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { useActReads } from "./act-reads";
import { type AddressTarget, pathToTarget } from "./issue-address";
import {
  type DocumentBlocks,
  type IssueTreeReads,
  nodeWords,
  sharedIssueTree,
  type TreeNode,
  type ViewAsk,
} from "./issue-tree";
import type { Preset } from "./page-words";
import { isFilter, presetView } from "./presets";
import { addAskedReference, citedReferences } from "./row-references";
import type { PageIssue } from "./slot-props";
import { specSummary } from "./spec-summary";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";
import { messageThreadQuery } from "./threads/thread-lookup";
import { askState } from "./tree-drafts";
import {
  DRAWN_LEVELS,
  type DrawnRow,
  firstFold,
  NARROW_LEVELS,
  pathTo,
  treeRows,
  withPathOpen,
} from "./tree-fold";
import { nodesInOrder } from "./tree-keys";
import {
  blocksKey,
  blocksUnreadable,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
  SOURCE_LINES,
} from "./tree-read-state";
import { useLineRefusals } from "./useLineRefusals";
import type { AddressedItems, ViewReads } from "./view-reads";

/** The issue's tree, and how far the reads it is built from have got. */
export interface IssueTreeView {
  /** The lines of the source reads that stand failed: the six reads in query order, then each
   *  document's blocks. A read the view does not send (`sends`) draws no line, whatever the
   *  cache holds under its key. The names' line is separate (`namesFailure`). */
  readonly failed: readonly FailedRead[];
  /** The reads of the issue's conversation as the tree took them in: the asks, the comments and
   *  the messages its view reads (`ViewReads`), each with what the address names beside them
   *  (`AddressedItems`) - the ask read whole, the comment's thread, the message's thread - and
   *  each undefined until its read has answered, and where the view reads none and the address
   *  names nothing of it; and whether each of the six source reads the view sends holds an
   *  answer and every read of what the address names has answered (`held`). */
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
    readonly messages: IssueTreeReads["messages"];
  };
  /** Every source read the view sends, every read of what the address names beside them
   *  (`AddressedItems`) and each document's blocks has answered with data or failure. A read the
   *  view does not send is no part of it. Neither the reader's login nor the names place rows,
   *  so neither holds this back. */
  readonly readsSettled: boolean;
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
   *  reads are the batched one, which names what a typed block's words cite too, and each act's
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
   *  say; and while one read answers and another does not. It says a failure again only for a
   *  new one (`NamesFailure.failure`). A refresh that fails over an answer a read holds counts
   *  nothing (`standsFailed`). */
  readonly namesFailure: NamesFailure | undefined;
  /** Whether the names the tree is built from are held: the batched names read has answered
   *  (`useIssueTree`), or the view asks it for no address (`ViewReads.names`), once every other
   *  read has answered. A view that names its drawn rows always asks it for the issue's own
   *  key: the root's words write it (`issue-tree.ts`'s `assemble`), and a key written bare is an
   *  address the read names (`row-references.ts`'s `citedReferences`). It alone gives a plan
   *  task's and a callout's words, as what it answers for the block's own address, which it is
   *  given (`tree-drafts.ts`'s `addDocumentBlocks`): until it answers such a node has none, and
   *  a view that reads the nodes' words - a words filter's count, or its line that nothing holds
   *  the words - waits on it. What it answers cited is no part of this: those are the addresses a
   *  block's words cite that the read was not given, none a node's own address, so they give no
   *  node its words. The batched read's last answer stands while its read of a new set of
   *  addresses is out or has failed (`namesFailure`), so the names stay held then; where its
   *  very first read fails it holds none, and this is false until it answers. */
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
export function treeDocumentIds(issue: PageIssue): string[] {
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
 * Every `dispatch://` address `nodes` hold: each node's own, so a block's words can be read,
 * each chip's, so a chip can name its target, the one a filter's row draws its parent's line by
 * (`TreeNode.parentLine`), which links the row to that parent - Plan's chart links a task to the
 * statement it serves by it - and each one a node's words or its answer cite, so a row links
 * what its words name from this read and makes none per mention (`row-references.ts`). This is
 * what the batched reference read is given, which is why the page draws every chip and every
 * link in one request rather than one per node (R21); what a block whose words come from that
 * read's own answer cites, the read names too, as it is asked under `cited=include`
 * (`treeNamesQuery`). It is here, beside the reads it is the key of, and not beside the model,
 * which makes no read; what a
 * text cites is read by `citedReferences` (`row-references.ts`), over the one reader of a text's
 * citations (`text-references.ts`).
 *
 * Beside an issue's whole spec goes the issue's own address. A link titles the spec by the
 * issue's title (`issueOrDocumentTitle`), which the read answers only under that address, so
 * without it a plain line the page feeds would name another issue's spec by the page's word for
 * a document, where a link and a line's own read name it by that title (`tree-drafts.ts`'s
 * `treeContext`).
 *
 * The note a person wrote as they declined an ask is drawn under the ask's row in the Decisions
 * view (`DecisionsRow.tsx`'s `Declined`) from the asks read, not from a node, so what the note of
 * each of `declined` cites is asked for here too. An ask is declined by the tree's own rule
 * (`askState`): the server stores a decline as a `resolved` ask whose resolution is of kind
 * `declined`. An ask read without its words holds no note.
 */
export function nodeReferences(
  nodes: readonly TreeNode[],
  declined: readonly ViewAsk[],
  options?: { readonly omitOwnChecks?: boolean }
): string[] {
  const refs = new Set<string>();
  for (const node of nodes) {
    const skipSelf =
      options?.omitOwnChecks === true && node.type === "check" && node.tree !== undefined;
    if (!skipSelf && node.reference !== undefined) addAskedReference(refs, node.reference);
    for (const chip of [...node.chips, ...node.alsoUnder]) addAskedReference(refs, chip.ref);
    const line = node.parentLine?.reference;
    if (line !== undefined) addAskedReference(refs, line);
    addNodeCitations(refs, node);
  }
  for (const ask of declined) {
    if ("words_omitted" in ask || askState(ask) !== "declined") continue;
    for (const reference of citedReferences(ask.resolution?.reason ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
  }
  return [...refs];
}

/** References in a drawn node's words, including an answered question's answer. */
function addNodeCitations(refs: Set<string>, node: TreeNode): void {
  for (const reference of citedReferences(nodeWords(node))) addAskedReference(refs, reference);
  // An answer's text is a whole stored text, where a node's words are a projection of pieces.
  for (const reference of citedReferences(node.answer?.text ?? "", { wholeText: true })) {
    addAskedReference(refs, reference);
  }
}

/**
 * The nodes `view` draws over the tree `root` before the reader acts, in and below the
 * viewport, at every width, which its names read is asked for: the
 * issue itself, whose words write its own key; on Conversation and Spec, whose head draws the
 * issue's three sentences, the spec's summary (`specSummary`), which neither draws as a row; and
 * every row the outline's first draw draws, read as `IssueTree` reads it: `treeRows` over the
 * view the slot hands it (`presetView`, with the node `target` names kept and the summary left
 * out), with the fold of its first draw (`firstFold`) - every branch open under a filter, the
 * frontier's alone with none on, and the path down to the node `target` names held open. With
 * no filter on and no node named, the page opens on the first question that waits on the reader
 * (`IssueTree`'s opening), and where that question's row is drawn nowhere the opening unfolds
 * the path to it, so its rows are drawn too. Dashboard and Threads draw no row of the tree, and
 * read no names for it (`ViewReads.names`).
 */
export function drawnNodes(
  root: TreeNode,
  view: Preset,
  target: AddressTarget | undefined,
  specSlug: string
): TreeNode[] {
  const { memo, rows } = initialDrawing(root, view, target, specSlug);
  const nodes: TreeNode[] = [root];
  if (memo !== undefined && (view === "conversation" || view === "spec")) nodes.push(memo);
  for (const row of rows) if (row.kind === "node") nodes.push(row.node);
  return nodes;
}

/** The initial projection and fold shared by the names read and view-press prefetch.
 *  `opening` is the row whose body the Conversation opening focuses, even when its branch
 *  stays folded. The drawing keeps the page's Focus branch across view changes; without one,
 *  a question not yet drawn below 1024 px opens at its parent (`goToNode`). */
export function initialDrawing(
  root: TreeNode,
  view: Preset,
  target: AddressTarget | undefined,
  specSlug: string,
  drawing?: { readonly branch: string | undefined; readonly narrow: boolean }
): {
  readonly memo: TreeNode | undefined;
  readonly opening: string | undefined;
  readonly rows: readonly DrawnRow[];
} {
  const reveal = pathToTarget(root, target) ?? [];
  const last = reveal.at(-1);
  const named: ReadonlySet<string> = new Set(last === undefined ? [] : [last.id]);
  const memo = specSummary(root, specSlug);
  const shown = isFilter(view)
    ? presetView(root, view, "", named)
    : presetView(root, "conversation", "", named, memo?.id);
  const path = reveal.map((node) => node.id);
  const branch = drawing?.branch;
  const rootedPath = branch === undefined ? undefined : pathTo(shown.root, branch);
  const rooted = rootedPath?.at(-1) ?? shown.root;
  const fold = firstFold(rooted, path, shown.filtering);
  const zoomed = drawing?.narrow === true && shown.rootRow;
  const levels = zoomed ? NARROW_LEVELS : DRAWN_LEVELS;
  let rows = treeRows(
    rooted,
    fold,
    rootedPath?.slice(0, -1).map((node) => node.id),
    levels
  );
  const question =
    shown.rootRow && last === undefined && branch === undefined
      ? nodesInOrder(shown.root).find((node) => node.type === "ask" && node.waiting)?.id
      : undefined;
  if (
    question !== undefined &&
    !rows.some((row) => row.kind === "node" && row.node.id === question)
  ) {
    const chain = (pathTo(shown.root, question) ?? []).slice(0, -1);
    const above = chain.map((node) => node.id);
    const opened = withPathOpen(fold, above, above);
    rows = zoomed
      ? treeRows(chain.at(-1) ?? shown.root, opened, above.slice(0, -1), levels)
      : treeRows(shown.root, opened);
  }
  const first = rows.find((row) => row.kind === "node" && row.node.id !== shown.root.id);
  const opening =
    shown.rootRow && last === undefined
      ? (question ?? (first?.kind === "node" ? first.node.id : undefined))
      : undefined;
  return { memo, opening, rows };
}

/**
 * The addresses the batched names read is given for the view of `reads` over the tree `root`
 * are those of the nodes it draws (`drawnNodes`) and of the declined
 * asks among them, those of every node and every declined ask under a words filter, which
 * matches on each node's words and counts all four filters' kinds over the whole tree, and none
 * on a view that draws no row of the tree (`ViewReads.names`).
 */
function viewReferences(
  root: TreeNode,
  reads: Pick<ViewReads, "names" | "preset" | "target">,
  specSlug: string,
  asks: readonly ViewAsk[] = []
): string[] {
  if (reads.names === "none") return [];
  if (reads.names === "every") return nodeReferences(nodesInOrder(root), asks);
  const nodes = drawnNodes(root, reads.preset, reads.target, specSlug);
  const drawn = new Set(nodes.map((node) => node.reference));
  const refs = new Set(
    nodeReferences(
      nodes,
      asks.filter((ask) =>
        drawn.has(buildDispatchReference({ id: ask.id, key: root.id, kind: "ask" }))
      ),
      { omitOwnChecks: reads.preset === "verification" }
    )
  );
  if (reads.preset === "spec") {
    // Spec's left column draws shaping decisions' words, even though the filter draws no
    // row for them. Their citations need batched names too; the links to the decisions
    // themselves already carry their quotes and need no separate name.
    const statements = new Set(
      nodes.filter((node) => node.statement).map((node) => node.reference?.replace(/@v\d+/g, ""))
    );
    for (const node of nodesInOrder(root)) {
      if (
        !node.replaced &&
        (node.type === "decision" || (node.type === "ask" && node.answer !== undefined)) &&
        node.chips.some((chip) => statements.has(chip.ref.replace(/@v\d+/g, "")))
      )
        addNodeCitations(refs, node);
    }
  }
  return [...refs];
}

/** The set of addresses the batched names read is given until the gate first opens: none, and
 *  the same empty set on every render, so the read's options are made once meanwhile. */
const NO_REFS: readonly string[] = [];

/** The names of a set of no address, which no read answers: none, the same on every render. */
const NO_TARGETS: readonly ReferenceTarget[] = [];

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

/** The threads the outline draws (`listIssueMessages` with `outline: "true"`): those a person
 *  wrote in whose root the project's Legion daemon did not write, in the whole read's shape.
 *  Beneath the whole read's key, so every message event that
 *  refreshes `["issue-messages", key]` refreshes it, and never that key, so a reader of every
 *  message never draws this one's fewer threads. */
export const issueMessagesOutlineQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key, { outline: true }],
    queryFn: () => api.listIssueMessages(key, undefined, { outline: "true" }),
  });

/** Whether a view sends `read` (`view-reads.ts`): every read but one that stands in for a read it
 *  does not send, which is observed with `enabled: false`. An observer of such a read holds no
 *  request, and nothing that waits on the view's reads waits on it. */
export function sends(read: { readonly enabled?: unknown }): boolean {
  return read.enabled !== false;
}

/** Whether `read` is the read `whole` defines, under its key: the read whole and not one shape of
 * it a cut narrowed. The outline's writer observes whole reads unsent where its view omits them. */
export function readsWhole(
  read: { readonly enabled?: unknown; readonly queryKey: QueryKey },
  whole: { readonly queryKey: QueryKey }
): boolean {
  return sends(read) && hashKey(read.queryKey) === hashKey(whole.queryKey);
}

/** `answer`'s rows with each of `added` in place of the row of its id, and each one no row has
 *  added after them: what an address names, read whole, beside a view's own read of the list. */
function withItems<T>(
  answer: readonly T[] | undefined,
  added: readonly T[],
  idOf: (row: T) => string
): readonly T[] | undefined {
  if (added.length === 0) return answer;
  const byId = new Map(added.map((row) => [idOf(row), row]));
  const kept = (answer ?? []).map((row) => byId.get(idOf(row)) ?? row);
  const held = new Set(kept.map(idOf));
  return [...kept, ...added.filter((row) => !held.has(idOf(row)))];
}

/**
 * `results` with each check that `whole` holds taken whole in place of the view's row of it: the
 * per-check reads an act sent (`act-reads.tsx`), which hold that check's results with their words
 * where the view's read holds their standing fields alone. `results`
 * as it stands while no such read has answered, and none while it has not answered itself.
 */
function withWholeChecks<
  C extends { readonly block_id: string },
  R extends { readonly checks: readonly C[] | null },
>(
  results: R | undefined,
  whole: readonly ({ readonly checks: readonly C[] | null } | undefined)[]
): R | undefined {
  if (results === undefined) return undefined;
  const held = new Map(
    whole.flatMap((answer) => (answer?.checks ?? []).map((check) => [check.block_id, check]))
  );
  if (held.size === 0) return results;
  return {
    ...results,
    checks: (results.checks ?? []).map((check) => held.get(check.block_id) ?? check),
  };
}

/** A check as the tree takes it from a results read, whole or narrowed. */
type ViewCheck = NonNullable<NonNullable<IssueTreeReads["results"]>["checks"]>[number];

/** Stable combiner for the per-check reads; unchanged answers keep their array identity. */
function checkAnswers(answers: readonly { readonly data: IssueTreeReads["results"] }[]) {
  return answers.map((answer) => answer.data);
}

/** What each item the address names beside the view's own reads answers (`ViewReads.items`),
 *  read whole under its own route's key: the ask with its thread, the comment with the replies
 *  under it, the comment at the head of the thread a reply is in, and the message's whole
 *  thread. Each undefined until its read has answered, and where the address names none. */
export interface AddressedAnswers {
  readonly ask: AskRead | undefined;
  readonly comment: CommentRead | undefined;
  readonly head: CommentRead | undefined;
  readonly message: MessageRead | undefined;
}

/** The answers of an address that names no item, as a press's address names none
 *  (`view-reads.ts`'s `useViewPress`). */
export const NO_ADDRESSED_ANSWERS: AddressedAnswers = {
  ask: undefined,
  comment: undefined,
  head: undefined,
  message: undefined,
};

/**
 * What the address names beside the view's own reads (`ViewReads.items`), each read whole under
 * its own route's key, which the address's landing and Threads' lookups read it by too: the ask,
 * the comment with the replies under it and, for a reply, the thread it is in, read by the head
 * its `reply_to` names, and the message's whole thread. `pending` while one of them has not given
 * its first answer.
 *
 * An item's read waits on its first answer alone, a failure among them: one that failed - an id
 * no record holds answers 404 - holds the tree back no more while another observer of its key
 * reads it again (the address's landing, `useItemLanding`), which TanStack puts back in
 * `pending`. Waiting on that refetch would let the landing it serves go, and come back, and read
 * it again, for ever.
 */
export function useAddressedItems(
  key: string,
  items: AddressedItems
): { readonly answers: AddressedAnswers; readonly pending: boolean } {
  const addressedAsk = useQuery({
    ...askQuery(items.ask),
    ...EVENT_FRESH,
    enabled: items.ask !== undefined,
  });
  const addressedComment = useQuery({
    ...commentQuery(items.comment),
    ...EVENT_FRESH,
    enabled: items.comment !== undefined,
  });
  const threadHead =
    items.comment === undefined
      ? undefined
      : (addressedComment.data?.comment.reply_to ?? undefined);
  const addressedHead = useQuery({
    ...commentQuery(threadHead),
    ...EVENT_FRESH,
    enabled: threadHead !== undefined,
  });
  const addressedMessage = useQuery({
    ...messageThreadQuery(key, items.message),
    ...EVENT_FRESH,
    enabled: items.message !== undefined,
  });
  const firstAnswerOut = (read: {
    readonly errorUpdateCount: number;
    readonly isPending: boolean;
  }) => read.isPending && read.errorUpdateCount === 0;
  return {
    answers: {
      ask: addressedAsk.data,
      comment: addressedComment.data,
      head: addressedHead.data,
      message: addressedMessage.data,
    },
    pending:
      (items.ask !== undefined && firstAnswerOut(addressedAsk)) ||
      (items.comment !== undefined && firstAnswerOut(addressedComment)) ||
      (threadHead !== undefined && firstAnswerOut(addressedHead)) ||
      (items.message !== undefined && firstAnswerOut(addressedMessage)),
  };
}

/** Each answer the tree of a view is built from (`unnamedTree`), as the view's own observers
 *  hold it (`useIssueTree`) or as the cache does (`view-reads.ts`'s `useViewPress`): each
 *  undefined while its read holds none. A read the view does not send is given as the cache
 *  holds it under its key, and the tree takes nothing of it (`sends`). */
export interface TreeAnswers {
  readonly asks: IssueTreeReads["asks"];
  /** The whole results of each check whose result rows an act drew (`act-reads.tsx`), in the
   *  acts' order. */
  readonly checks: readonly IssueTreeReads["results"][];
  readonly comments: IssueTreeReads["comments"];
  readonly coverage: IssueTreeReads["coverage"];
  readonly decisions: IssueTreeReads["decisions"];
  /** The blocks of each document the tree reads (`treeDocumentIds`), none for one whose read
   *  holds none. */
  readonly documents: readonly DocumentBlocks[];
  readonly items: AddressedAnswers;
  readonly messages: IssueTreeReads["messages"];
  readonly results: IssueTreeReads["results"];
  readonly viewer: string | undefined;
}

/** The tree of a view before its names (`unnamedTree`): the reads it is built from, the
 *  conversation's among them as the tree took them in, and the set of addresses its batched
 *  names read is given. */
export interface UnnamedTree {
  readonly conversation: Omit<IssueTreeView["reads"], "held">;
  readonly reads: IssueTreeReads;
  readonly refs: readonly string[];
  readonly root: TreeNode;
}

/**
 * The tree of `view` of `issue` from `answers`, before its names, and the set of addresses its
 * batched names read is given (`viewReferences`). The one place both build it: the tree's own hook
 * from its observers once every read its gate waits on has answered (`useIssueTree`), and a press
 * of a view from the cache as soon as those reads have answered there, before React draws any of
 * them (`view-reads.ts`'s `useViewPress`). So the press and the tree it turns on ask the names
 * read under one key, and the press's request is the only one.
 *
 * The conversation's reads are the view's own, each with what the address names read whole in
 * place of the view's row of it (`withItems`), and the results the view's own, with each check an
 * act read whole in place of the view's row of it (`withWholeChecks`).
 */
export function unnamedTree(issue: PageIssue, view: ViewReads, answers: TreeAnswers): UnnamedTree {
  const key = issue.key;
  const { ask, comment, head, message } = answers.items;
  const askItem = ask?.ask;
  const conversation: UnnamedTree["conversation"] = {
    asks: withItems(
      sends(view.asks) ? answers.asks : undefined,
      askItem?.issue_key === key ? [askItem] : [],
      (row) => row.id
    ),
    comments: withItems(
      sends(view.comments) ? answers.comments : undefined,
      [head, comment].flatMap((thread) =>
        thread === undefined
          ? []
          : [thread.comment, ...(thread.replies ?? [])].filter((row) => row.issue_key === key)
      ),
      (row) => row.id
    ),
    messages: withItems(
      sends(view.messages) ? answers.messages : undefined,
      message?.message.issue_key === key ? [message] : [],
      (thread: MessageRead) => thread.message.id
    ),
  };
  const reads: IssueTreeReads = {
    ...conversation,
    coverage: answers.coverage,
    decisions: answers.decisions,
    documents: answers.documents,
    issue,
    results: withWholeChecks<ViewCheck, NonNullable<IssueTreeReads["results"]>>(
      answers.results,
      answers.checks
    ),
    viewer: answers.viewer,
  };
  const root = sharedIssueTree(reads);
  const refs = viewReferences(root, view, primarySpec(issue)?.slug ?? "", conversation.asks);
  return { conversation, reads, refs, root };
}

/** The option the tree's names read is asked under: one value, so its key is made of the same
 *  parts on every render. */
const CITED_NAMES = { cited: "include" } as const;

/** The tree's batched names read of `refs` (`referenceTargetsQuery`), under `cited=include`, so
 *  its answer names what the words of the blocks it answers cite as well: the one read and key
 *  both the tree (`useIssueTree`) and a press of its view (`view-reads.ts`'s `useViewPress`) ask
 *  it under, so the press's request is the tree's. */
export const treeNamesQuery = (refs: readonly string[]) => referenceTargetsQuery(refs, CITED_NAMES);

/**
 * The members of the tree's names read as the tree takes them, and the reference of each it
 * answered cited (`cited=include`). The server echoes a cited address as the block's words write
 * it, and a row looks a name up under the reference the page's reader reads those words as
 * (`citedReferences`, by which `nodeReferences` asks too): so each cited member is taken under
 * that reference, a dashboard address in the words under the `dispatch://` address it opens, and
 * one the reader reads as no reference under the address as echoed.
 */
function pageNamed(targets: readonly CitedReferenceTarget[]): {
  readonly cited: readonly string[];
  readonly targets: readonly ReferenceTarget[];
} {
  const cited: string[] = [];
  const named = targets.map((target) => {
    if (target.cited !== true) return target;
    const reference = citedReferences(target.ref)[0] ?? target.ref;
    cited.push(reference);
    return reference === target.ref ? target : { ...target, ref: reference };
  });
  return { cited, targets: named };
}

/**
 * The six reads the tree's nodes other than the issue's children and the documents' blocks come
 * from, as `view` reads them, in the order every observer group of them takes them: the coverage,
 * the decisions, the results, the asks, the comments and the messages. Each is under the key and
 * with the freshness every observer of it reads it by, so none costs a request of its own.
 */
function sourceQueries(key: string, view: ViewReads) {
  return [
    { ...view.coverage, ...EVENT_FRESH },
    // The decisions' outline: each entry whole but an ask's that no view draws by its own
    // words, whose words the asks read holds (`decisions?outline=true`).
    { ...issueDecisionsOutlineQuery(key, true), ...EVENT_FRESH },
    { ...view.results, ...EVENT_FRESH },
    { ...view.asks, ...EVENT_FRESH },
    // Under the keys the margin, the history and the focused row's facts read too, so a reader
    // opening the panel after the tree finds them answered rather than read a second time.
    { ...view.comments, ...EVENT_FRESH },
    { ...view.messages, ...EVENT_FRESH },
  ] as const;
}

/** Whether `view` sends each of `sourceQueries`' reads, in their order (`sends`): the decisions'
 *  outline every view sends. */
function sourcesSent(view: ViewReads): readonly boolean[] {
  return [
    sends(view.coverage),
    true,
    sends(view.results),
    sends(view.asks),
    sends(view.comments),
    sends(view.messages),
  ];
}

/** The blocks read of each of `documentIds`, under the key and with the freshness every observer
 *  of it reads it by, so none costs a request of its own. */
function blocksQueries(documentIds: readonly string[]) {
  return documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH }));
}

/**
 * Whether every read the tree of `view` of `issue` is built from has answered, with its data or
 * with its failure (`IssueTreeView.readsSettled`): read off the states of those reads alone - the
 * six source reads the view sends (`sourceQueries`), what the address names beside them
 * (`useAddressedItems`) and each document's blocks - and never off the tree, which this builds
 * none of. Each observer group's `combine` gives that answer alone, so a caller draws again only
 * when it changes, and not on every answer the tree would take in.
 */
export function useTreeReadsSettled(issue: PageIssue, view: ViewReads): boolean {
  const sent = sourcesSent(view);
  const sourcesSettled = useQueries({
    combine: (answers) => answers.every((answer, index) => !sent[index] || !answer.isPending),
    queries: sourceQueries(issue.key, view),
  });
  const documentsSettled = useQueries({
    combine: (answers) => answers.every((answer) => !answer.isPending),
    queries: blocksQueries(treeDocumentIds(issue)),
  });
  const items = useAddressedItems(issue.key, view.items);
  return sourcesSettled && !items.pending && documentsSettled;
}

/**
 * The issue's tree, from the reads its view makes (`reads`, `view-reads.ts`'s `viewReads`). This
 * hook is where the reads are; `buildIssueTree` is pure and holds none of them, so the model is
 * testable without a server and the page makes no request per node.
 *
 * The reads are the issue's own (handed in, because the page already has it), the coverage, the
 * decisions, the results, the issue's asks, and the blocks of the spec and of the plan and
 * Verification documents (`treeDocumentIds`) - ids, types and
 * attributes, never text, which is how a `serves` edge is held without reading a document the
 * reader has not opened (R20). Each is read in the shape its view's first draw needs:
 * the results, the asks and the coverage whole or narrowed, under the key that shape's own
 * definition gives it, which every other observer of the view takes too.
 * The conversation's comments and messages are nodes of this tree too, its turns, and the
 * comments also say which decisions a person asked to change (`tree-drafts.ts`'s `treeDrafts`,
 * `decision-review.ts`): Conversation reads the whole comments and the messages its outline
 * draws, and every other view the comments of the documents the decisions stand in alone, which
 * hold those changes, and no message. What the address names beside them is read whole and taken
 * in (`ViewReads.items`): an ask the view reads without its words, a comment's thread on a view
 * that reads no whole comments, and a message's thread. No document is a node of the tree (R3),
 * so nothing here reads a document's own text. The reader's login says which open questions
 * wait on the reader (`IssueTreeReads.viewer`).
 *
 * The names come last, in one read: the tree is built, every address its view draws
 * (`viewReferences`) is read in one batched request (`treeNamesQuery`; a set holding more
 * addresses than the server reads at once costs one request per batch of them, which no
 * ordinary issue reaches), and the tree is built again with the names in it. A typed block that
 * is no statement, check, ask or decision - a plan task, a callout - has no words until that
 * read answers, so what its words cite is in no address the read was given: the read is asked
 * under `cited=include`, so its answer names those addresses too, marked cited, and the tree is
 * built with them (`pageNamed`). The server reads what a block cites from the words that answer
 * gives it, and follows one level of citation, as the page's own words do: a node's words come
 * from the names of node addresses, every one of which the read is given, so a cited member gives
 * no node its words. Until the names answer the tree draws, with a chip naming its target's
 * address and a block of a document carrying no words yet; on every read after the first the
 * names already in hand stand while the new set loads, and after its read fails
 * (`IssueTreeView.namesFailure`). A view that draws no row of the tree asks for no name. Where a
 * press turned the view on, the press has asked the batched read already, from the cache as its
 * reads answered and under the set and the option this tree asks it under (`unnamedTree`,
 * `treeNamesQuery`), so this tree's own query finds it out or answered and sends nothing.
 */
export function useIssueTree(issue: PageIssue, view: ViewReads): IssueTreeView {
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
  // repaired or found invalid; `["decisions", key, {outline: true}]` on an ask event, a Keep and
  // a document's new version; `["issue-messages", key]` on a message event;
  // `["issue", key, "coverage"]` on a document's upload or new version;
  // `["issue", key, "results"]` on those too, on a result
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
  // `EVENT_FRESH` too: the reader's login does not change while a page is open. Each narrowed
  // read hangs beneath its whole read's key and is refreshed by every rule that refreshes it.
  //
  // A read the view does not send stands in observed and unsent (`sends`): nothing is read of it
  // and the tree takes nothing of it, whatever the cache holds under its key.
  //
  // One observer group owns both the model's answers and their compact read state. `combine`
  // shares each projection separately, so failure changes never replace the model's inputs. A
  // read the view does not send draws no line and holds nothing back.
  const sent = sourcesSent(view);
  const own = useQueries({
    combine: (
      answers
    ): {
      data: Pick<IssueTreeReads, keyof typeof SOURCE_LINES>;
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
    } => {
      const [coverage, decisions, results, asks, comments, messages] = answers;
      const sending = (
        [
          [coverage, SOURCE_LINES.coverage],
          [decisions, SOURCE_LINES.decisions],
          [results, SOURCE_LINES.results],
          [asks, SOURCE_LINES.asks],
          [comments, SOURCE_LINES.comments],
          [messages, SOURCE_LINES.messages],
        ] as const
      ).filter((_, index) => sent[index]);
      return {
        data: {
          asks: asks.data,
          comments: comments.data,
          coverage: coverage.data,
          decisions: decisions.data,
          messages: messages.data,
          results: results.data,
        },
        failed: failedLines(sending),
        held: sending.every(([answer]) => answer.data !== undefined),
        pending: sending.some(([answer]) => answer.isPending),
      };
    },
    queries: sourceQueries(key, view),
  });
  // What the reader's acts on the outline drew that the view's first load did not read
  // (`act-reads.tsx`): the whole results of each check whose result rows an act drew, each by its
  // own read (`issueCheckResultsQuery`), which the tree takes in place of the view's row of that
  // check (`withWholeChecks`), and the names each act's new rows need, one read for each act,
  // which the tree is named by beside the batched read below.
  const acts = useActReads();
  const wholeChecks = useQueries({
    combine: checkAnswers,
    queries: acts.checks.map((check) => ({
      ...issueCheckResultsQuery(key, { check }),
      ...EVENT_FRESH,
    })),
  });
  const actNameReads = useMemo(() => {
    const queries = acts.names.map((refs) => ({ ...referenceTargetsQuery(refs), ...EVENT_FRESH }));
    return { hashes: queries.map((query) => hashKey(query.queryKey)), queries };
  }, [acts.names]);
  const combineActNames = useCallback(
    (answers: readonly UseQueryResult<ReferenceTargetsAnswer, Error>[]) => ({
      reads: answers.map((answer, index) => ({
        errorUpdateCount: answer.errorUpdateCount,
        failing: answer.data === undefined,
        hash: actNameReads.hashes[index] ?? "",
        isFetching: answer.isFetching,
        refetch: answer.refetch,
      })),
      targets: answers.flatMap((answer) => answer.data?.targets ?? []),
    }),
    [actNameReads]
  );
  const actNames = useQueries({ combine: combineActNames, queries: actNameReads.queries });
  // What the address names beside the view's own reads (`ViewReads.items`), each read whole.
  const items = useAddressedItems(key, view.items);
  const itemsPending = items.pending;
  // The reader, whose own turn an open question may be (`IssueTreeReads.viewer`): the shell's
  // one read of who is signed in, so it costs no request of its own.
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  const documentIds = treeDocumentIds(issue);
  // `combine` is what keeps one value for every document's blocks: TanStack holds its answer and
  // replaces it only when a document's own read changes, where a map over the results would be a
  // new array every render and build the tree again with it. It answers whether any of them is
  // still waiting too, which is part of what holds the one batched name read back below, whether
  // every one holds blocks the tree draws (`IssueTreeView.blocksHeld`), and whether every one
  // has answered with its blocks (`IssueTreeView.blocksRead`).
  const documents = useQueries({
    combine: (
      answers
    ): {
      blocks: DocumentBlocks[];
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
      read: boolean;
    } => ({
      blocks: answers.map((answer, index) => ({
        artifactId: documentIds[index] ?? "",
        blocks: answer.data ?? [],
      })),
      // A document's line is built only for a read that stands failed: its words look the
      // document up in the issue.
      failed: failedLines(
        answers.flatMap((answer, index) => {
          if (!standsFailed(answer)) return [];
          const id = documentIds[index] ?? "";
          const line = {
            bringsQuestions: false,
            key: blocksKey(id),
            message: blocksUnreadable(issue, id),
          };
          return [[answer, line] as const];
        })
      ),
      held: answers.every((answer) => answer.data !== undefined),
      pending: answers.some((answer) => answer.isPending),
      read: answers.every((answer) => answer.isSuccess),
    }),
    queries: blocksQueries(documentIds),
  });
  // The tree before its names, and the set of addresses its names read is given, built from the
  // view's reads by the one function a press builds them by from the cache (`unnamedTree`), so
  // the press that turned this view on has already asked the names read this tree asks for, under
  // the same key. One value for as long as every answer it is built from is the same.
  const {
    ask: askAnswer,
    comment: commentAnswer,
    head: headAnswer,
    message: messageAnswer,
  } = items.answers;
  const built = useMemo(
    () =>
      unnamedTree(issue, view, {
        asks: own.data.asks,
        checks: wholeChecks,
        comments: own.data.comments,
        coverage: own.data.coverage,
        decisions: own.data.decisions,
        documents: documents.blocks,
        items: { ask: askAnswer, comment: commentAnswer, head: headAnswer, message: messageAnswer },
        messages: own.data.messages,
        results: own.data.results,
        viewer,
      }),
    [
      askAnswer,
      commentAnswer,
      documents.blocks,
      headAnswer,
      issue,
      messageAnswer,
      own.data.asks,
      own.data.comments,
      own.data.coverage,
      own.data.decisions,
      own.data.messages,
      own.data.results,
      view,
      viewer,
      wholeChecks,
    ]
  );
  const { reads, refs, root: unnamed } = built;
  // The conversation's reads as the tree took them in, one value for as long as each of them is
  // the same, whatever other read answered.
  const { asks: heldAsks, comments: heldComments, messages: heldMessages } = built.conversation;
  const conversation = useMemo(
    (): UnnamedTree["conversation"] => ({
      asks: heldAsks,
      comments: heldComments,
      messages: heldMessages,
    }),
    [heldAsks, heldComments, heldMessages]
  );
  // One request for every name, not one per read that landed. Each of these reads adds nodes to
  // the tree as it arrives, so asking while any is still out would ask for the addresses known
  // so far and ask again for the rest: measured on this pod, that cost the first load two reads
  // and sometimes three, where the design is that the names come last, in one read (above), and
  // the first load's budget is 40 requests. The reader's login
  // is one of the reads this gate waits on: it adds no node, but the tree is built again when
  // it answers, since it says which questions wait on the reader. Every one of these reads the
  // view sends is enabled, so each ends in an answer or an error and none of them holds the
  // names for good; a read it does not send is no part of the gate. Nothing waits on the names:
  // until they land the tree draws with each chip naming its target's address.
  const readsSettled = !own.pending && !itemsPending && !documents.pending;
  const treeRead = readsSettled && !who.isPending;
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
  // focus its Retry holds (`useLineRefusals`). Until the gate first opens the set is none, and
  // a view that draws no row of the tree is given none once it has opened, which is no read and
  // holds every name it asks for: none (`ViewReads.names`).
  //
  // The read is asked under `cited=include` (`treeNamesQuery`), so its answer names what the
  // words of the blocks it answers cite as well: a plan task's or a callout's words come from that
  // answer, so what they cite is in no address the read was given, and is named in the same
  // request.
  const askedFor = useLastAnswer(treeRead ? refs : undefined) ?? NO_REFS;
  const opened = useLastAnswer(treeRead ? true : undefined) === true;
  const targetsQuery = useMemo(() => treeNamesQuery(askedFor), [askedFor]);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = askedFor.length === 0 || targets.data !== undefined;
  const firstAnsweredSet = useLastAnswered(askedFor, targetsAnswered);
  const firstHeld = useQuery({
    ...treeNamesQuery(firstAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const firstAnswer = targets.data ?? firstHeld.data;
  const firstNamed = useMemo(
    () => (firstAnswer === undefined ? undefined : pageNamed(firstAnswer.targets ?? [])),
    [firstAnswer]
  );
  const first = useMemo(
    () =>
      firstNamed !== undefined
        ? firstNamed.targets
        : opened && askedFor.length === 0
          ? NO_TARGETS
          : undefined,
    [askedFor, firstNamed, opened]
  );
  // What the read answered cited, each under the reference the page reads it as (`pageNamed`):
  // the page asked the read for them with its own set, so no surface reads one for itself.
  const cited = firstNamed?.cited ?? NO_REFS;
  const firstTree = useMemo(
    () => (first === undefined ? unnamed : sharedIssueTree({ ...reads, targets: first })),
    [first, reads, unnamed]
  );
  // Beside them, the names each act's new rows need (`actNames`), which no other read asks for:
  // the first read's answer stands for an address it came to name since.
  const actTargets = actNames.targets;
  const named = useMemo(() => {
    if (first === undefined || actTargets.length === 0) return first;
    return [...new Map([...actTargets, ...first].map((target) => [target.ref, target])).values()];
  }, [actTargets, first]);
  // Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): the first
  // read holds an answer. It is always made, since the root's words cite the issue's own key.
  const namesHeld = first !== undefined;
  // The names stand failed, the names in hand standing through it (above), from a failure of a
  // names read that holds no answer under its set until every one of them asked for holds one,
  // by one count of their failures (`useLineRefusals`), so the line says a failure again only
  // for a new one: neither a read back on a set it has counted nor one read answering while
  // another does not changes it. The Retry asks again each names read that holds no answer under
  // its set, and the line is busy while one of those runs. An act's names read is one of them: it
  // is the line's as the tree's own read is.
  const actReads = actNames.reads;
  const [{ refusals: failure, speaks, stands }] = useLineRefusals([
    [
      { errorUpdateCount: targets.errorUpdateCount, failing: !targetsAnswered, hash: targetsHash },
      ...actReads,
    ],
  ]);
  const retrying =
    (!targetsAnswered && targets.isFetching) ||
    actReads.some((read) => read.failing && read.isFetching);
  const { refetch: refetchTargets } = targets;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            failure,
            retry: () => {
              if (!targetsAnswered) void refetchTargets();
              for (const read of actReads) if (read.failing) void read.refetch();
            },
            retrying,
            speaks,
          }
        : undefined,
    [actReads, failure, refetchTargets, retrying, speaks, stands, targetsAnswered]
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
  const naming = useMemo(
    () =>
      named === undefined
        ? NO_TARGET_NAMING
        : targetNaming({ documents: documents.blocks, issue, targets: named }),
    [documents.blocks, issue, named]
  );
  // The tree is read anew whenever any of its reads answers, and so is each set of references
  // published from it; the store hands readers the set it already holds where a new one holds
  // the same references (`refs/reference-names.tsx`'s `merged`), so such a set draws nothing
  // again.
  const published = useMemo<PublishedReferences>(
    () => ({ ...naming, asked: new Set([...refs, ...cited, ...acts.names.flat()]) }),
    [acts.names, cited, naming, refs]
  );
  usePublishReferenceNames(published);
  const root = useMemo(
    () =>
      named === undefined || named === first
        ? firstTree
        : sharedIssueTree({ ...reads, targets: named }),
    [first, firstTree, named, reads]
  );
  // Whether the tree holds what its view reads: every source read the view sends holds an
  // answer, and every read of what the address names has answered (`IssueTreeView.reads`).
  const sourcesHeld = own.held && !itemsPending;
  const conversationReads = useMemo(
    (): IssueTreeView["reads"] => ({ ...conversation, held: sourcesHeld }),
    [conversation, sourcesHeld]
  );
  const failed = useMemo(
    () =>
      own.failed.length + documents.failed.length === 0
        ? NO_FAILED_READS
        : [...own.failed, ...documents.failed],
    [documents.failed, own.failed]
  );
  return useMemo(
    () => ({
      blocksHeld: documents.held,
      blocksRead: documents.read,
      failed,
      namesFailure,
      namesHeld,
      published,
      root,
      reads: conversationReads,
      readsSettled,
    }),
    [
      conversationReads,
      documents.held,
      documents.read,
      failed,
      namesFailure,
      namesHeld,
      published,
      readsSettled,
      root,
    ]
  );
}
