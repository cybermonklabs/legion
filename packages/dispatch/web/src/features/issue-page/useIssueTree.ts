import {
  hashKey,
  type QueryClient,
  type QueryKey,
  queryOptions,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useLocation } from "react-router-dom";

import { api } from "../../api/client";
import { primarySpec } from "../../api/issue-cache";
import {
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
  TREE_FILTERS,
  type TreeFilter,
  whoAmIQuery,
} from "../../api/queries";
import type { DisplayTree, IssueDetails } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { parseIssuePath } from "../refs/routes";
import {
  askForTask,
  holdRowsToCome,
  SLICE_LIMIT_MS,
  SLICE_MS,
  type TaskPriority,
} from "./drawn-in-slices";
import { issueAddress } from "./issue-address";
import {
  buildIssueTree,
  type IssueTreeReads,
  issueRoot,
  type OutlinePlan,
  outlinePlan,
  type TreeAsk,
  type TreeNode,
  type TreeViews,
  targetNaming,
} from "./issue-tree";
import {
  FIRST_SCREEN_PUBLICATION,
  type FirstScreenBuild,
  type FirstScreenOutline,
  firstScreenBuild,
  firstScreenRows,
  referenceWalk,
} from "./outline-first-screen";
import { isFilter } from "./presets";
import { decisionsOnUnreadPages, declinedAsks } from "./tree-drafts";
import { holdsPlanTask } from "./tree-read/tree-nodes";
import { type TreeAnswer, type TreeRead, useTreeRead, viewQuery } from "./tree-read/tree-read";
import { useLineRefusals } from "./useLineRefusals";
import { useViewPress } from "./view-press";

/** The issue's tree, and how far the tree read it is built from has got (`TreeRead`): `root` is
 *  built from what that read holds, and keeps standing on it through a refetch that fails. */
export interface IssueTreeView
  extends Pick<TreeRead, "blocksHeld" | "blocksOf" | "blocksRead" | "failed" | "pending"> {
  /** The outline still needs a build from its latest non-name inputs. */
  readonly building: boolean;
  /** The tree the Decisions view draws, with the names `root` holds, which add no node to it: every
   *  decision of the decisions read drafted at once, those the outline leaves to a page not read
   *  yet among them (`buildIssueTree`'s `draftsUnreadDecisions`), and the outline's own tree
   *  (`root`) wherever no decision can stand on such a page (`builtTree`). It is the tree
   *  the names are asked for from (`useIssueTree`), so every caller is handed it built once, and
   *  the view row counts the Decisions view's entries from it on every route without a read or a
   *  tree of its own (`slots/view-row.tsx`).
   *  It is built and published with `root`, from the same reads, in the build's tasks
   *  (`useBuiltTree`). */
  readonly decisionsRoot: TreeNode;
  /** The first screen's prefix of the outline's tree while the rest of it is still being built
   *  (`outline-first-screen.ts`, this part's load cut 4): during the load, on
   *  Conversation or on Graph's own read, at an address that names no node, item, comment or
   *  zoom, while no whole tree of these reads is held. The outline's body alone draws it
   *  (`slots/body.tsx`, through `OutlineReads.firstScreen`); every other reader reads `root`,
   *  `pending` and `building` as before, and `root` holds no prefix, so nothing decided on the
   *  whole tree - an absence, a fallback, a landing - is decided on it. The page's first focus
   *  lands on its rows, which hold the row it lands on (`IssueTree`'s `firstScreenSettled`).
   *  Undefined once the whole tree is published, and wherever there is no prefix. */
  readonly firstScreen?: TreeNode;
  /** The answer for the view opened by the address is held, but its rows are not built yet. */
  readonly openingViewPending: boolean;
  /** The names line's state while the names stand failed (`useLineRefusals`), and none while
   *  they do not: what a view reads to draw the page's line that the names failed. The names
   *  are the batched names read's (`useIssueTree`); they stand failed from a failure of that read
   *  while it holds no answer under its set of addresses until it holds one under its set. The
   *  names in hand still stand meanwhile - the tree and what the page publishes are built from
   *  the last answer the read gave - so a view keeps every row's words and every chip's name
   *  beside that line. A first read that fails holds none; a read under a new set of addresses
   *  that fails stands failed while the tree keeps the last names. The line stays while a read
   *  that failed runs again; while another read the tree is built from runs again after it
   *  failed, which holds the names read back - it keeps the set it was last given meanwhile
   *  (`useIssueTree`); and while the names read is out under a new set of addresses - that other
   *  read answered with words that cite an address the tree did not hold, say. It says a failure
   *  again only for a new one (`NamesFailure.failure`). A refresh that fails over an answer the
   *  read holds counts nothing (`standsFailed`). */
  readonly namesFailure: NamesFailure | undefined;
  /** Whether the names the tree is built from are held: the batched names read has answered
   *  (`useIssueTree`). That read is always made: the root's words write the issue's own key
   *  (`issue-tree.ts`'s `assemble`), and a key written bare is an address the read names
   *  (`row-references.ts`'s `citedReferences`). It names what a chip points at and what a node's
   *  words cite, which a view that reads the names waits on; it gives no node its words, which
   *  the tree read holds. Its last answer stands while its read of a new set of addresses is out
   *  or has failed (`namesFailure`), so the names stay held then; where its very first read fails
   *  it holds none, and this is false until it answers. */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched read (`usePublishReferenceNames`), which the view
   *  that draws the tree's rows hands them as well, in the render that draws them
   *  (`PublishedReferenceNames`), so no row reads a reference the page is asking for. */
  readonly published: PublishedReferences;
  readonly root: TreeNode;
  /** Whether this caller is a standalone slot that builds its tree in the commit that receives a
   *  read (`useBuiltTree`'s `layoutBuilds`): from its mount on an already-cached tree answer, or
   *  from the commit that draws the first tree a task built for it. */
  readonly warm: boolean;
}

/** The names line's state while the tree's names stand failed (`IssueTreeView.namesFailure`). */
export interface NamesFailure {
  /** How many failures of the names read the line has counted while the tree's slot lives, each
   *  once under its set of addresses (`useLineRefusals`): one for each of its failures while it
   *  holds no answer under its set, as TanStack Query's `errorUpdateCount` rises under that set.
   *  The read back on a set the line has counted adds only a failure new to that set, so the
   *  count changes only with a new failure, and the line draws its alert again only then. It is
   *  not the read's own `errorUpdateCount`. */
  readonly failure: number;
  /** Asks the names read again (its own `refetch`), and no other read. */
  readonly retry: () => void;
  /** Whether the names read runs, again or under a new set of addresses (TanStack Query's
   *  `isFetching`). */
  readonly retrying: boolean;
  /** Whether the line speaks: not where it stands again for a failure it already said. */
  readonly speaks: boolean;
}

/**
 * Every `dispatch://` address the tree holds a chip or a citation of: each chip's, so a chip can
 * name its target, and each one a node's words or its answer cite, so a row links what its words
 * name from this read and makes none per mention (`row-references.ts`). This is what the batched
 * reference read is given, which is why the page draws every chip and every link in one request
 * rather than one per node (R21). No node's own address is given for the node itself: the tree
 * read holds every node's words, its stored source among them, so a node's address is given only
 * where a chip names that node or a text cites it. It is here, beside the reads it is the key
 * of, and not beside the model, which makes no read; what a text cites is read by
 * `citedReferences` (`row-references.ts`), over the one reader of a text's citations
 * (`text-references.ts`).
 *
 * Beside an issue's whole spec goes the issue's own address. A link titles the spec by the
 * issue's title (`issueOrDocumentTitle`), which the read answers only under that address, so
 * without it a plain line the page feeds would name another issue's spec by the page's word for
 * a document, where a link and a line's own read name it by that title (`tree-drafts.ts`'s
 * `treeContext`).
 *
 * The note a person wrote as they declined an ask is drawn under the ask's row in the Decisions
 * view (`DecisionsRow.tsx`'s `Declined`) from the asks read, not from a node, so what each note
 * cites (`asks`) is asked for here too. An ask is declined by the tree's own rule (`declinedAsks`,
 * over `askState`): the server stores a decline as a `resolved` ask whose resolution is of kind
 * `declined`.
 */
function treeReferences(root: TreeNode, asks: readonly TreeAsk[] = []): string[] {
  const walk = referenceWalk();
  walk.tree(root);
  return walk.refs(declinedAsks(asks));
}

/** What the page publishes of the batched name read until it answers: no target read, and the
 *  same empty value on every render, so no surface beside the tree draws again for a read that
 *  names nothing. */
const NO_TARGET_NAMING: Omit<PublishedReferences, "asked"> = {
  ambiguous: new Set(),
  deleted: new Map(),
  edited: new Set(),
  gone: new Set(),
  readings: new Map(),
  unnamed: new Set(),
};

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

/** The issue's messages as the tree reads them (`listIssueMessages`), under the key the feed's
 *  rules refresh (`["issue-messages", key]`); a view of the same read takes its key from here. */
export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
  });

/** The reads a tree is built from (`IssueTreeReads`) beside the tree read's answer, each compared
 *  by identity; the answer is not among them, since `builtTrees` holds the trees built from it
 *  keyed by it. Every other member is named here, so a member added to `IssueTreeReads` does not
 *  compile until it is named. */
const TREE_INPUTS: Readonly<Record<Exclude<keyof IssueTreeReads, "tree">, true>> = {
  asks: true,
  coverage: true,
  decisions: true,
  holdsPlanTask: true,
  issue: true,
  messages: true,
  results: true,
  targets: true,
  viewer: true,
};

