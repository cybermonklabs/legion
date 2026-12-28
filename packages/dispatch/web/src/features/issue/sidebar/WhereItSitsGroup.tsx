import type { ReactNode } from "react";

import type { IssueDetails } from "../../../api/types";
import { pageFailedText, pageSegmentBg } from "../../../theme/classes";
import { pageSegmentDoneBg, textSecondaryOnSurface } from "../../../theme/shell-classes";
import { PROPERTY_LABELS as SHARED_PROPERTY_LABELS } from "../../issue-page/property-labels";
import { IssuePriorityLine } from "../../priorities/IssuePriorityLine";
import { SendStoppedError } from "../../writes/keyed-write";
import { BlockedByControl, IssueKeyList } from "../BlockedByControl";
import { DueDateControl, type DueDateControlFailure } from "../DueDateControl";
import { IssueParentDetails } from "../IssueHeaderForms";
import { EmptyValue, SidebarGroup, SidebarRow } from "../IssueSidebar";
import { SHARED_PROGRESS_NOUNS } from "../shared-page-words";
import { closedStoppedNote } from "../stopped-notes";
import type { SidebarBlockedBy } from "../useIssueBlockedBy";
import type { IssueDrafts } from "../useIssueDrafts";
import { IssueRelationRows } from "./IssueRelationRows";
import type { IssueFieldSave } from "./IssueSidebarGroups";

/** The id of the Parent row's line that says why Dispatch refused a parent, which today's header
 *  carries on the line it says that refusal in (`IssueHeader.tsx`). */
export const PARENT_ERROR_ID = "issue-parent-error";

/** What is done of a count, as both rows of "Where it sits" draw it (the design's 11.2, and
 *  Part 5's 21.2 rules 4 and 6; step 9's review, fix 12): the bar, then "N of M done". The two
 *  rows drew one form each - Children "N/M children" with a bar, and All under it the words
 *  with no bar - where the design gives them one. The bar's fill is the page's passed green,
 *  never the blue of the application's own bar (fix 32), and its track the page's hair. */
function ProgressValue({
  done,
  marks,
  total,
}: {
  done: number;
  /** What the rows that read this value find it by: a `data-` mark of the row's own. */
  marks: Record<string, string>;
  total: number;
}): ReactNode {
  return (
    <span
      className={`inline-flex min-w-0 items-center gap-2 text-xs ${textSecondaryOnSurface}`}
      {...marks}
    >
      <span
        aria-hidden="true"
        className={`h-1.5 w-16 shrink-0 overflow-hidden rounded-full ${pageSegmentBg}`}
      >
        <span
          className={`block h-full rounded-full ${pageSegmentDoneBg}`}
          style={{ width: `${total === 0 ? 0 : (100 * done) / total}%` }}
        />
      </span>
      <span className="whitespace-nowrap">{`${done} of ${total} done`}</span>
    </span>
  );
}

/**
 * The sidebar's "Where it sits" group (the design's Part 2, 11.2): the priorities the issue
 * advances, its parent, its children and everything under it, its due date, its spec's tasks,
 * and the issues it is blocked by and blocks.
 */
