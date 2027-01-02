import { Property } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { IssueChild } from "../../../api/types";
import { pageSegmentBg, pageSegmentProgressBg } from "../../../theme/classes";
import { pageInkText, pageSegmentDoneBg } from "../../../theme/shell-classes";
import { NoValue } from "../details-leaves";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { rowMarks } from "./group-parts";

const MOST_SEGMENTS = 12;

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

function Segments({
  done,
  moving,
  total,
}: {
  done: number;
  moving: number;
  total: number;
}): ReactNode {
  return (
    <span aria-hidden="true" className="inline-flex w-12 shrink-0 gap-px">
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
  const done = childIssues.filter((child) => child.status === "done").length;
  const moving = childIssues.filter(
    (child) =>
      child.status === "in_progress" ||
      child.status === "testing" ||
      child.status === "needs_review"
  ).length;
  const subtree = childIssues.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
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
              childIssues.length,
              CONTROL_LABELS.children.toLowerCase(),
              CONTROL_LABELS.count_done,
            ].join(" ")}
            testId="issue-progress-children"
            total={childIssues.length}
          >
            <Segments done={done} moving={moving} total={childIssues.length} />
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