/** The members `TREE_INPUTS` names, which `builtTree` compares. */
const TREE_INPUT_NAMES = Object.keys(TREE_INPUTS) as (keyof typeof TREE_INPUTS)[];

/** How many trees are kept for one answer of the tree read: the tree before the names answer and
 *  the tree with them, each as the outline drafts its decisions and, while a decision can stand
 *  on a page not read yet, as the Decisions view does (`buildIssueTree`'s
 *  `draftsUnreadDecisions`), and two more of each kind for intermediate reads (`holdTree`). */
const TREES_PER_ANSWER = 4;

/** The trees built for each answer of the tree read, newest last, each with its reads and
 *  whether it drafts every decision at once. */
const builtTrees = new WeakMap<
  TreeAnswer,
  readonly { readonly drafted: boolean; readonly reads: IssueTreeReads; readonly root: TreeNode }[]
>();

// Target names change how links draw, not which addresses the tree cites.
const outlineReferences = new WeakMap<TreeNode, readonly string[]>();

/** The addresses the tree of `reads` cites, as the name walk noted them for a tree of the same
 *  reads but the names (`noteOutlineReferences`): the Decisions view's tree's where
 *  `draftsUnreadDecisions` is set (`builtTree`). */
function cachedOutlineReferences(
  reads: IssueTreeReads,
  draftsUnreadDecisions = false
): readonly string[] | undefined {
  const answer = reads.tree;
  if (answer === undefined) return undefined;
  const drafted = draftsUnreadDecisions && decisionsOnUnreadPages(answer);
  for (const one of builtTrees.get(answer) ?? []) {
    if (
      one.drafted === drafted &&
      TREE_INPUT_NAMES.every((key) => key === "targets" || one.reads[key] === reads[key])
    ) {
      const refs = outlineReferences.get(one.root);
      if (refs !== undefined) return refs;
    }
  }
  return undefined;
}

/** Builds the tree of `reads` (`builtTree`) and notes the addresses it cites where a tree built
 *  from the same reads but the names has noted them already. Answers whether they are noted: where
 *  they are not, the name walk is still to run (`noteOutlineReferences`). `plan` is the plan of
 *  these reads the first-screen build made, where it made one (`buildIssueTree`). */
function buildOutline(
  reads: IssueTreeReads,
  draftsUnreadDecisions = false,
  plan?: OutlinePlan
): boolean {
  const known = cachedOutlineReferences(reads, draftsUnreadDecisions);
  const root = builtTree(reads, draftsUnreadDecisions, plan);
  if (known !== undefined) outlineReferences.set(root, known);
  return known !== undefined;
}

/** Notes the addresses the tree of `reads` cites (`treeReferences`), which the batched names read
 *  is given: the name walk, which the page runs in a task of its own after the tree's build. */
function noteOutlineReferences(reads: IssueTreeReads, draftsUnreadDecisions = false): void {
  const root = builtTree(reads, draftsUnreadDecisions);
  if (!outlineReferences.has(root)) outlineReferences.set(root, treeReferences(root, reads.asks));
}

/** The tree of `reads` and the addresses it cites, at once (`buildOutline`), and so the Decisions
 *  view's tree of them, which is the same tree where no decision can stand on a page not read yet
 *  (`builtTree`). */
function prepareOutline(reads: IssueTreeReads): void {
  for (const drafted of [false, true]) {
    if (!buildOutline(reads, drafted)) noteOutlineReferences(reads, drafted);
  }
}

/**
 * The build of the Decisions view's tree of `reads` (`builtTree`'s `draftsUnreadDecisions`) in
 * steps, as the rest of a first screen's tree is built (`FirstScreenBuild.next`): its plan
 * (`outlinePlan`) first, then one subtree under the issue a step, then, where no tree of the same
 * reads but the names has noted what it cites, one subtree's walk a step (`referenceWalk`). Each
 * step answers whether a step is left; the last holds the tree with what it cites
 * (`walkedTree`). Undefined where there is nothing to build: no decision can stand on a page not
 * read yet (`decisionsOnUnreadPages`), so the tree is the outline's own, or it is held already.
 */
function decisionsTreeSteps(reads: IssueTreeReads): (() => boolean) | undefined {
  const answer = reads.tree;
  if (
    answer === undefined ||
    !decisionsOnUnreadPages(answer) ||
    walkedTree(reads, true) !== undefined
  ) {
    return undefined;
  }
  const known = cachedOutlineReferences(reads, true);
  const walk = referenceWalk();
  let plan: OutlinePlan | undefined;
  let built = 0;
  let walked = 0;
  return () => {
    if (plan === undefined) {
      plan = outlinePlan(reads, answer, true);
      if (known === undefined) walk.node(plan.rootOf([]));
      return true;
    }
    const made = plan;
    if (built < made.size) {
      made.subtree(built);
      built += 1;
      return true;
    }
    if (known === undefined && walked < made.size) {
      walk.tree(made.subtree(walked));
      walked += 1;
      return true;
    }
    let root = cachedBuiltTree(reads, true);
    if (root === undefined) {
      root = made.rootOf(Array.from({ length: made.size }, (_unused, at) => made.subtree(at)));
      holdTree(answer, reads, root, true);
    }
    if (!outlineReferences.has(root)) {
      outlineReferences.set(root, known ?? walk.refs(declinedAsks(reads.asks)));
    }
    return false;
  };
}

/** Construction listens to the same cache keys as the hook's observers. */
function treeInputKeys(key: string, outline: QueryKey) {
  return {
    asks: issueAskThreadsQuery(key).queryKey,
    coverage: issueCoverageQuery(key).queryKey,
    decisions: issueDecisionsQuery(key, true).queryKey,
    messages: issueMessagesQuery(key).queryKey,
    plan: viewQuery(key, "plan").queryKey,
    results: issueResultsQuery(key).queryKey,
    tree: outline,
    who: whoAmIQuery().queryKey,
  };
}
/** The empty tree of an issue while its tree read holds no answer, built once per issue object so
 *  renders before that answer build nothing anew. */
const emptyTrees = new WeakMap<IssueDetails, TreeNode>();

/** The empty tree of `issue`, built once per issue object (`emptyTrees`). */
function emptyTree(issue: IssueDetails): TreeNode {
  let root = emptyTrees.get(issue);
  if (root === undefined) {
    root = issueRoot(issue, []);
    emptyTrees.set(issue, root);
  }
  return root;
}

/** The tree already built for `reads`, the Decisions view's where `draftsUnreadDecisions` is set
 *  (`builtTree`), or undefined where no task has built it yet. Never calls `buildIssueTree`. */
function cachedBuiltTree(
  reads: IssueTreeReads,
  draftsUnreadDecisions = false
): TreeNode | undefined {
  const answer = reads.tree;
  if (answer === undefined) return emptyTree(reads.issue);
  const drafted = draftsUnreadDecisions && decisionsOnUnreadPages(answer);
  return builtTrees
    .get(answer)
    ?.find(
      (one) =>
        one.drafted === drafted &&
        TREE_INPUT_NAMES.every((input) => one.reads[input] === reads[input])
    )?.root;
}

/** The tree built for `reads` once the name walk has noted what it cites
 *  (`noteOutlineReferences`): the tree a reader may be handed. Undefined between the build and
 *  the walk, so a render that comes between them - another read's, the owner's publication to
 *  the rest of the page - hands out no tree whose names read is not yet asked. */
function walkedTree(reads: IssueTreeReads, draftsUnreadDecisions = false): TreeNode | undefined {
  const root = cachedBuiltTree(reads, draftsUnreadDecisions);
  return reads.tree === undefined || (root !== undefined && outlineReferences.has(root))
    ? root
    : undefined;
}

/** The outline's tree of `reads` where it and the Decisions view's tree of them are both built and
 *  walked (`walkedTree`): the trees a reader is handed, which are published together, so no
 *  reader is handed the one built from other reads than the other, and the names read is asked
 *  once, for every address the Decisions view's tree cites. */
function readyTree(reads: IssueTreeReads): TreeNode | undefined {
  return walkedTree(reads, true) === undefined ? undefined : walkedTree(reads);
}

/**
 * `buildIssueTree` of `reads`, built once for one set of reads: a tree already built from the
 * same answer of the tree read and the same other reads, each the same object, is that tree.
 * Every read keeps its answer's object until it answers anew, so a slot the stage mounts again
 * on the same reads - the outline drawn again as a view is pressed off - builds nothing, and a
 * read that changed builds a tree of its own. The trees are held by the answer, so they go with
 * it. `draftsUnreadDecisions` drafts every decision at once (`buildIssueTree`); where no
 * decision can stand on a page not read yet (`decisionsOnUnreadPages`) that tree is the
 * outline's own, so it is the one tree built. A tree is built from `plan` where one is given
 * (`buildIssueTree`).
 */
function builtTree(
  reads: IssueTreeReads,
  draftsUnreadDecisions = false,
  plan?: OutlinePlan
): TreeNode {
  const answer = reads.tree;
  if (answer === undefined) return emptyTree(reads.issue);
  const drafted = draftsUnreadDecisions && decisionsOnUnreadPages(answer);
  const found = cachedBuiltTree(reads, drafted);
  if (found !== undefined) return found;
  const root = buildIssueTree(reads, drafted, plan);
  holdTree(answer, reads, root, drafted);
  return root;
}

/** Holds `root` as the tree built for `reads`, of the tree read's answer `answer`, the Decisions
 *  view's where `drafted` is set (`builtTrees`): the oldest tree of the same kind goes once
 *  `TREES_PER_ANSWER` of that kind are held. */
