import { primarySpec } from "../../api/issue-cache";
import type { DisplayTree } from "../../api/types";
import { buildDispatchReference, parseNodeReference } from "../refs/routes";
import {
  type IssueTreeReads,
  issueRoot,
  nodeWords,
  type OutlinePlan,
  type TreeAsk,
  type TreeNode,
} from "./issue-tree";
import { presetView } from "./presets";
import { citedReferences } from "./row-references";
import { summaryIn } from "./spec-summary";
import { declinedAsks } from "./tree-drafts";
import { CHILD_PAGE, treeRows } from "./tree-fold";
import { nodesInOrder } from "./tree-keys";

/**
 * The outline's first-screen build: this part's load cut 4, as its design's section 2, Parts 1
 * to 5, gives it, and this part's plan holds it in its table "The outline's first-screen build"
 * (`outline-first-screen.test.tsx`).
 *
 * During the load, where the stage draws the outline - Conversation, or Graph on Graph's own read
 * - and the address names no node, item, comment or zoom, the tree's owner (`useIssueTree.ts`)
 * builds, walks and publishes only the first screen's prefix of the outline's tree
 * (`firstScreenBuild`), and the rest after it in slices (`FirstScreenBuild.next`); the whole tree
 * it publishes last is the tree `buildIssueTree` builds of the same reads, the prefix's subtrees
 * the same objects in it (`FirstScreenBuild.whole`).
 *
 * The prefix is whole subtrees under the issue, in the order the tree draws them, from the first,
 * until their rows fill the first screen (`firstScreenRows`), so every node it holds holds all of
 * its children: its fold, its count, its thread context and its thread marks are those of the
 * whole tree, and only the issue's own list of children is cut. Every node placed into those
 * subtrees from elsewhere - a check transcluded under a statement, a decision under the question
 * it settles, an ask drawn in a block's row, a Change under its decision - is placed there by the
 * placement pass, which reads every node of the answer first, with no node's words
 * (`issue-tree.ts`' `outlinePlan`). Where a question waits on the reader, which the outline opens
 * on (`IssueTree`'s `waitingId`), the prefix runs on to a screen past that question's row, so the
 * rows it draws are always the first rows of the whole tree's. It holds fewer than `CHILD_PAGE`
 * subtrees, so no row that pages the issue's children falls inside it; where it would hold that
 * many, or where it would hold every subtree, there is no prefix, and the tree is built whole, as
 * before.
 */

/** The least height a row of the outline is drawn at: its box's padding (`py-0.5`) and one line
 *  of its words (`leading-6`, `NodeRow.tsx`). */
export const MIN_ROW_PX = 28;

/** The name of the `performance.measure` the owner makes around the task of the whole tree's
 *  publication after a first screen's prefix (`useIssueTree.ts`), which Row 1 of
 *  `e2e/issue-page-load.e2e.ts` reads. */
export const FIRST_SCREEN_PUBLICATION = "first-screen-publication";

/** How many rows the outline's first screen holds at most: as many as fill the window at the least
 *  height a row is drawn at (`MIN_ROW_PX`), wherever below the header the rows start. */
export function firstScreenRows(): number {
  return Math.ceil(window.innerHeight / MIN_ROW_PX);
}

/** The outline a first screen is built for: Conversation's, or Graph's on Graph's own read. */
export type FirstScreenOutline = "conversation" | "graph";

/** A first screen's prefix, and the build of the rest of the tree after it
 *  (`firstScreenBuild`). */
export interface FirstScreenBuild {
  /** Every address the prefix cites (`referenceWalk`), with what the declined asks' notes cite:
   *  what the page publishes as asked for while the prefix stands, so a drawn row's link waits
   *  for the page's names rather than reading its own target. The names read is not asked for
   *  them: it is asked once, with the whole tree's (`whole`). */
  readonly asked: readonly string[];
  /** Builds the next subtree after the prefix, in order, and once every subtree is built walks
   *  the next for the addresses it cites; answers whether any is left to build or walk. */
  readonly next: () => boolean;
  /** The outline the prefix is drawn as. */
  readonly outline: FirstScreenOutline;
  /** The reading of the words of the node `reference` addresses, from the placement pass's index
   *  of the whole answer (`OutlinePlan.readingOf`): the line a chip of the prefix naming a block
   *  outside it holds its place with (`held-chip-lines.tsx`). */
  readonly readingOf: (reference: string) => DisplayTree | undefined;
  /** The prefix: the issue's node over the subtrees the first screen draws, holding the whole
   *  tree's count of nodes and its mark of a next page, and no view (`TreeNode.views`). */
  readonly root: TreeNode;
  /** Once `next` has left nothing, the whole tree (`WholeTree`). */
  readonly whole: () => WholeTree;
}

/** The whole tree a first screen's build ends with: `buildIssueTree`'s of the same reads, each
 *  subtree the prefix holds the same object in it, and every address it cites, as
 *  `treeReferences` reads them. */
export interface WholeTree {
  readonly refs: readonly string[];
  readonly root: TreeNode;
}

