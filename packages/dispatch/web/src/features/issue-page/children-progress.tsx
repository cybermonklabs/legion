import type { ReactNode } from "react";

import type { IssueChild } from "../../api/types";
import { pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import { pageInkText, pageMutedText, pageSegmentDoneBg } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

const MOST_SEGMENTS = 12;

export interface ChildrenCounts {
  readonly done: number;
  readonly moving: number;
  readonly subtree: { readonly done: number; readonly total: number };
  readonly total: number;
}

export function childrenCounts(childIssues: readonly IssueChild[]): ChildrenCounts {
  return {
    done: childIssues.filter((child) => child.status === "done").length,
    moving: childIssues.filter(
      (child) =>
        child.status === "in_progress" ||
        child.status === "testing" ||
        child.status === "needs_review"
    ).length,
    subtree: childIssues.reduce(
      (sum, child) => ({
        done: sum.done + child.subtree_done,
        total: sum.total + child.subtree_total,
      }),
      { done: 0, total: 0 }
    ),
    total: childIssues.length,
  };
}

export function ChildrenBar({
  childIssues,
  counts,
}: {
  childIssues: readonly IssueChild[];
  counts: ChildrenCounts;
}): ReactNode {
  const { done, moving } = counts;
  return (
    <span
      aria-hidden="true"
      className="inline-flex w-12 shrink-0 gap-px min-[761px]:w-16"
      data-children-bar=""
    >
      {childIssues.length > MOST_SEGMENTS ? (
        <span className={`relative block h-2 flex-1 overflow-hidden rounded-full ${pageSegmentBg}`}>
          <span
            className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
            style={{ width: `${(100 * done) / childIssues.length}%` }}
          />
        </span>
      ) : (
        childIssues.map((child, index) => (
          <span
            className={`block h-2 flex-1 rounded-full ${
              index < done
                ? pageSegmentDoneBg
                : index < done + moving
                  ? pageSegmentProgressBg
                  : pageSegmentBg
            }`}
            key={child.key}
          />
        ))
      )}
    </span>
  );
}

export function SubtreeCount({ counts }: { counts: ChildrenCounts }): ReactNode {
  return (
    <>
      {CONTROL_LABELS.whole_tree} <span {...authorText}>{counts.subtree.done}</span>{" "}
      {CONTROL_LABELS.count_of} <span {...authorText}>{counts.subtree.total}</span>
    </>
  );
}

export function ChildrenCount({ counts }: { counts: ChildrenCounts }): ReactNode {
  return (
    <>
      {CONTROL_LABELS.children} <span {...authorText}>{counts.done}</span> {CONTROL_LABELS.count_of}{" "}
      <span {...authorText}>{counts.total}</span>
    </>
  );
}

export function ChildrenProgress({
  childIssues,
}: {
  childIssues: readonly IssueChild[];
}): ReactNode {
  if (childIssues.length === 0) return null;
  const counts = childrenCounts(childIssues);
  const childrenName = [
    counts.done,
    CONTROL_LABELS.count_of,
    counts.total,
    CONTROL_LABELS.children.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  const subtreeName = [
    counts.subtree.done,
    CONTROL_LABELS.count_of,
    counts.subtree.total,
    CONTROL_LABELS.count_of,
    CONTROL_LABELS.whole_tree.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  return (
    <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 min-[761px]:contents any-pointer-coarse:-my-1">
      <span
        aria-label={childrenName}
        className={`inline-flex shrink-0 items-center gap-2 font-medium ${pageInkText}`}
        data-testid="issue-progress-children"
        role="img"
        {...pageChrome}
      >
        <span>
          <ChildrenCount counts={counts} />
        </span>
        <ChildrenBar childIssues={childIssues} counts={counts} />
      </span>
      <span
        aria-label={subtreeName}
        className={`shrink-0 text-xs ${pageMutedText}`}
        data-testid="issue-progress-subtree"
        role="img"
        {...pageChrome}
      >
        <SubtreeCount counts={counts} />
      </span>
    </span>
  );
}
