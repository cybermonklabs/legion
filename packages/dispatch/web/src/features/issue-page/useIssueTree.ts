import {
  hashKey,
  type QueryClient,
  queryOptions,
  replaceEqualDeep,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useSyncExternalStore } from "react";

import { api } from "../../api/client";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import { dispatchOrigins } from "../../api/origins";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueDetails, ReferenceTarget } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import { rememberUpTo } from "../refs/worker-queue";
import {
  type DocumentBlocks,
  IssueTreeBuilder,
  type IssueTreeReads,
  nodeWords,
  type TreeAsk,
  type TreeNode,
  TreeRecall,
} from "./issue-tree";
import { finished, PreparedSnapshot } from "./prepared-snapshot";
import { addAskedReference, citedReferences } from "./row-references";
import { NO_TARGET_NAMING } from "./target-naming";
import { askState } from "./tree-drafts";
import {
  blocksKey,
  blocksUnreadable,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
  SOURCE_LINES,
} from "./tree-read-state";
import { Remembered, RememberedLast, sameFields, sameItems } from "./tree-recall";
import { useLineRefusals } from "./useLineRefusals";

/** The issue's tree, and how far the reads it is built from have got. */
export interface IssueTreeView {
  /** The lines of the source reads that stand failed: the six reads in query order, then each
   *  document's blocks. The names' line is separate (`namesFailure`). */
  readonly failed: readonly FailedRead[];
  /** The conversation answers and whether all six source reads hold an answer. */
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
    readonly messages: IssueTreeReads["messages"];
  };
  /** Every source read, including each document's blocks, has answered with data or failure.
   *  Neither the reader's login nor the names place rows, so neither holds this back. */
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
  /** Whether the names the tree is built from are held: a generation prepared from the batched
   *  names read's answer is drawn (`useIssueTree`). That read is always made: the root's words
   *  write the issue's own key (`issue-tree.ts`'s `assemble`), and a key written bare is an
   *  address the read names (`row-references.ts`'s `citedReferences`). It alone gives a plan
   *  task's and a callout's words, as what it answers for the block's own address, which it is
   *  given (`tree-drafts.ts`'s `addDocumentBlocks`): until its answer is drawn such a node has
   *  none, and a view that reads the nodes' words - a words filter's count, or its line that
   *  nothing holds the words - waits on it. It is true in the very render that draws `root` with
   *  those words and `published` with those names. The one more read is no part of this: it names
   *  only what a block's words cite that the batched read was not given, which is no node's own
   *  address, so it gives no node its words. The last generation stands while a read of a new set
   *  of addresses is out or has failed (`namesFailure`), so the names stay held then; where the
   *  very first read fails none is held, and this is false until it answers. */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched read (`usePublishReferenceNames`), which the view
   *  that draws the tree's rows hands them as well, in the render that draws them
   *  (`PublishedReferenceNames`), so no row reads a reference the page is asking for. It is of the
   *  generation of names `root` is built with. */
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
 *
 * Each node's own addresses are read once (`nodeReferencesOf`): a build keeps every node an answer
 * did not change, so after one answer only the nodes it changed are read again. They are read
 * against the origins whoami named (`dispatchOrigins`), which a dashboard URL is read by.
 */