function holdTree(
  answer: TreeAnswer,
  reads: IssueTreeReads,
  root: TreeNode,
  drafted = false
): void {
  const held = builtTrees.get(answer) ?? [];
  const same = held.filter((one) => one.drafted === drafted);
  const gone = new Set(same.slice(0, Math.max(0, same.length + 1 - TREES_PER_ANSWER)));
  builtTrees.set(answer, [...held.filter((one) => !gone.has(one)), { drafted, reads, root }]);
}

/** The first screens' builds of each answer of the tree read, each with the reads it is built
 *  from (`outline-first-screen.ts`): a build called off - a press on Graph, which reads another
 *  answer - is taken up where it stood by the next for the same reads, its placement pass and
 *  the subtrees it built held, as a press back to Conversation takes it up. */
const firstScreens = new WeakMap<
  TreeAnswer,
  readonly { readonly build: FirstScreenBuild; readonly reads: IssueTreeReads }[]
>();

/** Whether `one` and `other` are the same reads: the same answer of the tree read and the same
 *  other reads, each the same object (`cachedBuiltTree`). */
function sameReads(one: IssueTreeReads, other: IssueTreeReads): boolean {
  return one.tree === other.tree && TREE_INPUT_NAMES.every((input) => one[input] === other[input]);
}

/** Whether `one` and `other` are the same reads but the names (`targets`), which change how a
 *  tree's links draw and not which addresses it cites (`cachedOutlineReferences`). */
function sameReadsButNames(one: IssueTreeReads, other: IssueTreeReads): boolean {
  return (
    one.tree === other.tree &&
    TREE_INPUT_NAMES.every((input) => input === "targets" || one[input] === other[input])
  );
}

/** The first screen's build of `reads` begun already, where one is (`firstScreens`). */
function heldFirstScreen(reads: IssueTreeReads): FirstScreenBuild | undefined {
  if (reads.tree === undefined) return undefined;
  return firstScreens.get(reads.tree)?.find((one) => sameReads(one.reads, reads))?.build;
}

/**
 * The first screen's build of `reads` drawn as `outline` (`firstScreenBuild`): the one begun
 * already where there is one, and else a new one, whose prefix is built and walked here - the
 * prefix's first task, which replaces the build's task (the design's Task A). Where it finds no
 * prefix, it answers the plan it made (`outlinePlan`), which the whole tree is built from
 * (`buildOutline`).
 */
function startFirstScreen(
  reads: IssueTreeReads,
  answer: TreeAnswer,
  outline: FirstScreenOutline
): FirstScreenBuild | OutlinePlan {
  const held = heldFirstScreen(reads);
  if (held !== undefined) return held;
  const plan = outlinePlan(reads, answer);
  const build = firstScreenBuild(reads, plan, outline, firstScreenRows());
  if (build === undefined) return plan;
  firstScreens.set(answer, [
    ...(firstScreens.get(answer) ?? []).slice(1 - TREES_PER_ANSWER),
    { build, reads },
  ]);
  prefixBuilds.set(build.root, build);
  return build;
}

/** Each first screen's build, by its prefix (`IssueTreeView.firstScreen`). */
const prefixBuilds = new WeakMap<TreeNode, FirstScreenBuild>();

/** What the tree's owner reads, while the prefix `firstScreen` stands, the words of the node a
 *  chip of it names by: the placement pass's index of the whole answer
 *  (`FirstScreenBuild.readingOf`), so a chip naming a block outside the prefix holds its place
 *  with that block's line from the first drawing (`held-chip-lines.tsx`). Undefined for a tree
 *  that is no first screen's prefix. */
export function firstScreenReadings(
  firstScreen: TreeNode
): ((reference: string) => DisplayTree | undefined) | undefined {
  return prefixBuilds.get(firstScreen)?.readingOf;
}

/** The reads a build task builds from (`useBuiltTree`): the latest the cache holds, with the
 *  names the hook last drew, where it drew any; undefined while the tree read holds no answer.
 *  Reading the cache also works when React has not committed an update. */
function latestOf(rendered: IssueTreeReads, latest: IssueTreeReads): IssueTreeReads | undefined {
  if (latest.tree === undefined) return undefined;
  return rendered.targets === undefined ? latest : { ...latest, targets: rendered.targets };
}

/** What the tree's owner asks of its build (`useBuiltTree`): the outline the stage draws where
 *  its first screen's prefix may be built first (`outline-first-screen.ts`), and the priority
 *  the rest of the tree is built at after it, read as each chunk is asked for - the
 *  background's, but while a filter's view, which draws from the whole tree, is on the stage or a
 *  press waits to draw it, at once after input and paint (`user-visible`). `view` is that view's
 *  answer where the page holds it, read as the rest's last slice ends: the view's own tree is
 *  built from it in slices of its own then, so the whole tree's publication builds none for it.
 *  `prepare` is what the page's readers derive from the whole tree, worked out in the last slice
 *  before its publication (`PrepareWholeTree`), where the page's owner hands it in. */
interface FirstScreenAsk {
  readonly outline: FirstScreenOutline | undefined;
  readonly prepare: PrepareWholeTree | undefined;
  readonly priority: () => TaskPriority;
  readonly view: () => TreeAnswer | undefined;
}

/** What the page's readers derive from a first screen's whole tree, each part a step of the last
 *  slice before its publication (`wholeSteps`), so the publication's render reads it and works
 *  none of it out: of the whole tree `root`, the Decisions view's tree `decisions` of the same
 *  reads (`root` itself where no decision stands on a page not read yet), the outline the tree is
 *  drawn as and the spec's slug. The page's tree owner hands it in (`issue-tree-owner.tsx`). */
export type PrepareWholeTree = (whole: {
  readonly decisions: TreeNode;
  readonly outline: FirstScreenOutline;
  readonly root: TreeNode;
  readonly specSlug: string;
}) => readonly (() => void)[];

/** The whole tree's addresses, handed to the page before the tree is published (`wholeSteps`),
 *  with the reads that tree is built from. */
interface WholeAsked {
  readonly reads: IssueTreeReads;
  readonly refs: readonly string[];
}

/**
 * The last slice of a first screen's build, before the whole tree's publication, in steps that
 * each answer whether one is left: first the whole tree's addresses (`WholeAsked`) handed to the
 * page in a commit of their own (`askWhole`), the addresses the tree of `target` will cite once
 * held - the Decisions view's tree's, which its own build walked, where it is a second tree, else
 * the whole tree's walk - so the names read is asked for and the names store takes them in this
 * slice, and the publication's commit changes no address the page asks for; then what the page's
 * readers derive from the whole tree drawn as the build's outline (`prepare`), a part a step.
 */
function wholeSteps(
  target: IssueTreeReads,
  built: FirstScreenBuild,
  askWhole: (asked: WholeAsked) => void,
  prepare: PrepareWholeTree | undefined
): () => boolean {
  const steps: (() => void)[] = [
    () => {
      const refs = cachedOutlineReferences(target, true) ?? built.whole().refs;
      flushSync(() => askWhole({ reads: target, refs }));
      const answer = target.tree;
      const decisions =
        answer !== undefined && decisionsOnUnreadPages(answer)
          ? cachedBuiltTree(target, true)
          : undefined;
      const root = built.whole().root;
      steps.push(
        ...(prepare?.({
          decisions: decisions ?? root,
          outline: built.outline,
          root,
          specSlug: primarySpec(target.issue)?.slug ?? "",
        }) ?? [])
      );
    },
  ];
  let at = 0;
  return () => {
    steps[at]?.();
    at += 1;
    return at < steps.length;
  };
}

/** Build from the latest cache inputs in a task of its own, walk the built tree for the addresses
 *  it cites in the next (`noteOutlineReferences`), and publish in a third, so React draws without
 *  sharing a task with the build or the walk, and no one task holds both. A cache hit draws
 *  without waiting, including when the reader returns to Conversation. While replacing the tree,
 *  keep the last result for this outline.
 *
 *  Where the owner asks for the outline's first screen (`ask`, the outline's first-screen build of
 *  `outline-first-screen.ts`) and no whole tree of these keys is held, the build's task builds and
 *  walks only the first screen's prefix (`startFirstScreen`), the next publishes it
 *  (`firstScreen`), and the rest of the tree is built and walked after it in slices, each ending
 *  once `SLICE_MS` is spent and starting no step that would pass `SLICE_LIMIT_MS`, at the priority
 *  `ask` names as each is asked for. Where `ask` then names a filter's view whose answer is held,
 *  that view's own tree (`viewTreeReads`) is built in slices of its own after the last slice, at
 *  the same priority, so the whole tree's publication draws the view from a tree built already;
 *  the whole tree is published last in a task of its own, which the page measures
 *  (`FIRST_SCREEN_PUBLICATION`), after a last slice of its own (`wholeSteps`): the whole tree's
 *  addresses handed to the page (`askWhole`), so the names read is asked for and the names store
 *  takes them there, and what the page's readers derive from the whole tree (`ask`'s `prepare`),
 *  so the publication's task holds the publication's commit alone. While the prefix stands,
 *  the load's end waits for the rows still to come (`holdRowsToCome`). A read that changes what
 *  the tree is built from calls the slices off, and the build starts again from the prefix's
 *  task; the keys changing - a press on Graph, which reads Graph's answer - calls them off too,
 *  and the build begun stays held, to be taken up where it stood (`firstScreens`).
 *
 *  Where the Decisions view's tree is a second tree (`decisionsOnUnreadPages`), it is built after
 *  the outline's - after its walk, or after the rest's slices and the view's own tree - in slices
 *  as the rest is (`decisionsTreeSteps`), never in the prefix's task, and the two are published
 *  together (`readyTree`), so the names read is asked once for both.
 *
 *  A standalone slot (`standalone`, no tree owner above it) builds in its layout effect instead,
 *  in the commit that receives a read: from its mount where it mounted on an answer already held
 *  (`prepareWarm`), and else from the commit that draws the first tree a task built for it
 *  (`layoutBuilds`). So a read that answers after its first drawing draws in the act that brought
 *  it, as the base drew it, and no tree of it lands a task after that act. */
