import type { IssueDetails } from "@legion/contracts";
import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { CappedGroup } from "../../../components/CappedGroup";
import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { pageFailedText } from "../../../theme/classes";
import { pressClearance } from "../../../theme/shell-classes";
import { DueDateControl, type DueDateControlFailure } from "../../issue/DueDateControl";
import { IssuePriorityLine } from "../../priorities/IssuePriorityLine";
import { BlockedByControl, IssueLine } from "../BlockedByControl";
import { DetailsErrorLine } from "../details-error";
import { detailsEditor, detailsOpener } from "../details-rows";
import { IssueFieldForms } from "../IssueFieldForms";
import { neededIssues } from "../needed-issues";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, DUE_DATE_REFUSALS, PROGRESS_NOUNS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { firstUsable } from "../usable-control";
import { useIssueBlockedBy } from "../useIssueBlockedBy";
import type { IssueHeaderWrites } from "../useIssueHeaderWrites";
import { ChildrenRows } from "./children-progress";
import {
  closedStoppedNote,
  GROUP_TITLES,
  groupHeading,
  groupId,
  NoneValue,
  rowMarks,
  useGroupMax,
} from "./group-parts";
import { OpensDetailsAt } from "./refusal-opens";
import { useRelationTitles } from "./relation-titles";

export const PARENT_ERROR_ID = "issue-parent-error";

const HEADING: RefObject<HTMLElement | null> = {
  get current() {
    return groupHeading("where");
  },
};

