import { Property } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { IssueChild } from "../../../api/types";
import { pageSegmentBg, pageSegmentProgressBg } from "../../../theme/classes";
import { pageInkText, pageSegmentDoneBg } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { rowMarks } from "./group-parts";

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

export function Segments({
  className = "w-12",
  done,
  moving,
  total,
}: {
  className?: string;
  done: number;
  moving: number;
  total: number;
}): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex shrink-0 gap-px ${className}`}
      data-children-bar=""
    >
      {total > MOST_SEGMENTS ? (
        <span className={`relative block h-2 flex-1 overflow-hidden rounded-full ${pageSegmentBg}`}>
          <span
            className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
            style={{ width: `${(100 * done) / total}%` }}
          />
        </span>
      ) : (
        Array.from({ length: total }, (_, index) => (
          <span
            className={`block h-2 flex-1 rounded-full ${
              index < done
                ? pageSegmentDoneBg
                : index < done + moving
                  ? pageSegmentProgressBg
                  : pageSegmentBg
            }`}
            // biome-ignore lint/suspicious/noArrayIndexKey: a segment is its place in the bar
            key={index}
          />
        ))
      )}
    </span>
  );
}

function Count({
  done,
  name,
  testId,
  total,
  children,
}: {
  done: number;
  name: string;
  testId: string;
  total: number;
  children: ReactNode;
}): ReactNode {
  return (
    <span
      aria-label={name}
      className={`inline-flex items-center gap-2 ${pageInkText}`}
      data-testid={testId}
      role="img"
      {...pageChrome}
    >
      {children}
      <span>
        <span {...authorText}>{done}</span> {CONTROL_LABELS.count_of}{" "}
        <span {...authorText}>{total}</span> {CONTROL_LABELS.count_done}
      </span>
    </span>
  );
}

export function ChildrenRows({ childIssues }: { childIssues: readonly IssueChild[] }): ReactNode {
  if (childIssues.length === 0) return null;
  const { done, moving, subtree, total } = childrenCounts(childIssues);
  return (
    <>
      <Property label={CONTROL_LABELS.children} marks={rowMarks(CONTROL_LABELS.children)}>
        <Count
          done={done}
          name={[
            done,
            CONTROL_LABELS.count_of,
            total,
            CONTROL_LABELS.children.toLowerCase(),
            CONTROL_LABELS.count_done,
          ].join(" ")}
          testId="issue-progress-children"
          total={total}
        >
          <Segments done={done} moving={moving} total={total} />
        </Count>
      </Property>
      <Property label={CONTROL_LABELS.whole_tree} marks={rowMarks(CONTROL_LABELS.whole_tree)}>
        <Count
          done={subtree.done}
          name={[
            subtree.done,
            CONTROL_LABELS.count_of,
            subtree.total,
            CONTROL_LABELS.count_of,
            CONTROL_LABELS.whole_tree.toLowerCase(),
            CONTROL_LABELS.count_done,
          ].join(" ")}
          testId="issue-progress-subtree"
          total={subtree.total}
        >
          <Segments done={subtree.done} moving={0} total={Math.max(subtree.total, 1)} />
        </Count>
      </Property>
    </>
  );
}
