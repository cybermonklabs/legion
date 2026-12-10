import type { ReactNode } from "react";

import type { IssueChild } from "../../api/types";
import { pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import { pageInkText, pageMutedText, pageSegmentDoneBg } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

/** How many segments the bar draws one child each before it is one bar instead: past this the
 *  segments, sharing the bar's 48 px at 760 px and below with a 2 px gap between each two, are
 *  each under 2 px wide, too narrow to tell one child from the next. */
const MOST_SEGMENTS = 12;

/**
 * The children's progress (the prototype's `.kids-prog`): the direct children done of
 * total, the bar, and the whole subtree done of total, each count with its label, because the
 * two numbers differ and a reader cannot tell which is which from the numbers alone. An issue
 * with no children draws none of it. The header's properties line draws it
 * (`IssuePropertiesRow.tsx`), and so does the head of the body's children section, folded or
 * open (`outline/ChildrenSection.tsx`, R17.24-25): one component, so the two never disagree.
 *
 * Each count draws "Children 3 of 24" and "All issues under it 3 of 24", with no "done" at any
 * width, and carries its whole sentence as its name, "3 of 24 children done", for a reader who
 * hears it; the bar is 48 px wide at 760 px and below and 64 px above, whatever the number of
 * children: up to `MOST_SEGMENTS` children share it as one segment each, and past that it is one
 * bar filled to the share done. That keeps the line of a large root - 24 children, a gated step
 * waiting on the reader, 20 labels - inside the header's height limits.
 */
export function ChildrenProgress({
  childIssues,
}: {
  childIssues: readonly IssueChild[];
}): ReactNode {
  if (childIssues.length === 0) return null;
  const done = childIssues.filter((child) => child.status === "done").length;
  const subtree = childIssues.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  const moving = childIssues.filter(
    (child) =>
      child.status === "in_progress" ||
      child.status === "testing" ||
      child.status === "needs_review"
  ).length;
  // The words a reader hears, in the order a sentence reads them; the drawn words lead with
  // the label, as the line does, and leave "done" to this name.
  const childrenName = [
    done,
    CONTROL_LABELS.count_of,
    childIssues.length,
    CONTROL_LABELS.children.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  const subtreeName = [
    subtree.done,
    CONTROL_LABELS.count_of,
    subtree.total,
    CONTROL_LABELS.count_of,
    CONTROL_LABELS.whole_tree.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  return (
    // Two items from 761 px up; at 760 px and below one item, the direct count, the bar, then
    // the whole tree's count, so the line wraps around it rather than between the two, and the
    // item wraps inside itself only where a line is narrower than it, as at 320 px.
    <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5 min-[761px]:contents">
      {/* `role="img"`: a span's own name is not read, and an image's is, in place of what it
          draws, so the count is heard once, whole. */}
      <span
        aria-label={childrenName}
        className={`inline-flex shrink-0 items-center gap-2 font-medium ${pageInkText}`}
        data-testid="issue-progress-children"
        role="img"
        {...pageChrome}
      >
        <span>
          {CONTROL_LABELS.children} <span {...authorText}>{done}</span> {CONTROL_LABELS.count_of}{" "}
          <span {...authorText}>{childIssues.length}</span>
        </span>
        <span aria-hidden="true" className="inline-flex w-12 shrink-0 gap-0.5 min-[761px]:w-16">
          {childIssues.length > MOST_SEGMENTS ? (
            <span
              className={`relative block h-2 flex-1 overflow-hidden rounded-sm ${pageSegmentBg}`}
            >
              <span
                className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
                style={{ width: `${(100 * done) / childIssues.length}%` }}
              />
            </span>
          ) : (
            childIssues.map((child, index) => (
              <span
                className={`block h-2 flex-1 rounded-sm ${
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
      </span>
      <span
        aria-label={subtreeName}
        className={`shrink-0 text-xs leading-5 ${pageMutedText}`}
        data-testid="issue-progress-subtree"
        role="img"
        {...pageChrome}
      >
        {CONTROL_LABELS.whole_tree} <span {...authorText}>{subtree.done}</span>{" "}
        {CONTROL_LABELS.count_of} <span {...authorText}>{subtree.total}</span>
      </span>
    </span>
  );
}