function useBuiltTree(
  reads: IssueTreeReads,
  fallback: TreeNode,
  client: QueryClient,
  keys: ReadonlySet<string>,
  latestReads: () => IssueTreeReads,
  prepareWarm: boolean,
  standalone: boolean,
  ask: RefObject<FirstScreenAsk>,
  askWhole: (asked: WholeAsked) => void
): {
  readonly asked: readonly string[] | undefined;
  readonly building: boolean;
  readonly decisionsRoot: TreeNode;
  readonly firstScreen: TreeNode | undefined;
  readonly layoutBuilds: boolean;
  readonly root: TreeNode;
  readonly source: TreeAnswer | undefined;
} {
  const [, setPublished] = useState(0);
  const renderedReads = useRef(reads);
  renderedReads.current = reads;
  const last = useRef<{
    readonly decisionsRoot: TreeNode;
    readonly keys: ReadonlySet<string>;
    readonly root: TreeNode;
    readonly source: TreeAnswer | undefined;
  }>(undefined);
  const cached = readyTree(reads);
  const renderedCached = useRef<TreeNode | undefined>(undefined);
  renderedCached.current = cached;
  if (cached !== undefined) {
    last.current = {
      decisionsRoot: walkedTree(reads, true) ?? cached,
      keys,
      root: cached,
      source: reads.tree,
    };
  }
  const held = last.current?.keys === keys ? last.current : undefined;
  // The first screen's prefix is built only while no whole tree of these keys is held, but the
  // empty tree of a read that has not answered (`emptyTree`): during the load, and on the first
  // drawing of another outline's read.
  const wholeHeld = held?.source !== undefined;
  const firstScreenOf = useRef<FirstScreenOutline | undefined>(undefined);
  firstScreenOf.current = wholeHeld ? undefined : ask.current.outline;
  const [layoutBuilds, setLayoutBuilds] = useState(prepareWarm);
  if (standalone && !layoutBuilds && cached !== undefined && reads.tree !== undefined) {
    setLayoutBuilds(true);
  }
  // Standalone slots without a tree owner can mount on an answer already held in the cache
  // (and receive synchronous cache updates via `setQueryData`). Keep their pre-paint contract
  // in the layout effect without building inside render.
  useLayoutEffect(() => {
    if (!layoutBuilds || reads.tree === undefined || cached !== undefined) return;
    prepareOutline(reads);
    setPublished((count) => count + 1);
  }, [cached, layoutBuilds, reads]);
  const schedule = useRef<(() => void) | undefined>(undefined);
  useEffect(() => {
    if (layoutBuilds) return;
    let cancelBuild: (() => void) | undefined;
    let cancelPublish: (() => void) | undefined;
    // The rest of a first screen's tree, built in slices, and the reads it is built from.
    let slicing: { cancel: () => void; readonly reads: IssueTreeReads } | undefined;
    // What holds the load's end back while a first screen's prefix stands (`holdRowsToCome`).
    const holder = {};
    // A state update can draw at the checkpoint of the task that asks for it, so the publication
    // is a task of its own. A publication of a whole tree lets the rows still to come go
    // (`whole`); a first screen's prefix holds them back.
    const publish = (whole = true) => {
      cancelPublish?.();
      cancelPublish = askForTask(() => {
        flushSync(() => setPublished((count) => count + 1));
        if (whole) holdRowsToCome(holder, false);
      });
    };
    // The whole tree's publication after a first screen's prefix: its build is held as the tree
    // of `target` with the addresses it cites, and published, in one task, the page's one
    // measure around it (`FIRST_SCREEN_PUBLICATION`).
    const publishWhole = (target: IssueTreeReads, built: FirstScreenBuild) => {
      cancelPublish?.();
      cancelPublish = askForTask(() => {
        const start = performance.now();
        const whole = built.whole();
        const root = cachedBuiltTree(target) ?? whole.root;
        if (root === whole.root && target.tree !== undefined) {
          holdTree(target.tree, target, root);
        }
        if (!outlineReferences.has(root)) outlineReferences.set(root, whole.refs);
        flushSync(() => setPublished((count) => count + 1));
        performance.measure(FIRST_SCREEN_PUBLICATION, { end: performance.now(), start });
        holdRowsToCome(holder, false);
      });
    };
    // Steps in chunks, each a task of its own: each ends once `SLICE_MS` is spent, and starts no
    // step that would take it past `SLICE_LIMIT_MS` by what its costliest step took, as the rows'
    // slices do (`drawn-in-slices.ts`' `drawSlice`), and the next is asked for at the priority the
    // owner asks for then. `then` runs in the last chunk's task.
    const sliced = (target: IssueTreeReads, step: () => boolean, then: () => void) => {
      const chunk = () => {
        if (stepSlice(step)) {
          slicing = { cancel: askForTask(chunk, ask.current.priority()), reads: target };
          return;
        }
        slicing = undefined;
        then();
      };
      slicing = { cancel: askForTask(chunk, ask.current.priority()), reads: target };
    };
    // The Decisions view's tree of `target` where it is a second tree, in slices
    // (`decisionsTreeSteps`), and then `then`; `then` at once where there is none to build.
    const sliceDecisions = (target: IssueTreeReads, then: () => void) => {
      const steps = decisionsTreeSteps(target);
      if (steps === undefined) then();
      else sliced(target, steps, then);
    };
    // The last slice before the whole tree's publication (`wholeSteps`), run as the chunks are
    // (`sliced`), in tasks of its own (`wholeSlice`), and then the publication.
    const sliceWhole = (target: IssueTreeReads, built: FirstScreenBuild) => {
      const step = wholeSteps(target, built, askWhole, ask.current.prepare);
      const wholeSlice = () => {
        if (stepSlice(step)) {
          slicing = { cancel: askForTask(wholeSlice, ask.current.priority()), reads: target };
          return;
        }
        slicing = undefined;
        publishWhole(target, built);
      };
      slicing = { cancel: askForTask(wholeSlice, ask.current.priority()), reads: target };
    };
    // The rest of the tree after a first screen's prefix, in chunks (`FirstScreenBuild.next`),
    // then the Decisions view's tree (`sliceDecisions`), then the last slice (`sliceWhole`): the
    // whole tree's addresses handed to the page and what its readers derive from the whole tree,
    // worked out; then the whole tree's publication.
    const sliceRest = (target: IssueTreeReads, built: FirstScreenBuild) => {
      const whole = () => sliceDecisions(target, () => sliceWhole(target, built));
      sliced(target, built.next, () => {
        // The view a press waits to draw, or the stage draws, from the whole tree: its own tree,
        // from its answer with the outline's as context, in slices of its own (`viewTreeSlices`),
        // so the whole tree's publication draws it from a tree built already. The view is read
        // again as the first slice runs, since a press may have turned another on meanwhile.
        const answer = ask.current.view();
        if (answer !== undefined && cachedBuiltTree(viewTreeReads(target, answer)) === undefined) {
          slicing = {
            cancel: askForTask(function viewTree() {
              const shown = ask.current.view();
              const rest = viewTreeSlices(
                shown === undefined ? undefined : viewTreeSteps(target, shown),
                () => ask.current.priority(),
                () => {
                  slicing = undefined;
                  whole();
                }
              );
              if (rest !== undefined) slicing = { cancel: rest, reads: target };
            }, ask.current.priority()),
            reads: target,
          };
          return;
        }
        whole();
      });
    };
    const build = () => {
      if (slicing !== undefined) {
        // A render, or a read that answers with what the tree is built from unchanged, leaves the
        // rest of a first screen's tree to its slices; a read that changed it calls them off,
        // and the build starts again from the prefix's task.
        const now = latestOf(renderedReads.current, latestReads());
        if (now !== undefined && sameReads(now, slicing.reads)) return;
        slicing.cancel();
        slicing = undefined;
      }
      if (cancelBuild !== undefined) return;
      cancelBuild = askForTask(() => {
        cancelBuild = undefined;
        // Two reads that answer before this task runs need just one tree, from the latest
        // inputs of both.
        const rendered = renderedReads.current;
        const candidate = latestOf(rendered, latestReads());
        // If the rendered reads differ from the cache (for example a disabled query or a held
        // answer), build the rendered reads themselves so `cachedBuiltTree(rendered)` hits.
        const target =
          candidate !== undefined && cachedBuiltTree(candidate) === undefined
            ? candidate
            : rendered.tree !== undefined && cachedBuiltTree(rendered) === undefined
              ? rendered
              : undefined;
        if (target === undefined) {
          // A tree built whose name walk, or whose Decisions view's tree, was called off before
          // it ran is walked, or built, now.
          const unready = [candidate, rendered].find(
            (reads) => reads?.tree !== undefined && readyTree(reads) === undefined
          );
          if (unready !== undefined) {
            noteOutlineReferences(unready);
            sliceDecisions(unready, publish);
            return;
          }
          // Only publish when another caller populated the shared cache since this hook last
          // rendered; otherwise do not schedule another render.
          if (readyTree(rendered) !== renderedCached.current) publish();
          return;
        }
        // The first screen's prefix, built and walked in this task, published in the next, and
        // the rest in slices after it; a tree a walk is not needed for is built whole.
        const outline = firstScreenOf.current;
        const first =
          outline === undefined ||
          target.tree === undefined ||
          cachedOutlineReferences(target) !== undefined
            ? undefined
            : startFirstScreen(target, target.tree, outline);
        if (first !== undefined && "next" in first) {
          holdRowsToCome(holder, true);
          publish(false);
          sliceRest(target, first);
          return;
        }
        if (buildOutline(target, false, first)) {
          sliceDecisions(target, publish);
          return;
        }
        // The name walk in a task of its own, then the Decisions view's tree, then the
        // publication.
        cancelBuild = askForTask(() => {
          cancelBuild = undefined;
          noteOutlineReferences(target);
          sliceDecisions(target, publish);
        });
      });
    };
    const unsubscribe = client.getQueryCache().subscribe((event) => {
      if (
        event.type === "updated" &&
        event.action.type === "success" &&
        keys.has(event.query.queryHash)
      ) {
        build();
      }
    });
    schedule.current = build;
    return () => {
      unsubscribe();
      schedule.current = undefined;
      cancelBuild?.();
      cancelPublish?.();
      slicing?.cancel();
      holdRowsToCome(holder, false);
    };
  }, [ask, askWhole, client, keys, latestReads, layoutBuilds]);
  // Building, or built and not yet walked (`walkedTree`), which the next task does, or the
  // Decisions view's tree still to build (`readyTree`).
  const building = cached === undefined;
  useEffect(() => {
    if (building && !layoutBuilds) schedule.current?.();
  });
  // The first screen's prefix of these reads, while no whole tree of them or of these keys is
  // held. A read that changes what the tree is built from builds the next prefix from the prefix's
  // task, and the one last drawn for these keys stands until it is published, as the last whole
  // tree stands while its replacement builds (`held`): the outline draws no empty tree between
  // the two, so the rows the reader's focus is on stay drawn.
  const lastFirst = useRef<{
    readonly first: FirstScreenBuild;
    readonly keys: ReadonlySet<string>;
  }>(undefined);
  const prefixed = cached === undefined && !wholeHeld && !layoutBuilds;
  const current = prefixed ? heldFirstScreen(reads) : undefined;
  if (current !== undefined) lastFirst.current = { first: current, keys };
  const first = prefixed
    ? (current ?? (lastFirst.current?.keys === keys ? lastFirst.current.first : undefined))
    : undefined;
  return {
    asked: first?.asked,
    building,
    decisionsRoot: held?.decisionsRoot ?? fallback,
    firstScreen: first?.root,
    layoutBuilds,
    root: cached ?? held?.root ?? fallback,
    source: held?.source,
  };
}