export function WhereItSitsGroup({
  blockedBy,
  drafts,
  fieldSave,
  isClosed,
  issue,
  listMax,
  onParentEditing,
  parentEditing,
  saving,
  sayDueDateFailure,
}: {
  /** The Blocked by row's editor, which the page holds (`IssueSidebarGroups`); without it the
   *  row draws the issues the issue waits on and no control. */
  blockedBy: SidebarBlockedBy | undefined;
  drafts: IssueDrafts;
  /** The page's one write of the issue's fields, whose refusal of the parent this group says at
   *  the Parent row (`IssueSidebarGroups`). */
  fieldSave: IssueFieldSave | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  /** How many issues each list shows before its "+N": 10, and 3 on a phone. */
  listMax: number;
  onParentEditing: (editing: boolean) => void;
  parentEditing: boolean;
  saving: boolean;
  /** Says a refused due date in the row's own line, where the page says it here. */
  sayDueDateFailure: ((failure: DueDateControlFailure) => ReactNode) | undefined;
}): ReactNode {
  // What the issue blocks, and every issue under it, read from the issue read itself: its
  // `blocks`, and the subtree counts each of its children carries (the design's Part 2, 11.2,
  // "Where it sits"; no read of its own).
  const children = issue.children ?? [];
  const underIt = children.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  const tasks = issue.progress?.tasks ?? null;
  return (
    <SidebarGroup title="Where it sits">
      <SidebarRow label={SHARED_PROPERTY_LABELS.advances}>
        {/* The row draws the label, so the line draws none of its own, wraps rather than
            cutting a title, and says "Add a priority" on its trigger while the issue advances
            none: the sidebar raises no tooltip that could say what a bare "+" does. */}
        <IssuePriorityLine disabled={isClosed} inRow issue={issue} listMax={listMax} />
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.parent}>
        <IssueParentDetails
          drafts={drafts}
          editing={parentEditing}
          isClosed={isClosed}
          onCancel={() => {
            drafts.discardParent();
            onParentEditing(false);
          }}
          onEditingChange={onParentEditing}
          parent={issue.parent}
          project={issue.project}
          saving={saving}
        />
        {fieldSave?.parentSaveFailed === true ? (
          <p className={`w-full text-sm ${pageFailedText}`} id={PARENT_ERROR_ID} role="alert">
            {/* On a closed issue the row draws no control that saves a parent, so a save the
                reader stopped says the issue is closed rather than offer that save, as the
                route's and the repository's lines do. */}
            {closedStoppedNote(
              { isClosed, stopped: fieldSave.updateIssue.error instanceof SendStoppedError },
              "the new parent",
              "parent"
            ) ?? fieldSave.parentError}
          </p>
        ) : null}
      </SidebarRow>
      {/* An issue with no child says "None", as its neighbours do, rather than draw a bar of
          nothing done out of nothing (the design's 11.2, "Every group shows even when a value
          is empty"; step 9's review, fix 29). A read that counts none and a read that carries
          no count say the same thing to a reader. */}
      <IssueRelationRows issue={issue} />
      <SidebarRow label="Children">
        {issue.progress?.children == null || issue.progress.children.total === 0 ? (
          <EmptyValue>None</EmptyValue>
        ) : (
          <ProgressValue
            done={issue.progress.children.done}
            marks={{ "data-sidebar-children": "" }}
            total={issue.progress.children.total}
          />
        )}
      </SidebarRow>
      <SidebarRow label="All under it">
        {children.length === 0 ? (
          <EmptyValue>None</EmptyValue>
        ) : (
          <ProgressValue
            done={underIt.done}
            marks={{ "data-sidebar-under-it": "" }}
            total={underIt.total}
          />
        )}
      </SidebarRow>
      {/* The day the issue is due, beside the children's progress: the row draws the day, or
          None, as text whose press opens the date box, and on a closed issue the text alone
          (the design's 11.2; `main`'s row of Details, which this sidebar stands in place of). */}
      <SidebarRow label={SHARED_PROPERTY_LABELS.due_date}>
        <DueDateControl
          disabled={isClosed}
          dueDate={issue.due_date ?? null}
          inRow
          issueKey={issue.key}
          sayFailure={sayDueDateFailure}
        />
      </SidebarRow>
      {/* The checklist of the issue's spec, its Markdown task list, where it has one. */}
      <SidebarRow label={SHARED_PROPERTY_LABELS.tasks}>
        {tasks === null ? (
          <EmptyValue>None</EmptyValue>
        ) : (
          <span data-sidebar-tasks="">{`${tasks.done} of ${tasks.total} ${SHARED_PROGRESS_NOUNS.tasks}`}</span>
        )}
      </SidebarRow>
      {/* Blocked by and Blocks draw each issue by its status, key, status word and title, 10
          then "+N" (the design's Part 2, 11.2; root R13, "what blocks it and what it blocks
          with each blocker's title"). */}
      <SidebarRow label={SHARED_PROPERTY_LABELS.blocked_by}>
        {blockedBy === undefined ? (
          <IssueKeyList
            issueKeys={issue.blocked_by ?? []}
            label="blockers"
            max={listMax}
            name="blocked-by"
          />
        ) : (
          <BlockedByControl
            draft={blockedBy.draft}
            editing={blockedBy.editing}
            issue={issue}
            listMax={listMax}
            onDraft={blockedBy.onDraft}
            onEditing={blockedBy.onEditing}
            write={blockedBy.write}
          />
        )}
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.blocks}>
        <IssueKeyList
          issueKeys={issue.blocks ?? []}
          label="blocked issues"
          max={listMax}
          name="blocks"
        />
      </SidebarRow>
    </SidebarGroup>
  );
}
