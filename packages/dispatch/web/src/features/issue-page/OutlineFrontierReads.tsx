import { Fragment, type ReactNode, useMemo } from "react";

import { primarySpec } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";
import { AgentNameReads } from "../refs/agent-name-reads";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { PublishedReferenceNames } from "../refs/reference-names";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { useMediaQuery } from "../shell/useDialog";
import { namedBy, useAddressTarget } from "./address-target";
import { issueAsks } from "./agents-only";
import { HistoryDetailsReads } from "./history-details-reads";
import { type HistoryThread, historyLanding, historyThreadsDownTo } from "./history-threads";
import type { IssueAddress } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { useNodeLine } from "./node-line-reads";
import { OutlineRowsReads } from "./OutlineRowsReads";
import { useOutlineReads } from "./outline-reads";
import { drawnOutlineRows, openingScopeKey, ZOOMED_TREE_QUERY } from "./outline-scope";
import { isFilter, presetView } from "./presets";
import { specSummary } from "./spec-summary";
import { DRAWN_LEVELS, NARROW_LEVELS, NOTHING_OPENED, pathTo } from "./tree-fold";
import { everythingOpened } from "./tree-keys";

function PlanLineReads({ node }: { readonly node: TreeNode }): ReactNode {
  return useNodeLine(node, { surface: "plan-task-line" }).reads;
}

/** No thread of the history: the one empty list, so an address that names none of its turns
 *  costs its readers no render of their own. */
const NO_THREADS: readonly HistoryThread[] = [];

/** What Details' history draws of each turn of `threads` (`history-entries.tsx`'s `Turn`): its
 *  author, who deleted it where it is deleted (`DeletedLine`), and else what its words cite. */
function HistoryTurnsReads({
  issueKey,
  threads,
}: {
  readonly issueKey: string;
  readonly threads: readonly HistoryThread[];
}): ReactNode {
  return threads
    .flatMap((thread) => [thread.root, ...thread.replies])
    .map((turn) => (
      <Fragment key={turn.id}>
        <AgentNameReads actors={[turn.author, turn.deleted?.by ?? undefined]} />
        {turn.deleted === null ? (
          <MarkdownBodyNames
            markdown={turn.body}
            source={textSourceOf(turn.kind, turn.id, issueKey)}
            taskComments={WHOLE_TEXT}
            tree={turn.bodyTree}
            wholeText
          />
        ) : null}
      </Fragment>
    ));
}

/** The same preset, address path, frontier and text readers before IssueTree's code arrives. */
export function OutlineFrontierReads({
  address,
  issue,
}: {
  readonly address: IssueAddress;
  readonly issue: IssueDetails;
}): ReactNode {
  const { failed, published, reads, readsHeld, readsSettled, root } = useOutlineReads(issue);
  const addressed = useAddressTarget(root, address);
  const { asks, comments, messages } = reads;
  const openAsks = issue.open_asks;
  // A turn of a thread the history holds is no node of the tree. Where the stage draws the
  // outline for the address - no filter's view, which is drawn in its place first
  // (`slots/stage.tsx`) - the outline lands on the turn's nearest drawn ancestor once every read
  // the tree is built from has answered, and Details opens its history at the turn
  // (`slots/body.tsx`, `details-more.tsx`): by the one rule both read (`historyLanding`).
  const landsInHistory = readsHeld && addressed.reveal === undefined && !isFilter(address.preset);
  const history = useMemo(
    () =>
      landsInHistory
        ? historyLanding(root, addressed.target, { asks, comments, messages }, openAsks)
        : undefined,
    [addressed.target, asks, comments, landsInHistory, messages, openAsks, root]
  );
  const ancestor = history?.ancestor;
  const ancestorNamed = useMemo(
    () => (ancestor === undefined ? undefined : namedBy(ancestor)),
    [ancestor]
  );
  const turn = history?.id;
  const threads = useMemo(
    () =>
      turn === undefined
        ? NO_THREADS
        : historyThreadsDownTo(comments, messages, issueAsks(openAsks, asks), turn),
    [asks, comments, messages, openAsks, turn]
  );
  const named = ancestorNamed ?? addressed.named;
  const reveal = ancestor ?? addressed.reveal;
  const spec = primarySpec(issue)?.slug;
  const memo = useMemo(() => specSummary(root, spec ?? "")?.id, [root, spec]);
  const view = useMemo(
    () => presetView(root, address.preset, address.filter, named, memo),
    [address.filter, address.preset, memo, named, root]
  );
  const zoomed = useMediaQuery(ZOOMED_TREE_QUERY) && view.rootRow;
  if (readsHeld && address.target !== undefined && reveal === undefined) return null;
  if (address.preset === "plan") {
    return (
      <PublishedReferenceNames published={published}>
        {view.root.children.map((node) => (
          <PlanLineReads key={node.id} node={node} />
        ))}
      </PublishedReferenceNames>
    );
  }
  const filtered = view.filtering
    ? { ...everythingOpened(view.root), closed: NOTHING_OPENED.closed }
    : NOTHING_OPENED;
  const path = reveal ?? [];
  const ids = path.map((node) => node.id);
  const opened =
    ids.length === 0
      ? filtered
      : {
          branches: new Set([...filtered.branches, ...ids]),
          closed: filtered.closed,
          deeper: new Set([...filtered.deeper, ...ids]),
        };
  const target = path.at(-1);
  const on = target === undefined ? view.root.id : (path.at(-2) ?? view.root).id;
  const rootedPath =
    zoomed && on !== view.root.id ? (pathTo(view.root, on) ?? [view.root]) : [view.root];
  const rooted = rootedPath.at(-1) ?? view.root;
  const rows = drawnOutlineRows(
    rooted,
    opened,
    rootedPath.slice(0, -1).map((node) => node.id),
    zoomed ? NARROW_LEVELS : DRAWN_LEVELS,
    view.root.id
  );
  const failedRow = failed.some((read) => read.bringsQuestions || read.placesRows);
  const initialBody = readsSettled
    ? openingScopeKey(view.root, rows, reveal, view.rootRow, failedRow)
    : undefined;
  return (
    <>
      <PublishedReferenceNames published={published}>
        <OutlineRowsReads initialBody={initialBody} rows={rows} />
      </PublishedReferenceNames>
      {turn === undefined ? null : <HistoryDetailsReads issueKey={issue.key} key={issue.key} />}
      {/* Details' history reads its names outside the outline's published names, as it is drawn
          outside the tree. */}
      <HistoryTurnsReads issueKey={issue.key} threads={threads} />
    </>
  );
}
