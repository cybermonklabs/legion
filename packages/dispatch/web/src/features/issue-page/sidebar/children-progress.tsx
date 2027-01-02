import type { IssueChild } from "@legion/contracts";
import { Property } from "@legion/design/compositions";
import type { ReactNode } from "react";
import { pageSegmentBg, pageSegmentProgressBg } from "../../../theme/classes";
import { pageInkText, pageSegmentDoneBg } from "../../../theme/shell-classes";
import { NoValue } from "../details-leaves";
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

function segmentsOf(done: number, moving: number, total: number): { key: string; tone: string }[] {
  const doneCount = Math.max(0, Math.min(done, total));
  const movingCount = Math.max(0, Math.min(done + moving, total) - doneCount);
  return [
    { count: doneCount, state: "done", tone: pageSegmentDoneBg },
    { count: movingCount, state: "moving", tone: pageSegmentProgressBg },
    { count: total - doneCount - movingCount, state: "open", tone: pageSegmentBg },
  ].flatMap(({ count, state, tone }) =>
    Array.from({ length: Math.max(0, count) }, (_, place) => ({ key: `${state}-${place}`, tone }))
  );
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
        segmentsOf(done, moving, total).map(({ key, tone }) => (
          <span className={`block h-2 flex-1 rounded-full ${tone}`} key={key} />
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
  const { done, moving, subtree, total } = childrenCounts(childIssues);
  return (
    <>
      <Property label={CONTROL_LABELS.children} marks={rowMarks(CONTROL_LABELS.children)}>
        {childIssues.length === 0 ? (
          <NoValue />
        ) : (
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
        )}
      </Property>
      <Property label={CONTROL_LABELS.whole_tree} marks={rowMarks(CONTROL_LABELS.whole_tree)}>
        {childIssues.length === 0 ? (
          <NoValue />
        ) : (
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
        )}
      </Property>
    </>
  );
}