/**
 * The first screen's prefix of the tree of `reads` drawn as `outline` (`FirstScreenBuild`), built
 * from `plan`, the plan of that tree (`outlinePlan`), and walked: undefined where there is none -
 * a first screen of `rows` rows that every subtree is needed to fill, or one that needs
 * `CHILD_PAGE` subtrees or more. The subtrees built to learn so are `plan`'s, so a build of the
 * whole tree from it builds none of them again (`buildIssueTree`).
 */
export function firstScreenBuild(
  reads: IssueTreeReads,
  plan: OutlinePlan,
  outline: FirstScreenOutline,
  rows: number
): FirstScreenBuild | undefined {
  const slug = primarySpec(reads.issue)?.slug ?? "";
  // The outline opens on the first open question that waits on the reader, which Conversation
  // alone opens on (`slots/body.tsx`' `rootRow`), and draws its first screen around it.
  let waiting = outline === "conversation" && plan.waits;
  let question: number | undefined;
  let memo: string | undefined;
  let drawn = 0;
  let prefix: number | undefined;
  for (let at = 0; prefix === undefined && at < Math.min(plan.size, CHILD_PAGE - 1); at += 1) {
    const subtree = plan.subtree(at);
    // The memo the outline leaves out is the first the tree holds (`summaryIn`), which, found in
    // a subtree, is the whole tree's too.
    memo ??= summaryIn(subtree, slug)?.id;
    const view = presetView(issueRoot(reads.issue, [subtree]), outline, "", undefined, memo).root;
    // The issue is no row (`IssueTree`'s `rows`).
    const subtreeRows = treeRows(view).slice(1);
    const asked = waiting
      ? nodesInOrder(view).find((node) => node.type === "ask" && node.waiting)
      : undefined;
    if (asked !== undefined) {
      waiting = false;
      const row = subtreeRows.findIndex((one) => one.kind === "node" && one.node.id === asked.id);
      question = row === -1 ? undefined : drawn + row;
    }
    drawn += subtreeRows.length;
    if (!waiting && drawn >= rows && (question === undefined || drawn - question >= rows)) {
      prefix = at + 1;
    }
  }
  if (prefix === undefined || prefix >= plan.size) return undefined;
  const subtrees = Array.from({ length: prefix }, (_unused, at) => plan.subtree(at));
  const root = { ...plan.rootOf(subtrees), held: plan.held() };
  const walk = referenceWalk();
  const declined = declinedAsks(reads.asks);
  walk.node(root);
  for (const subtree of subtrees) walk.tree(subtree);
  let built = prefix;
  let walked = prefix;
  let whole: WholeTree | undefined;
  return {
    asked: walk.refs(declined),
    next: () => {
      if (built < plan.size) {
        plan.subtree(built);
        built += 1;
      } else if (walked < plan.size) {
        walk.tree(plan.subtree(walked));
        walked += 1;
      }
      return walked < plan.size;
    },
    outline,
    readingOf: plan.readingOf,
    root,
    whole: () => {
      whole ??= {
        refs: walk.refs(declined),
        root: plan.rootOf(Array.from({ length: plan.size }, (_unused, at) => plan.subtree(at))),
      };
      return whole;
    },
  };
}

/** The walk of a tree for the addresses it cites (`useIssueTree.ts`' `treeReferences`), a node
 *  or a subtree at a time, so the first screen's prefix is walked first and the rest of the tree
 *  in slices after it, every address in the order the whole tree's walk adds it. */
export interface ReferenceWalk {
  /** Adds what `node` itself cites: its chips' and its other parents' addresses, and what its
   *  words and its answer cite. */
  readonly node: (node: TreeNode) => void;
  /** Every address added so far, then what the notes of `declined`, the asks a person declined
   *  (`declinedAsks`), cite. */
  readonly refs: (declined?: readonly TreeAsk[]) => string[];
  /** Adds what `node` and every node under it cite, each node before its children. */
  readonly tree: (node: TreeNode) => void;
}

/** A walk that has added nothing yet (`ReferenceWalk`). Beside an issue's whole spec goes the
 *  issue's own address (`treeReferences`). */
export function referenceWalk(): ReferenceWalk {
  const refs = new Set<string>();
  const add = (into: Set<string>, reference: string): void => {
    into.add(reference);
    const route = parseNodeReference(reference);
    if (route?.kind === "spec" && route.block === undefined) {
      into.add(buildDispatchReference({ key: route.key, kind: "issue" }));
    }
  };
  const node = (one: TreeNode): void => {
    for (const chip of [...one.chips, ...one.alsoUnder]) add(refs, chip.ref);
    for (const reference of citedReferences(nodeWords(one))) add(refs, reference);
    for (const reference of citedReferences(one.answer?.text ?? "")) add(refs, reference);
  };
  const tree = (one: TreeNode): void => {
    node(one);
    for (const child of one.children) tree(child);
  };
  return {
    node,
    refs: (declined = []) => {
      const all = new Set(refs);
      for (const ask of declined) {
        for (const reference of citedReferences(ask.resolution?.reason ?? "")) add(all, reference);
      }
      return [...all];
    },
    tree,
  };
}