/**
 * The issue's tree, from the page's reads (root R20). This hook is where the reads are;
 * `buildIssueTree` is pure and holds none of them, so the model is testable without a server and
 * the page makes no request per node.
 *
 * The tree is the outline read the page holds (`useTreeRead`): Conversation's read, or Graph's
 * in Graph, as the view of the address the router is at chooses it (`tree-read/tree-read.ts`'
 * `outlineOf`), the pages of it read so far - the first on load, each next on the reader's press
 * or an address (R15) - which place, order and word every node; no document's blocks are read.
 * `IssueTreeReads.tree` is that read's whole answer as loaded (R7), so
 * `presetView`, `filterSignals` and `blocksOf` read the one tree the page holds. Beside it stand
 * the reads that tell what the answer does not: the coverage, decisions, results, messages and
 * the reader's login. Details' pins and the new page's margin share the outline's asks read with
 * each ask's thread (`issueAskThreadsQuery`). The comments are the answer's own: each comment
 * node carries its anchor and its author's marks, and the comments under a decision say which
 * decision a person asked to change (`decision-review.ts`' `treeComments`); the login says which
 * open questions wait on the reader (`IssueTreeReads.viewer`).
 *
 * Each filter's view read (`viewQuery`) is watched here and never sent: `ViewReadProvider`
 * (`tree-read/view-read.tsx`) reads a view the first time its filter is on, and whatever it holds,
 * with the decisions read, is set on the issue's node (`TreeNode.views`), which `presetView` and
 * `filterSignals` draw a filter from, its rows and its count. The root keeps its identity while
 * neither the tree nor a held view changes.
 *
 * The names come last and all at once: the tree is built, every address its chips name and its
 * words cite is read in one batched request (`referenceTargetsQuery`; a tree holding more
 * addresses than the server reads at once costs one request per batch of them, which no ordinary
 * issue reaches), and the tree is built again with the names in it. No node's own address is
 * read for the node: the tree read holds every node's words, its stored source among them
 * (`treeReferences`). That is the one names read of a round: the names add no chip and no
 * citation to the tree. Until the names answer the tree draws, with a chip naming its target's
 * address; on every read after the first the names already in hand stand while the new set
 * loads, and after its read fails (`IssueTreeView.namesFailure`).
 *
 * A standalone slot (`warmMount`) builds its tree in the commit that receives a read: from its
 * mount where it mounts on an answer already in its cache, and else from the commit that draws
 * the first tree a task built for it (`useBuiltTree`). A cold mount always schedules its first
 * build in a separate task.
 *
 * `decisionsRoot` is built drafting at once each decision that stands on a page of
 * the outline read not read yet (`buildIssueTree`), for the Decisions view. The names read is
 * asked for every decision either way (`readyTree`), so the view asks for the one set every other
 * caller asks for and sends no read of its own. Every caller is handed that tree
 * (`IssueTreeView.decisionsRoot`), which the view row's Decisions control counts.
 *
 * `prepare` is what the page's readers derive from a first screen's whole tree, which its build
 * works out in its last slice, before the tree's publication (`PrepareWholeTree`): the page's tree
 * owner hands it in (`issue-tree-owner.tsx`).
 */