function treeReferences(
  root: TreeNode,
  asks: readonly TreeAsk[] | undefined,
  _origins: readonly string[]
): string[] {
  const refs = new Set<string>();
  const walk = (node: TreeNode): void => {
    for (const reference of nodeReferencesOf(node)) refs.add(reference);
    for (const child of node.children) walk(child);
  };
  walk(root);
  for (const ask of asks ?? []) {
    if (askState(ask) !== "declined") continue;
    for (const reference of citedReferences(ask.resolution?.reason ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
  }
  return [...refs];
}

/** The addresses `node` itself holds that the batched reference read is asked for
 *  (`treeReferences`), in the order its walk asks for them. */
function nodeReferences(node: TreeNode): readonly string[] {
  const refs = new Set<string>();
  if (node.reference !== undefined) addAskedReference(refs, node.reference);
  for (const chip of [...node.chips, ...node.alsoUnder]) addAskedReference(refs, chip.ref);
  for (const reference of citedReferences(nodeWords(node))) addAskedReference(refs, reference);
  // An answer's text is a whole stored text, where a node's words are a projection of pieces.
  for (const reference of citedReferences(node.answer?.text ?? "", { wholeText: true })) {
    addAskedReference(refs, reference);
  }
  return [...refs];
}

/** Each node's own addresses (`nodeReferences`), by the node, while the origins they were read
 *  against are the ones whoami named. */
let nodeReferencesSlot:
  | {
      readonly origins: readonly string[];
      readonly memo: Remembered<TreeNode, [], readonly string[]>;
    }
  | undefined;

function nodeReferencesOf(node: TreeNode): readonly string[] {
  const origins = dispatchOrigins();
  if (nodeReferencesSlot?.origins !== origins) {
    nodeReferencesSlot = { origins, memo: new Remembered(true, nodeReferences) };
  }
  return nodeReferencesSlot.memo.of(node);
}

/** The computation of one issue's tree that every consumer of it shares (`sharedTree`): the
 *  build of the tree before its names (`unnamed`), the build with the first names read's answer
 *  (`first`) and the one with both names reads' answers where the second adds any (`named`),
 *  what the three keep in common (`recall`), the addresses each tree holds (`references`), the
 *  one value every consumer publishes of the names (`published`) and the tree every consumer
 *  draws (`root`). */
interface SharedTree {
  readonly first: IssueTreeBuilder;
  readonly named: IssueTreeBuilder;
  /** The tree with its names, what the page publishes of them and what the one more read names,
   *  prepared outside the render that took the answers they come from (`prepareNames`). */
  readonly names: PreparedSnapshot<NamesInput, NamesSnapshot>;
  readonly published: RememberedLast<
    [Omit<PublishedReferences, "asked">, readonly string[], readonly string[]],
    PublishedReferences
  >;
  readonly recall: TreeRecall;
  /** The origins input makes an unchanged tree read its addresses again when whoami names new
   *  origins, even though each node's reading gets them from `dispatchOrigins` itself. */
  readonly references: Remembered<
    TreeNode,
    [readonly TreeAsk[] | undefined, readonly string[]],
    string[]
  >;
  /** Each builder assembles nodes of its own, so the tree a consumer draws is the last one drawn
   *  with every part that holds the same taken from it (`replaceEqualDeep`): a names answer that
   *  changes no node leaves the drawn tree the object it was, though another builder built it. */
  readonly root: RememberedLast<[TreeNode], TreeNode>;
  readonly unnamed: IssueTreeBuilder;
}

/** What the tree with its names is prepared from (`prepareNames`): the source reads and the
 *  addresses the unnamed tree holds (`refs`), the set the batched names read was asked for
 *  (`askedFor`) and its answer (`first`), the one more read's answer (`more`), and the origins a
 *  node's words are read against. */
interface NamesInput {
  readonly askedFor: readonly string[];
  readonly first: readonly ReferenceTarget[];
  readonly more: readonly ReferenceTarget[] | undefined;
  readonly origins: readonly string[];
  readonly reads: IssueTreeReads;
  readonly refs: readonly string[];
}

/** One prepared generation of the names, which every consumer of the tree draws whole: the tree
 *  built with them, what the page publishes of them, and what the named tree's words cite that
 *  the batched read was not given (`extra`), which the one more read names. */
interface NamesSnapshot {
  readonly extra: readonly string[];
  readonly published: PublishedReferences;
  readonly root: TreeNode;
}

/** Whether two inputs of the names' preparation hold the very same answers: each consumer passes
 *  the answers its own observers hold, which are the cache's one object for each read, but each
 *  holds its documents' blocks in a list of its own. */
function sameNamesInput(one: NamesInput, other: NamesInput): boolean {
  return (
    one.askedFor === other.askedFor &&
    one.first === other.first &&
    one.more === other.more &&
    one.origins === other.origins &&
    one.refs === other.refs &&
    sameFields(SOURCE_FIELDS, one.reads, other.reads) &&
    sameDocuments(one.reads.documents, other.reads.documents)
  );
}

/** The source reads a tree is built from, each compared by identity, but the documents' blocks. */
const SOURCE_FIELDS = [
  "asks",
  "comments",
  "coverage",
  "decisions",
  "issue",
  "messages",
  "results",
  "viewer",
] as const satisfies readonly (keyof IssueTreeReads)[];

/** Whether two lists of documents' blocks hold the same documents' very same blocks. */
function sameDocuments(
  one: readonly DocumentBlocks[] | undefined,
  other: readonly DocumentBlocks[] | undefined
): boolean {
  if (one === other) return true;
  if (one === undefined || other === undefined || one.length !== other.length) return false;
  return one.every(
    (document, at) =>
      document.artifactId === other[at]?.artifactId && document.blocks === other[at]?.blocks
  );
}

/**
 * The tree with the names `input` holds, in steps the shared tree runs in tasks of their own
 * (`PreparedSnapshot`): the tree with the batched read's names, built in the builder's own steps
 * (`IssueTreeBuilder.steps`); what its words cite that the read was not given (`extra`) and both
 * reads' names together; what the page publishes of them; the tree with both reads' names, built
 * the same way; and that tree kept as the tree drawn last where it holds the same (`root`). Its
 * `extra` is the last published one's (`held`) where it holds the same addresses.
 *
 * A typed block's words come from the batched read's answer, so what they cite is known only once
 * the tree is built with it. An address leaves `extra` only once the batched read is asked for it
 * (`askedFor`), not once the tree holds it some other way (`refs`): while the gate is shut, a
 * comment that cites it brings it into the tree's own set and not into the batched read's, which
 * keeps the set it was given until the gate opens, and an address measured against the tree's set
 * left the one more read with no read asked for it - every read then held an answer, and the line
 * left the page with the focus its Retry held. An address the tree holds some other way comes
 * into `extra` only where it was in it already: the batched read names it once the gate opens,
 * and no second read is asked for it meanwhile.
 *
 * Both answers make the names, the one more read's standing for an address both name that it is
 * asked for now (`extra`), and the batched read's for every other: an answer the one more read
 * gave for an older set, kept while its new set loads or after that read fails, may name an
 * address the batched read has taken over since, whose name it holds from before.
 */
function* prepareNames(
  tree: Omit<SharedTree, "names">,
  input: NamesInput,
  held: NamesSnapshot | undefined
): Generator<undefined, NamesSnapshot, undefined> {
  const firstTree = yield* tree.first.steps({ ...input.reads, targets: input.first });
  yield;
  const asked = new Set(input.askedFor);
  const inTree = new Set(input.refs);
  const before = new Set(held?.extra ?? NO_REFS);
  const cited = tree.references.of(firstTree, undefined, input.origins);
  const found = cited.filter(
    (reference) => !asked.has(reference) && (!inTree.has(reference) || before.has(reference))
  );
  const extra = held !== undefined && sameItems(held.extra, found) ? held.extra : found;
  const added = input.more ?? [];
  const askedMore = new Set(extra);
  const named =
    added.length === 0
      ? input.first
      : [
          ...new Map(
            [
              ...added.filter((target) => !askedMore.has(target.ref)),
              ...input.first,
              ...added.filter((target) => askedMore.has(target.ref)),
            ].map((target) => [target.ref, target])
          ).values(),
        ];
  yield;
  const naming = tree.recall.naming({
    documents: input.reads.documents,
    issue: input.reads.issue,
    targets: named,
  });
  const published = tree.published.of(naming, input.refs, extra);
  yield;
  const built =
    named === input.first ? firstTree : yield* tree.named.steps({ ...input.reads, targets: named });
  yield;
  return { extra, published, root: tree.root.of(built) };
}

/** How many issues' trees a page keeps (`sharedTree`): the issue it draws and the last few it
 *  drew, so going back to one of them builds again only what changed meanwhile. */
const SHARED_TREES_KEPT = 4;

/** Each issue's shared tree by its key, for each query client, the one asked for last at the
 *  end. */
const sharedTrees = new WeakMap<QueryClient, Map<string, SharedTree>>();

/**
 * The computation of issue `key`'s tree its consumers share. The view row, the foot, the body,
 * the contents and each view read the one tree through a `useIssueTree` of their own, each with
 * its own observers of the same reads, so each holds the same answers: the first of them to
 * render after a read answers builds the tree, and every other is handed that tree by the
 * builder, which answers the reads it built last with the tree it built (`IssueTreeBuilder`). It
 * is kept with the query client that holds the reads, so a test's own client shares nothing with
 * another test's.
 */
function sharedTree(client: QueryClient, key: string): SharedTree {
  let trees = sharedTrees.get(client);
  if (trees === undefined) {
    trees = new Map();
    sharedTrees.set(client, trees);
  }
  const held = trees.get(key);
  if (held !== undefined) {
    // Read again, it goes to the end, so the issue read longest ago is the one let go.
    trees.delete(key);
    trees.set(key, held);
    return held;
  }
  const recall = new TreeRecall(true);
  let root: TreeNode | undefined;
  const tree: Omit<SharedTree, "names"> = {
    first: new IssueTreeBuilder(recall),
    named: new IssueTreeBuilder(recall),
    published: new RememberedLast(true, publishedReferences),
    recall,
    references: new Remembered(true, treeReferences),
    root: new RememberedLast(true, (built: TreeNode): TreeNode => {
      root = root === undefined ? built : replaceEqualDeep(root, built);
      return root;
    }),
    unnamed: new IssueTreeBuilder(recall),
  };
  const names: PreparedSnapshot<NamesInput, NamesSnapshot> = new PreparedSnapshot(
    sameNamesInput,
    (input) => prepareNames(tree, input, names.published()?.value)
  );
  const made: SharedTree = { ...tree, names };
  rememberUpTo(trees, SHARED_TREES_KEPT, key, made);
  return made;
}

/** What every consumer of one issue's tree publishes of its names (`SharedTree.published`), so
 *  the names store is handed one value however many consumers publish it. */
function publishedReferences(
  naming: Omit<PublishedReferences, "asked">,
  refs: readonly string[],
  extra: readonly string[]
): PublishedReferences {
  return { ...naming, asked: new Set([...refs, ...extra]) };
}

/** The set of addresses the batched names read is given until the gate first opens: none, and
 *  the same empty set on every render, so the read's options are made once meanwhile. */
const NO_REFS: readonly string[] = [];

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

/**
 * The issue's tree, from the page's reads. This hook is where the reads are; the model
 * (`issue-tree.ts`) is pure and holds none of them, so it is testable without a server and the
 * page makes no request per node.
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
 *
 * Every surface of the page that draws from the tree - the view row, the foot, the body, the
 * contents, Details and each view - calls this hook, and all of them share one computation of it
 * (`sharedTree`): one builder for each of the three trees above, the tree before its names, with
 * the first names read's answer and with both, each of which builds its tree again from what
 * changed since its last build and nothing else (`IssueTreeBuilder`). The tree before its names
 * is built by the first caller that renders after a read answers and handed to every other. An
 * answer of a names read is drawn as one generation - the trees with the names, what they cite
 * and what the page publishes of them - prepared in tasks after the one that told the answer,
 * and drawn by every surface in a task of its own (`SharedTree.names`): TanStack Query tells
 * every observer of an answer in one task, and React draws them all in it, so that task builds
 * no tree. An answer of any other read is drawn in the render that tells it, with the names of
 * the generation drawn last. No surface builds a tree of its own, and no answer has the whole
 * tree built again.
 */
export function useIssueTree(issue: IssueDetails): IssueTreeView {
  const key = issue.key;
  const shared = sharedTree(useQueryClient(), key);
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
  // One observer group owns both the model's answers and their compact read state. `combine`
  // shares each projection separately, so failure changes never replace the model's inputs.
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
      return {
        data: {
          asks: asks.data,
          comments: comments.data,
          coverage: coverage.data,
          decisions: decisions.data,
          messages: messages.data,
          results: results.data,
        },
        failed: failedLines([
          [coverage, SOURCE_LINES.coverage],
          [decisions, SOURCE_LINES.decisions],
          [results, SOURCE_LINES.results],
          [asks, SOURCE_LINES.asks],
          [comments, SOURCE_LINES.comments],
          [messages, SOURCE_LINES.messages],
        ]),
        held: answers.every((answer) => answer.data !== undefined),
        pending: answers.some((answer) => answer.isPending),
      };
    },
    queries: [
      { ...issueCoverageQuery(key), ...EVENT_FRESH },
      { ...issueDecisionsQuery(key, true), ...EVENT_FRESH },
      { ...issueResultsQuery(key), ...EVENT_FRESH },
      { ...issueAsksQuery(key), ...EVENT_FRESH },
      // The keys the margin, history and focused row's facts read too.
      { ...issueCommentsQuery(key), ...EVENT_FRESH },
      { ...issueMessagesQuery(key), ...EVENT_FRESH },
    ],
  });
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
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  // One value, so the model is given the reads and nothing else.
  const reads = useMemo<IssueTreeReads>(
    () => ({
      ...own.data,
      documents: documents.blocks,
      issue,
      viewer,
    }),
    [documents.blocks, issue, own.data, viewer]
  );
  const unnamed = useMemo(() => shared.unnamed.tree(reads), [reads, shared]);
  // A node's words are read against the origins whoami named, a dashboard URL of any of which is
  // an address (`treeReferences`).
  const origins = dispatchOrigins();
  const refs = useMemo(
    () => shared.references.of(unnamed, own.data.asks, origins),
    [origins, own.data.asks, shared, unnamed]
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
  const readsSettled = !own.pending && !documents.pending;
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
  // focus its Retry holds (`useLineRefusals`). Until the gate first opens the set is none.
  const askedFor = useLastAnswer(treeRead ? refs : undefined) ?? NO_REFS;
  const targetsQuery = useMemo(() => referenceTargetsQuery(askedFor), [askedFor]);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = targets.data !== undefined;
  const firstAnsweredSet = useLastAnswered(askedFor, targetsAnswered);
  const firstHeld = useQuery({
    ...referenceTargetsQuery(firstAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const firstAnswer = targets.data ?? firstHeld.data;
  const first = useMemo(
    () => (firstAnswer === undefined ? undefined : (firstAnswer.targets ?? [])),
    [firstAnswer]
  );
  // Every consumer draws one prepared generation of the names, the tree built with them among it
  // (`SharedTree.names`): an answer of a names read is prepared in tasks after the one that tells
  // it, so the render it causes draws the generation drawn before. Until the first generation is
  // published, the tree draws with no names, as before the names answer. An answer of a source
  // read is drawn in the render that tells it, built with that generation's names, so the rows it
  // brings are drawn in the commit that takes away the line of the read that failed before it.
  const prepared = useSyncExternalStore(shared.names.subscribe, shared.names.published);
  const drawn = useMemo((): NamesSnapshot | undefined => {
    if (prepared === undefined) return undefined;
    const now: NamesInput = { ...prepared.input, origins, reads, refs };
    return sameNamesInput(prepared.input, now)
      ? prepared.value
      : finished(prepareNames(shared, now, prepared.value));
  }, [origins, prepared, reads, refs, shared]);
  // What the named tree's words cite that the batched read was not given (`prepareNames`): an
  // empty set is no request; the names already in hand stand while a new non-empty set loads
  // and after its read fails, and the line stays while a read under a new set is out, as above
  // (`useLineRefusals`).
  const extra = drawn?.extra ?? NO_REFS;
  const moreQuery = useMemo(() => referenceTargetsQuery(extra), [extra]);
  const moreHash = useMemo(() => hashKey(moreQuery.queryKey), [moreQuery]);
  const more = useQuery({ ...moreQuery, ...EVENT_FRESH });
  // Where nothing is left for the second read to name, the answer it gave before is dropped, as
  // the set it answered last becomes none, which holds no answer: its query is disabled and
  // never answers again, so that answer would have the page publish for good a name for an
  // address no read asks for any more. A link beside the tree draws a published name in place
  // of the one it reads of its own, and the feed refreshes a names read only for an address its
  // key holds (`referenceNameTargets`), so no event would ever move that name.
  const moreAnswered = extra.length === 0 || more.data !== undefined;
  const moreAnsweredSet = useLastAnswered(extra, moreAnswered);
  const moreHeld = useQuery({
    ...referenceTargetsQuery(moreAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const moreTargets = (more.data ?? moreHeld.data)?.targets;
  const namesInput = useMemo(
    (): NamesInput | undefined =>
      first === undefined
        ? undefined
        : { askedFor, first, more: moreTargets, origins, reads, refs },
    [askedFor, first, moreTargets, origins, reads, refs]
  );
  useEffect(() => {
    if (namesInput !== undefined) shared.names.request(namesInput);
  }, [namesInput, shared]);
  // Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): a generation
  // prepared from the first read's answer is drawn. That read is always made, since the root's
  // words cite the issue's own key. The one more read is no part of it: it names only what a
  // block's words cite, and gives no node its words.
  const namesHeld = drawn !== undefined;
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
  //
  // Before the first generation, the page publishes no names and every reference it asks for.
  const published = useMemo(
    () => drawn?.published ?? shared.published.of(NO_TARGET_NAMING, refs, NO_REFS),
    [drawn, refs, shared]
  );
  usePublishReferenceNames(published);
  const root = useMemo(() => drawn?.root ?? shared.root.of(unnamed), [drawn, shared, unnamed]);
  const conversation = useMemo(
    (): IssueTreeView["reads"] => ({
      asks: own.data.asks,
      comments: own.data.comments,
      held: own.held,
      messages: own.data.messages,
    }),
    [own.data.asks, own.data.comments, own.data.messages, own.held]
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
      reads: conversation,
      readsSettled,
    }),
    [
      conversation,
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