export function WhereItSitsGroup({
  editingParent,
  fold,
  isClosed,
  issue,
  onCloseEditor,
  onEditParent,
  parentControl,
  reading,
  writes,
}: {
  editingParent: boolean;
  fold: PropertyGroupFold;
  isClosed: boolean;
  issue: IssueDetails;
  onCloseEditor: () => void;
  onEditParent: () => void;
  parentControl: RefObject<HTMLButtonElement | null>;
  reading: boolean;
  writes: IssueHeaderWrites;
}): ReactNode {
  const max = useGroupMax();
  const [blockedByEditing, setBlockedByEditing] = useState(false);
  const [blockedByDraft, setBlockedByDraft] = useState("");
  const blockedByWrite = useIssueBlockedBy(issue.key, () => setBlockedByEditing(false));
  const blockers = neededIssues(issue);
  const blocks = issue.blocks ?? [];
  const blocksRow = useRef<HTMLDivElement>(null);
  const titles = useRelationTitles(
    [...(issue.parent === null ? [] : [issue.parent]), ...blockers, ...blocks],
    reading,
    () =>
      firstUsable(
        ...(blocksRow.current?.querySelectorAll<HTMLElement>("a[href]") ?? []),
        ...(document.getElementById(groupId("where"))?.querySelectorAll<HTMLElement>("a[href]") ??
          []),
        HEADING.current
      )
  );
  const dueDateValue = useRef<HTMLDivElement>(null);
  const dueDateRetry = useRetryHandOff(() =>
    firstUsable(
      dueDateValue.current?.querySelector<HTMLElement>("input"),
      ...(dueDateValue.current?.querySelectorAll<HTMLElement>("button") ?? []),
      HEADING.current
    )
  );
  const sayDueDateFailure = (failure: DueDateControlFailure): ReactNode => (
    <>
      <OpensDetailsAt row="due-date" />
      <DetailsErrorLine
        message={
          failure.words === undefined
            ? (closedStoppedNote(
                { error: failure.stopped, isClosed },
                `the due date of ${issue.key}`,
                "due date"
              ) ?? failure.message)
            : DUE_DATE_REFUSALS[failure.words]
        }
        onRetry={isClosed ? undefined : failure.retry}
        {...dueDateRetry}
      />
    </>
  );
  const tasks = issue.progress?.tasks;
  return (
    <PropertyGroup fold={fold} id={groupId("where")} title={GROUP_TITLES.where}>
      <Property
        label={PROPERTY_LABELS.advances}
        marks={rowMarks(PROPERTY_LABELS.advances, "advances")}
      >
        <div className="contents" data-testid="issue-advances">
          <IssuePriorityLine
            disabled={isClosed}
            inRow
            issue={issue}
            max={max}
            whileRefused={<OpensDetailsAt row="advances" />}
          />
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.parent} marks={rowMarks(PROPERTY_LABELS.parent, "parent")}>
        <div className={`flex min-w-0 flex-col items-start gap-1 ${pressClearance}`}>
          {issue.parent === null ? (
            <NoneValue />
          ) : (
            <IssueLine
              issueKey={issue.parent}
              status={titles.statusOf(issue.parent)}
              title={titles.titleOf(issue.parent)}
            />
          )}
          {isClosed || editingParent ? null : (
            <PaletteScope name="page">
              <TextButton
                aria-label={issue.parent === null ? undefined : CONTROL_LABELS.edit_parent}
                onClick={onEditParent}
                ref={parentControl}
                {...detailsOpener}
                {...pageChrome}
              >
                {issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit}
              </TextButton>
            </PaletteScope>
          )}
          {editingParent ? (
            <div className="contents" {...detailsEditor}>
              <IssueFieldForms
                field="parent"
                isClosed={isClosed}
                issue={issue}
                onClose={onCloseEditor}
                writes={writes}
              />
            </div>
          ) : null}
          {writes.parentSaveFailed ? <OpensDetailsAt row="parent" /> : null}
          {writes.parentSaveFailed ? (
            <p className={`w-full text-sm ${pageFailedText}`} id={PARENT_ERROR_ID} role="alert">
              {closedStoppedNote(
                { error: writes.fieldWrites.parent.error, isClosed },
                "the new parent",
                "parent"
              ) ?? writes.parentError}
            </p>
          ) : null}
        </div>
      </Property>
      <ChildrenRows childIssues={issue.children ?? []} />
      <Property
        label={PROPERTY_LABELS.due_date}
        marks={rowMarks(PROPERTY_LABELS.due_date, "due-date")}
      >
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1" ref={dueDateValue}>
          <DueDateControl disabled={isClosed} dueDate={issue.due_date} inRow issueKey={issue.key}>
            {sayDueDateFailure}
          </DueDateControl>
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.tasks} marks={rowMarks(PROPERTY_LABELS.tasks)}>
        {tasks === null || tasks === undefined ? (
          <NoneValue />
        ) : (
          <span data-testid="issue-progress-tasks" {...pageChrome}>
            <span {...authorText}>
              {tasks.done}/{tasks.total}
            </span>{" "}
            {tasks.total === 1 ? PROGRESS_NOUNS.task : PROGRESS_NOUNS.tasks}
          </span>
        )}
      </Property>
      <Property
        label={PROPERTY_LABELS.blocked_by}
        marks={rowMarks(PROPERTY_LABELS.blocked_by, "blocked-by")}
      >
        <div className="flex min-w-0 flex-col items-start gap-1">
          <BlockedByControl
            draft={blockedByDraft}
            editing={blockedByEditing}
            focusFallback={HEADING}
            issue={issue}
            onDraft={setBlockedByDraft}
            onEditing={setBlockedByEditing}
            statusOf={titles.statusOf}
            titleOf={titles.titleOf}
            write={blockedByWrite}
          />
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.blocks} marks={rowMarks(PROPERTY_LABELS.blocks)}>
        <div className="contents" ref={blocksRow}>
          {blocks.length === 0 ? (
            <NoneValue />
          ) : (
            <CappedGroup
              className="flex w-full min-w-0 flex-col items-start gap-1"
              label={PROPERTY_LABELS.blocks.toLowerCase()}
              max={max}
              name="blocks"
            >
              {blocks.map((key) => (
                <IssueLine
                  issueKey={key}
                  key={key}
                  status={titles.statusOf(key)}
                  title={titles.titleOf(key)}
                />
              ))}
            </CappedGroup>
          )}
          {titles.failedLine}
        </div>
      </Property>
    </PropertyGroup>
  );
}