export function useIssueTree(
  issue: IssueDetails,
  warmMount = false,
  prepare?: PrepareWholeTree
): IssueTreeView {
  const key = issue.key;
  const read = useTreeRead(issue);
  const { hash, key: entry, pathname, search } = useLocation();
  // The outline whose first screen's prefix the owner builds first (`useBuiltTree`,
  // `outline-first-screen.ts`): the outline the stage draws - Conversation, or Graph on Graph's
  // own read - at an address that names no node, item, comment or zoom, opens no document and
  // narrows nothing by words, where the first screen's rows are the outline's own first rows; and
  // none for a slot drawn with no owner above it (`warmMount`). The rest is built at the
  // background's priority, but at once after input and paint while a filter's view, which waits
  // for the whole tree, is on the stage or a press on the view row waits to draw it
  // (`view-press.tsx`' `ViewPress.pending`, read as each chunk is asked for).
  const route = parseIssuePath(pathname, search);
  const address =
    route === undefined ? undefined : issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const press = useViewPress();
  const client = useQueryClient();
  const filterOn = address !== undefined && isFilter(address.preset);
  const firstScreenAsk = useRef<FirstScreenAsk>({
    outline: undefined,
    prepare: undefined,
    priority: () => "background",
    view: () => undefined,
  });
  firstScreenAsk.current = {
    outline:
      !warmMount &&
      address !== undefined &&
      address.target === undefined &&
      address.zoom === undefined &&
      address.document === undefined &&
      address.filter === "" &&
      (address.preset === "conversation" || address.preset === "graph")
        ? address.preset
        : undefined,
    prepare,
    priority: () => {
      const pressed = press?.pending();
      return filterOn || (pressed !== undefined && isFilter(pressed))
        ? "user-visible"
        : "background";
    },
    // The answer of the filter's view a press waits to draw, or else the stage draws, where that
    // view has a tree of its own (`TREE_FILTERS`) and the page holds its answer.
    view: () => {
      const shown = press?.pending() ?? (filterOn ? address?.preset : undefined);
      const filter = TREE_FILTERS.find((one) => one === shown);
      return filter === undefined
        ? undefined
        : client.getQueryData<TreeAnswer>(viewQuery(key, filter).queryKey);
    },
  };
  const opening = useRef(entry);
  const prepareWarm = useRef(warmMount && read.answer !== undefined).current;
  const inputs = useMemo(() => treeInputKeys(key, read.queryKey), [key, read.queryKey]);
  const inputHashes = useMemo(
    () => new Set(Object.values(inputs).map((queryKey) => hashKey(queryKey))),
    [inputs]
  );
  const latestReads = useCallback(
    (): IssueTreeReads => ({
      asks: client.getQueryData(inputs.asks),
      coverage: client.getQueryData(inputs.coverage),
      decisions: client.getQueryData(inputs.decisions),
      holdsPlanTask: holdsPlanTask(client.getQueryData(inputs.plan)),
      issue,
      messages: client.getQueryData(inputs.messages),
      results: client.getQueryData(inputs.results),
      tree: client.getQueryData<TreeAnswer>(inputs.tree),
      viewer: client.getQueryData(inputs.who)?.login,
    }),
    [client, inputs, issue]
  );
  // Every read here takes `EVENT_FRESH`: events refresh it, and a slot mounted again reads
  // nothing.
  // The page's stage mounts the tree's slot again on every press of a view, so under the app's
  // 30 s `staleTime` (`main.tsx`) a press more than 30 s after the load would read each one
  // again, though nothing it holds had changed.
  //
  // Of the feed's rules (`api/event-refresh.ts`), these refresh the reads the tree is built from:
  // the tree read and its views on every event of the issue but those `ownerTargets` lists at its
  // guard, a comment's among them;
  // `["asks", key]` on an ask event, a reply on an ask, a review of a document and a block
  // repaired or found invalid; `["decisions", key]` on an ask event but an approval request's, a
  // Keep, a document's new version and the block index catching up on documents a write left
  // owing it (`artifact.indexed`), which reads it beside the tree at the end of its burst, or as a
  // write's hold of the tree ends where one holds it then (`indexed-refresh.ts`'
  // `indexedDecisionsTarget`); `["issue-messages", key]` on a message
  // event; `["issue", key, "coverage"]` on a document's upload or new version and on
  // `artifact.indexed`;
  // `["issue", key, "results"]` on those too, on a result recorded or retracted and on a pull
  // request moved to another issue; and a names read (`["reference-targets", …]`) on an event
  // that changes the words or the name under an address its key holds, on the issue or project
  // document that address is of: a comment's or an issue message's edit or delete, an ask's edit,
  // a document's creation, new version, rename or removal, an `artifact.indexed`, and an issue's
  // write that changes its title (`referenceNameTargets`). A post's edit or delete also reaches a
  // read that names the post by its whole id under another owner (`correctedPostAddresses`), and
  // `markCorrectedPost` writes the post's marks into the answers the cache holds. A names read's
  // key is the set of addresses it names, so a tree that comes to hold another set reads again
  // under a key of its own, and only a change under an address the tree already names needs a
  // rule. No rule names `["whoami"]`, which the tree reads with `EVENT_FRESH` too: the reader's
  // login does not change while a page is open. The tree read and its views keep the same rule
  // but for a focus, which reads them again only while the live feed is down (`TREE_FRESH`),
  // since their events already reach them while it is up.
  const coverage = useQuery({ ...issueCoverageQuery(key), ...EVENT_FRESH });
  const decisions = useQuery({ ...issueDecisionsQuery(key, true), ...EVENT_FRESH });
  const results = useQuery({ ...issueResultsQuery(key), ...EVENT_FRESH });
  const asks = useQuery({ ...issueAskThreadsQuery(key), ...EVENT_FRESH });
  // Under the key the history and the margin read too, and one of the reads the names wait on
  // (`answered`); the model reads from it only what its author did to a message - deleted it or
  // last edited it - since the tree read answers each message as a node with no such mark.
  const messages = useQuery({ ...issueMessagesQuery(key), ...EVENT_FRESH });
  // The reader, whose own turn an open question may be (`IssueTreeReads.viewer`): the shell's
  // one read of who is signed in, so it costs no request of its own.
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  // Each filter's view read, watched by an observer that is never enabled, so it sends nothing
  // and holds whatever `ViewReadProvider` read for the load. Each answer is read by its filter, at
  // that filter's place in the list the reads were made from, so the order of `TREE_FILTERS`
  // hands no view another's answer.
  const viewReads = useQueries({
    queries: TREE_FILTERS.map((filter) => ({ ...viewQuery(key, filter), enabled: false })),
  });
  const viewOf = (filter: TreeFilter): TreeAnswer | undefined =>
    viewReads[TREE_FILTERS.indexOf(filter)].data;
  const spec = viewOf("spec");
  const verification = viewOf("verification");
  const plan = viewOf("plan");
  const views = useMemo((): TreeViews | undefined => {
    const held: { -readonly [K in keyof TreeViews]: TreeViews[K] } = {
      ...(decisions.data === undefined ? {} : { decisions: decisions.data }),
    };
    const answers = { plan, spec, verification };
    for (const filter of TREE_FILTERS) {
      const answer = answers[filter];
      if (answer !== undefined) held[filter] = answer;
    }
    return Object.keys(held).length === 0 ? undefined : held;
  }, [decisions.data, plan, spec, verification]);
  // One value, so the model is given the reads and nothing else. Of the Plan view's answer the
  // model reads only whether it holds a plan task (`IssueTreeReads.holdsPlanTask`), so a next page
  // or a refresh of that view that leaves it as it was builds no tree again. It is read from the
  // answer the page holds (`plan`): a later read of it that is refused keeps the answer before,
  // so a statement it marks keeps its mark.
  const planTaskHeld = useMemo(() => holdsPlanTask(plan), [plan]);
  const reads = useMemo<IssueTreeReads>(
    () => ({
      asks: asks.data,
      coverage: coverage.data,
      decisions: decisions.data,
      holdsPlanTask: planTaskHeld,
      issue,
      messages: messages.data,
      results: results.data,
      tree: read.answer,
      viewer,
    }),
    [
      asks.data,
      coverage.data,
      decisions.data,
      issue,
      messages.data,
      planTaskHeld,
      read.answer,
      results.data,
      viewer,
    ]
  );
  const empty = emptyTree(issue);
  const noOutlineRefs = useMemo(
    () => treeReferences(empty, reads.tree === undefined ? asks.data : undefined),
    [asks.data, empty, reads.tree]
  );
  // The tree with every decision drafted at once, those the outline leaves to a page not read
  // yet among them: the outline's own but while such a page stands (`builtTree`). The names are
  // asked for from it, so a caller that draws it (`draftsUnreadDecisions`) and one that draws the
  // outline ask for one set, and a decision the outline draws once its page lands is named then.
  // Every caller is handed it (`IssueTreeView.decisionsRoot`), so the view row counts the
  // Decisions view's tree and builds none.
  const nextRefs = read.answer === undefined ? noOutlineRefs : cachedOutlineReferences(reads, true);
  // The whole tree's addresses as the last slice of a first screen's build hands them over, before
  // the tree is published (`wholeSteps`), with the reads that tree is built from; while they stand
  // for these reads but the names (`holdingWhole`), the names read is asked for them and the page
  // publishes them as asked, so the tree's publication, which holds them (`nextRefs`), changes
  // neither.
  const [wholeAsked, setWholeAsked] = useState<WholeAsked | undefined>(undefined);
  const holdingWhole = wholeAsked !== undefined && sameReadsButNames(wholeAsked.reads, reads);
  const askedRefs = nextRefs ?? (holdingWhole ? wholeAsked.refs : undefined);
  const refs = useLastAnswer(askedRefs) ?? noOutlineRefs;
  // One request for every name, not one per read that landed. Each of these reads adds to the
  // tree as it arrives - the tree read every node and every comment, the decisions read a
  // decision no node holds, the asks an answer - so asking while any is still out would ask for
  // the addresses known so far and ask again for the rest: measured on
  // this pod, that cost the first load two reads and sometimes three, where the design is "the
  // names come last and all at once" (above) and the first load's budget is 40 requests. The
  // reader's login is one of the reads this gate waits on: it adds no node, but the tree is
  // built again when it answers, since it says which questions wait on the reader. Every one of
  // these reads is always enabled, so each ends in an answer or an error and none of them holds
  // the names for good. Nothing waits on the names: until they land the tree draws with each chip
  // naming its target's address.
  const answered =
    !read.pending &&
    askedRefs !== undefined &&
    !asks.isPending &&
    !coverage.isPending &&
    !decisions.isPending &&
    !messages.isPending &&
    !results.isPending &&
    !who.isPending;
  // The last answer stands while the next one loads and after it fails, because the key is the
  // set of addresses itself: one comment, message, ask or block arriving changes that set, and
  // without this the whole page would fall back to no names at all - every chip with its raw
  // address - until the new read lands, and for as long as it keeps failing. The answer that
  // stands is the one the cache holds now for the set the read answered last, read by an
  // observer that never fetches (`useLastAnswered`). Merging the two answers by `ref` would say
  // no more than this does: the new read names every address the tree now holds, so the only
  // names it lacks are the ones the previous answer carries, which is what is kept here. A name
  // that moved is a stale word until a read under the new key succeeds, where a dropped one is
  // the whole page's names at once; while that read stands failed - until its Retry, window
  // focus or an event reads it again (`EVENT_FRESH`) - the view says so
  // (`IssueTreeView.namesFailure`), and goes on saying so while a read under a new set is out,
  // until the names read holds an answer under its set (`useLineRefusals`).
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
  const askedFor = useLastAnswer(answered ? refs : undefined) ?? NO_REFS;
  const targetsQuery = useMemo(() => referenceTargetsQuery(askedFor), [askedFor]);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = targets.data !== undefined;
  const answeredSet = useLastAnswered(askedFor, targetsAnswered);
  const heldAnswer = useQuery({
    ...referenceTargetsQuery(answeredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const answer = targets.data ?? heldAnswer.data;
  const named = useMemo(
    () => (answer === undefined ? undefined : (answer.targets ?? [])),
    [answer]
  );
  // Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): the read
  // holds an answer. It is always made, since the root's words cite the issue's own key.
  const namesHeld = named !== undefined;
  // The names stand failed, the names in hand standing through it (above), from a failure of the
  // names read while it holds no answer under its set until it holds one, by one count of its
  // failures (`useLineRefusals`), so the line says a failure again only for a new one: the read
  // back on a set it has counted does not change it. The Retry asks the read again, and the line
  // is busy while it runs.
  const [{ refusals: failure, speaks, stands }] = useLineRefusals([
    [{ errorUpdateCount: targets.errorUpdateCount, failing: !targetsAnswered, hash: targetsHash }],
  ]);
  const { isFetching: retrying, refetch: refetchTargets } = targets;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            failure,
            retry: () => {
              void refetchTargets();
            },
            retrying,
            speaks,
          }
        : undefined,
    [failure, refetchTargets, retrying, speaks, stands]
  );
  // The same answer every surface of this page would otherwise read one pointer at a time, which
  // a link in a document, in a decision's card or in a comment's preview shows, a row's in-place
  // chip and every one line of a node too (`refs/reference-names.tsx`, R20). The page publishes
  // how each target is named, by the one rule a chip of the tree is named by (`targetNaming`),
  // and the store projects each once, so every one of them draws a target in the same words.
  // Beside the readings go the references the read answered ambiguous and those it answered
  // gone, read by that same rule, each of which a surface draws as its author wrote it rather
  // than reading it itself; those it answered with nothing to name them by, which a surface reads
  // itself, as a link to one does; the references whose post its author edited, which a link
  // marks ` · edited` after it cuts the name to its own length, so no cut takes the mark, and
  // those whose post its author deleted, by the delete, which a row's words draw as the deleted
  // line with its actor named as the page names an author; and every reference the page asks the
  // read for, which a surface waits on the page's answer for rather than reading it itself, from
  // before the first answer on. A chip's reading is read from the issue, the tree read and the
  // names alone (`treeContext`), so it is built from those and nothing else: an answer of any
  // other read - an ask, a comment, the coverage, the reader's login - names nothing new.
  const naming = useMemo(
    () =>
      named === undefined
        ? NO_TARGET_NAMING
        : targetNaming({ issue, targets: named, tree: read.answer }),
    [issue, named, read.answer]
  );
  // While the whole tree's addresses stand handed over (`holdingWhole`), the tree is built from
  // the names it was built from then, so a names answer that lands before the publication neither
  // builds a tree anew nor calls the publication off: the tree takes it once published, as it
  // takes one that lands after (`wholeAsked` let go, below).
  const treeNames = holdingWhole ? wholeAsked.reads.targets : named?.length ? named : undefined;
  const withNames = useMemo(
    () => (treeNames === undefined ? reads : { ...reads, targets: treeNames }),
    [reads, treeNames]
  );
  const built = useBuiltTree(
    withNames,
    empty,
    client,
    inputHashes,
    latestReads,
    prepareWarm,
    warmMount,
    firstScreenAsk,
    setWholeAsked
  );
  // The tree is read anew whenever any of its reads answers, and so is each set of references
  // published from it; the store hands readers the set it already holds where a new one holds
  // the same references (`refs/reference-names.tsx`'s `merged`), so such a set draws nothing
  // again. While a first screen's prefix stands, the addresses it cites are published as asked
  // for too, so a drawn row's link waits for the page's names rather than reading its own
  // target; the names read is not asked for them (`askedFor`), and is asked once, with the whole
  // tree's, which hold them, from the last slice of the build on (`askedRefs`).
  const firstAsked = askedRefs === undefined ? built.asked : undefined;
  const published = useMemo<PublishedReferences>(
    () => ({
      ...naming,
      asked: new Set(firstAsked === undefined ? refs : [...refs, ...firstAsked]),
    }),
    [firstAsked, naming, refs]
  );
  usePublishReferenceNames(published);
  // What the tree hands its readers of the names (`IssueTreeView.published`): what the page
  // publishes, but while the whole tree's addresses stand handed over and the tree is not yet
  // published, what it published before them, so the commit that hands them to the names store
  // draws no reader of the tree again; the publication hands its readers the value the store
  // holds already, and the store takes nothing new in its commit.
  const handed = useRef(published);
  if (!holdingWhole || nextRefs !== undefined) handed.current = published;
  const treePublished = handed.current;
  const openingFilter = opening.current === entry ? read.filter : undefined;
  const openingAnswer = openingFilter === undefined ? undefined : views?.[openingFilter];
  const openingView = useOpeningViewTree(
    openingFilter,
    openingAnswer,
    withNames,
    built.layoutBuilds
  );
  // Publish a new view answer with the outline that uses it. In particular, Plan can
  // change the marks of statements that are already drawn in the outline.
  const heldViews = useRef<{
    keys: ReadonlySet<string>;
    sources: IssueTreeReads;
    views: TreeViews | undefined;
  }>(undefined);
  if (
    !built.building &&
    (heldViews.current?.keys !== inputHashes ||
      heldViews.current.sources !== withNames ||
      heldViews.current.views !== views)
  ) {
    heldViews.current = { keys: inputHashes, sources: withNames, views };
  } else if (
    built.building &&
    heldViews.current !== undefined &&
    heldViews.current.sources.tree !== undefined &&
    heldViews.current.keys === inputHashes &&
    heldViews.current.views !== views &&
    views?.decisions === heldViews.current.views?.decisions &&
    holdsPlanTask(views?.plan) === heldViews.current.sources.holdsPlanTask
  ) {
    // A filter's view answer that comes while the outline is built again for another read is
    // published at once, over the tree the outline holds and the reads that tree was built from,
    // so the view the reader pressed draws its first screen from it before that build. Before
    // the outline holds a tree of the tree read's answer - its first build, the first screen's
    // prefix and the slices after it - there is no such tree, and the view's tree would be built
    // from the view's answer alone, to be built again at the publication: the answer waits for
    // the build. An answer that changes what the tree reads of it - the Plan view's plan tasks,
    // which mark statements, or the decisions - waits for the build too.
    heldViews.current = { ...heldViews.current, views };
  }
  const drawn = heldViews.current?.keys === inputHashes ? heldViews.current : undefined;
  const openingViewPending =
    openingFilter !== undefined &&
    openingAnswer !== undefined &&
    (openingView === undefined || drawn?.views?.[openingFilter] === undefined);
  const trees = useMemo(() => {
    if (drawn?.views === undefined) return undefined;
    const held: Partial<Record<TreeFilter, TreeNode>> = {};
    // What each view's tree is built from, which `askForViewTree` builds it in slices from.
    const sources: Partial<Record<TreeFilter, ViewTreeSource>> = {};
    for (const filter of TREE_FILTERS) {
      const answer = drawn?.views?.[filter];
      if (answer === undefined) continue;
      if (filter === openingFilter) {
        if (openingView !== undefined) held[filter] = openingView;
        continue;
      }
      let tree: TreeNode | undefined;
      sources[filter] = { answer, outline: drawn.sources };
      Object.defineProperty(held, filter, {
        // Inspecting props must not build another view.
        enumerable: false,
        get: () => {
          tree ??= builtTree(viewTreeReads(drawn.sources, answer));
          return tree;
        },
      });
    }
    viewTreeSources.set(held, sources);
    return held;
  }, [drawn, openingFilter, openingView]);
  const publishedViews = useMemo(() => {
    if (drawn?.views === undefined) return undefined;
    if (openingFilter === undefined || openingView !== undefined) return drawn.views;
    if (drawn.views[openingFilter] === undefined) return drawn.views;
    const { [openingFilter]: _, ...rest } = drawn.views;
    return Object.keys(rest).length === 0 ? undefined : rest;
  }, [drawn, openingFilter, openingView]);
  const root = useMemo(
    () =>
      publishedViews === undefined
        ? built.root
        : { ...built.root, views: { ...publishedViews, trees } },
    [built.root, publishedViews, trees]
  );
  // The Decisions view's tree with the views `root` holds: `root` itself where it is the
  // outline's own tree (`builtTree`).
  const decisionsRoot = useMemo(
    () =>
      built.decisionsRoot === built.root
        ? root
        : publishedViews === undefined
          ? built.decisionsRoot
          : { ...built.decisionsRoot, views: { ...publishedViews, trees } },
    [built.decisionsRoot, built.root, publishedViews, root, trees]
  );
  const outlineReady = built.source === read.answer;
  const building = nextRefs === undefined;
  // The whole tree's addresses handed over before its publication are let go once a tree is
  // published (`building` ends), in a task after the publication's: the tree cites them itself
  // then, and takes a names answer held back meanwhile (`treeNames`).
  useEffect(() => {
    if (wholeAsked !== undefined && !building) setWholeAsked(undefined);
  }, [building, wholeAsked]);
  const pending = read.pending || building || !outlineReady;
  const blocksHeld = read.blocksHeld && outlineReady;
  const blocksRead = read.blocksRead && outlineReady;
  const lastRead = useRef<typeof read>(undefined);
  if (outlineReady) lastRead.current = read;
  const heldRead = lastRead.current?.queryKey === read.queryKey ? lastRead.current : undefined;
  const blocksOf = useCallback<TreeRead["blocksOf"]>(
    (role) => {
      const blocks = read.blocksOf(role);
      if (openingViewPending && role === openingFilter) return { ...blocks, data: undefined };
      if (outlineReady || read.filter === role) return blocks;
      return heldRead?.blocksOf(role) ?? { ...blocks, data: undefined };
    },
    [heldRead, openingFilter, openingViewPending, outlineReady, read]
  );
  const firstScreen = built.firstScreen;
  return useMemo(
    () => ({
      blocksHeld,
      blocksOf,
      blocksRead,
      building,
      decisionsRoot,
      failed: read.failed,
      ...(firstScreen === undefined ? {} : { firstScreen }),
      namesFailure,
      namesHeld,
      openingViewPending,
      pending,
      published: treePublished,
      root,
      warm: built.layoutBuilds,
    }),
    [
      blocksHeld,
      blocksOf,
      blocksRead,
      building,
      decisionsRoot,
      read.failed,
      firstScreen,
      namesFailure,
      openingViewPending,
      namesHeld,
      pending,
      treePublished,
      root,
      built.layoutBuilds,
    ]
  );
}

/** Prepare the opening filter before its first drawing. Keep its previous rows while new
 *  answers are being built so refreshes do not remount the view or move its focus. Where the
 *  outline builds in the commit that receives a read (`layout`, `useBuiltTree`'s
 *  `layoutBuilds`), the view is built in that commit too; else in slices (`askForViewTreeOf`). */
function useOpeningViewTree(
  filter: TreeFilter | undefined,
  answer: TreeAnswer | undefined,
  sources: IssueTreeReads,
  layout: boolean
): TreeNode | undefined {
  const [held, setHeld] = useState<{
    readonly filter: TreeFilter;
    readonly root: TreeNode;
  }>();
  useLayoutEffect(() => {
    if (!layout || filter === undefined || answer === undefined) return;
    const root = builtTree(viewTreeReads(sources, answer));
    setHeld((prev) => (prev?.filter === filter && prev.root === root ? prev : { filter, root }));
  }, [answer, filter, layout, sources]);
  useEffect(() => {
    if (layout || filter === undefined || answer === undefined) return;
    let cancelPublish: (() => void) | undefined;
    const steps = () => viewTreeSteps(sources, answer);
    const cancelBuild = askForViewTreeOf(steps, "user-visible", () => {
      const root = builtTree(viewTreeReads(sources, answer));
      cancelPublish = askForTask(() =>
        flushSync(() =>
          setHeld((prev) =>
            prev?.filter === filter && prev.root === root ? prev : { filter, root }
          )
        )
      );
    });
    return () => {
      cancelBuild();
      cancelPublish?.();
    };
  }, [answer, filter, layout, sources]);
  return answer !== undefined && held?.filter === filter ? held?.root : undefined;
}

/** The reads the tree of a filter's view is built from: the view's answer `answer`, with the
 *  outline's answer of `outline` as context (`viewWithContext`), and the outline's other reads.
 *  The same reads each time for the same reads of the outline and the same answer, so a tree
 *  built from them once is the tree every reader of the view is handed (`builtTree`). */
function viewTreeReads(outline: IssueTreeReads, answer: TreeAnswer): IssueTreeReads {
  return { ...outline, tree: viewWithContext(answer, outline.tree) };
}

/** A view's answer and the outline's reads its tree is built over (`viewTreeReads`). */
interface ViewTreeSource {
  readonly answer: TreeAnswer;
  readonly outline: IssueTreeReads;
}

/** What each view's tree of an object of view trees the page holds (`TreeViews.trees`,
 *  `useIssueTree`'s `trees`) is built from at its first read, by filter: what `askForViewTree`
 *  builds that tree in slices from. */
const viewTreeSources = new WeakMap<
  Readonly<Partial<Record<TreeFilter, TreeNode>>>,
  Partial<Record<TreeFilter, ViewTreeSource>>
>();

/** What a step answers where a step is left and the slice that took it ends there
 *  (`stepSlice`). */
const SLICE_ENDS = "slice ends";

/** One step of a build in slices: whether a step is left, or that one is and the slice ends
 *  (`SLICE_ENDS`). */
type SliceStep = () => boolean | typeof SLICE_ENDS;

/** The views' trees being built in slices (`viewTreeSteps`), by the view's answer, each with the
 *  outline's reads it is merged with: a second build of the same - the owner's and the view row's
 *  counts' - takes up the steps of the first, and merges, plans and builds nothing again. */
const viewTreeBuilds = new WeakMap<
  TreeAnswer,
  readonly { readonly outline: IssueTreeReads; readonly steps: SliceStep }[]
>();

/**
 * The build of a filter's view tree from its answer `answer` and the outline's reads `outline` in
 * steps, as the Decisions view's tree is built (`decisionsTreeSteps`): the merge of the two
 * (`viewTreeReads`) first, in a slice of its own, so no task holds both it and the plan; then the
 * plan (`outlinePlan`); then one subtree under the issue a step; then the issue's node over them,
 * held (`builtTree` from the plan), so a later read of the view's tree is a lookup. It is the tree
 * `buildIssueTree` builds from the merged reads, which is these subtrees under the issue. A step
 * that finds the tree held - held already, or read before the last step and so built at once - is
 * the last. The steps of a build of the same begun already where there is one (`viewTreeBuilds`).
 */
function viewTreeSteps(outline: IssueTreeReads, answer: TreeAnswer): SliceStep {
  const begun = viewTreeBuilds.get(answer) ?? [];
  const same = begun.find((one) => sameReads(one.outline, outline));
  if (same !== undefined) return same.steps;
  let merged: IssueTreeReads | undefined;
  let plan: OutlinePlan | undefined;
  let built = 0;
  const steps = (): boolean | typeof SLICE_ENDS => {
    if (merged === undefined) {
      merged = viewTreeReads(outline, answer);
      if (cachedBuiltTree(merged) === undefined) return SLICE_ENDS;
    } else if (cachedBuiltTree(merged) === undefined) {
      const reads = merged;
      if (plan === undefined) {
        plan = outlinePlan(reads, reads.tree ?? answer);
        return true;
      }
      const made = plan;
      if (built < made.size) {
        made.subtree(built);
        built += 1;
        return true;
      }
      builtTree(reads, false, made);
    }
    viewTreeBuilds.set(
      answer,
      (viewTreeBuilds.get(answer) ?? []).filter((one) => one.steps !== steps)
    );
    return false;
  };
  viewTreeBuilds.set(answer, [...begun, { outline, steps }]);
  return steps;
}

/** Runs `step` in the task that calls it until `SLICE_MS` is spent, starting no step that would
 *  take it past `SLICE_LIMIT_MS` by what its costliest step took, as the rows' slices do
 *  (`drawn-in-slices.ts`' `drawSlice`), or until a step answers that its slice ends there
 *  (`SLICE_ENDS`). Answers whether a step is left. */
function stepSlice(step: SliceStep): boolean {
  const started = performance.now();
  let costliest = 0;
  let left = true;
  while (left) {
    const began = performance.now();
    const answer = step();
    left = answer !== false;
    const now = performance.now();
    costliest = Math.max(costliest, now - began);
    const spent = now - started;
    if (answer === SLICE_ENDS || spent >= SLICE_MS || spent + costliest > SLICE_LIMIT_MS) break;
  }
  return left;
}

/**
 * A filter's view tree built in slices from the task that calls this (`stepSlice`): the first
 * slice of `steps` (`viewTreeSteps`) in that task, and each next in a task of its own, asked for
 * at `priority()` as it is asked for. `then` runs in the last slice's task, which is the calling
 * task where the tree is held already or `steps` is undefined. Answers how to call off the slice
 * asked for, and undefined where none is.
 */
function viewTreeSlices(
  steps: SliceStep | undefined,
  priority: () => TaskPriority,
  then: () => void
): (() => void) | undefined {
  if (steps === undefined || !stepSlice(steps)) {
    then();
    return undefined;
  }
  const step = steps;
  let cancel: () => void = () => undefined;
  const next = (): void => {
    cancel = askForTask(function viewTreeSlice() {
      if (stepSlice(step)) next();
      else then();
    }, priority());
  };
  next();
  return () => cancel();
}

/** A filter's view tree built in slices from `steps()` (`viewTreeSlices`), the first in a task of
 *  its own asked for at `priority` and each next at the same, and then `then` in the last slice's
 *  task: in the first, where the tree is held already or `steps` gives none. Answers how to call
 *  off the task asked for. */
function askForViewTreeOf(
  steps: () => SliceStep | undefined,
  priority: TaskPriority,
  then: () => void
): () => void {
  let rest: (() => void) | undefined;
  const first = askForTask(() => {
    rest = viewTreeSlices(steps(), () => priority, then);
  }, priority);
  return () => {
    first();
    rest?.();
  };
}

/**
 * Builds the tree of `filter`'s view that `trees` holds (`TreeViews.trees`) in slices, each a task
 * of its own at `priority` that ends once `SLICE_MS` is spent and starts no step that would pass
 * `SLICE_LIMIT_MS`, the merge of the view's answer with the outline's in one of its own
 * (`viewTreeSteps`), where its first read would build it in one task, and calls `then` in the last
 * slice's task: in one task where that tree is held already, or where `trees` is no object of the
 * page's views' trees (`viewTreeSources`). A read of the tree before the last slice builds it at
 * once, as before, and the slices end there. Answers how to call off the task asked for.
 */
export function askForViewTree(
  trees: TreeViews["trees"],
  filter: TreeFilter,
  priority: TaskPriority,
  then: () => void
): () => void {
  return askForViewTreeOf(
    () => {
      const source = trees === undefined ? undefined : viewTreeSources.get(trees)?.[filter];
      return source === undefined ? undefined : viewTreeSteps(source.outline, source.answer);
    },
    priority,
    then
  );
}

// Preserve the merged answer's identity so adding names does not re-merge the same two reads.
const contextAnswers = new WeakMap<TreeAnswer, WeakMap<TreeAnswer, TreeAnswer>>();

/** Keep the view's placement and metadata, adding only outline context the view omitted. */
function viewWithContext(answer: TreeAnswer, outline: TreeAnswer | undefined): TreeAnswer {
  if (outline === undefined) return answer;
  let byOutline = contextAnswers.get(answer);
  if (byOutline === undefined) {
    byOutline = new WeakMap();
    contextAnswers.set(answer, byOutline);
  }
  const cached = byOutline.get(outline);
  if (cached !== undefined) return cached;
  const nodes = new Set(answer.nodes?.map(({ id, kind }) => `${kind}:${id}`));
  const tupleKey = ({ kind, from, to }: NonNullable<TreeAnswer["tuples"]>[number]) =>
    `${kind} ${from.kind} ${from.id} ${to.kind} ${to.id}`;
  const tuples = new Set(answer.tuples?.map(tupleKey));
  const extraNodes = outline.nodes?.filter(({ id, kind }) => !nodes.has(`${kind}:${id}`));
  const extraTuples = outline.tuples?.filter((tuple) => !tuples.has(tupleKey(tuple)));
  const merged =
    !extraNodes?.length && !extraTuples?.length
      ? answer
      : {
          ...answer,
          nodes: [...(answer.nodes ?? []), ...(extraNodes ?? [])],
          tuples: [...(answer.tuples ?? []), ...(extraTuples ?? [])],
        };
  byOutline.set(outline, merged);
  return merged;
}
