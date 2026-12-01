import { chipLinesOf } from "./held-chip-lines";
import type { TreeNode } from "./issue-tree";
import type { FirstScreenOutline } from "./outline-first-screen";
import { type ThreadMark, threadMarks } from "./outline-thread-read";
import { type PresetView, presetView } from "./presets";
import { summaryIn } from "./spec-summary";
import { nodesInOrder } from "./tree-keys";

/**
 * What the outline's readers derive from a whole tree, worked out once for each tree: the view
 * `BodySlot` draws (`outlineView`), the thread marks (`threadMarksOf`) and the question that waits
 * on the reader (`waitingQuestionOf`) `IssueTree` reads of that view, and the held chip lines'
 * index (`held-chip-lines.tsx`' `chipLinesOf`). The last slice of a first screen's build works
 * each out for the whole tree before its publication (`prepareOutlineReads`, `useIssueTree.ts`'
 * `wholeSteps`), so the publication's render reads them and works none out.
 *
 * Each is held by the tree's list of children, with the root it was worked out from: the tree a
 * reader is handed is the built tree's root with the views spread over it (`useIssueTree.ts`'
 * `root`), and the view's root is that root with its children pruned (`presets.ts`'
 * `conversationView`), each holding the same list as the root it was made from, so the reader's
 * root finds what was worked out for the built one. A root of the same list is the same tree where
 * it has the same id, the one field of its own these read.
 */

/** No address names a node: the words filter's view keeps no node whatever its words. */
const NONE_NAMED: ReadonlySet<string> = new Set();

/** The views of each tree (`outlineView`), by its list of children: the root each was worked out
 *  from, and by the outline, the spec's slug and the words filter, the view. */
const views = new WeakMap<
  readonly TreeNode[],
  { readonly root: TreeNode; readonly views: Map<string, PresetView> }
>();

/**
 * The outline `BodySlot` draws of `root` as `outline`, under the words filter `filter`, with the
 * nodes of `named` kept whatever its words: Conversation's or Graph's view (`presetView`) of the
 * tree but the spec's summary callout (`summaryIn`, of the spec `specSlug`). Worked out once for
 * each tree where no address names a node (`views`); for a reader's root made from the root it was
 * worked out from, the view's root is that reader's root over the pruned children, as `presetView`
 * makes it.
 */
export function outlineView(
  root: TreeNode,
  outline: FirstScreenOutline,
  filter: string,
  named: ReadonlySet<string>,
  specSlug: string
): PresetView {
  const work = () => presetView(root, outline, filter, named, summaryIn(root, specSlug)?.id);
  if (named.size > 0) return work();
  const key = `${outline}\n${specSlug}\n${filter}`;
  let held = views.get(root.children);
  if (held === undefined || held.root.id !== root.id) {
    held = { root, views: new Map() };
    views.set(root.children, held);
  }
  const known = held.views.get(key);
  if (known === undefined) {
    const view = work();
    held.views.set(key, view);
    return view;
  }
  if (held.root === root) return known;
  return { ...known, root: { ...root, children: known.root.children, held: known.root.held } };
}

/** The thread marks of each tree (`threadMarksOf`), by its list of children, with the root's id. */
const marks = new WeakMap<
  readonly TreeNode[],
  { readonly id: string; readonly marks: ReadonlyMap<string, ThreadMark> }
>();

/** Each thread of `root` by the node that draws its newest write (`threadMarks`), worked out once
 *  for each tree (`marks`). */
export function threadMarksOf(root: TreeNode): ReadonlyMap<string, ThreadMark> {
  const known = marks.get(root.children);
  if (known !== undefined && known.id === root.id) return known.marks;
  const found = threadMarks(root);
  marks.set(root.children, { id: root.id, marks: found });
  return found;
}

/** The question that waits on the reader of each tree (`waitingQuestionOf`), by its list of
 *  children, with the root's id. */
const waiting = new WeakMap<
  readonly TreeNode[],
  { readonly id: string; readonly question: string | undefined }
>();

/** The first open question of `root` in the outline's order that waits on the reader, which the
 *  page opens on, worked out once for each tree (`waiting`). */
export function waitingQuestionOf(root: TreeNode): string | undefined {
  const known = waiting.get(root.children);
  if (known !== undefined && known.id === root.id) return known.question;
  const question = nodesInOrder(root).find((node) => node.type === "ask" && node.waiting)?.id;
  waiting.set(root.children, { id: root.id, question });
  return question;
}

/**
 * What the readers of the whole tree `root` derive from it, each a step for the last slice of a
 * first screen's build (`useIssueTree.ts`' `wholeSteps`): the held chip lines' index of the
 * Decisions view's tree `decisions` - the tree `IssueTreeOwnerProvider` holds the lines of, the
 * outline's own where no decision stands on a page not read yet - then the view `BodySlot` draws of
 * the tree as `outline`, with no address naming a node and no words filter, the summary of the
 * spec `specSlug` left out, and the thread marks and the waiting question `IssueTree` reads of
 * that view.
 */
export function prepareOutlineReads({
  decisions,
  outline,
  root,
  specSlug,
}: {
  readonly decisions: TreeNode;
  readonly outline: FirstScreenOutline;
  readonly root: TreeNode;
  readonly specSlug: string;
}): readonly (() => void)[] {
  let view: PresetView | undefined;
  const drawn = (): PresetView => {
    view ??= outlineView(root, outline, "", NONE_NAMED, specSlug);
    return view;
  };
  return [
    () => chipLinesOf(decisions),
    () => drawn(),
    () => threadMarksOf(drawn().root),
    () => waitingQuestionOf(drawn().root),
  ];
}
