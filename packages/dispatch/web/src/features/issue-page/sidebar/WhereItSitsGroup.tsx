import type { IssueDetails } from "@legion/contracts";
import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { ErrorText, PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useRef, useState } from "react";

import { referenceTargetsQuery } from "../../../api/queries";
import { ListMoreControl } from "../../../components/ShowMore";
import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { pressClearance, pressClearanceAround } from "../../../theme/shell-classes";
import { useFailedReadLine } from "../../conversation/failed-read-line";
import { DueDateControl, type DueDateControlFailure } from "../../issue/DueDateControl";
import { IssuePriorityLine } from "../../priorities/IssuePriorityLine";
import { buildDispatchReference } from "../../refs/routes";
import { BlockedByControl, IssueLine } from "../BlockedByControl";
import { DetailsErrorLine, useTitlesRetry } from "../details-error";
import { NoValue, useGroupListPages } from "../details-leaves";
import { blockedByControlName } from "../details-names";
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
import { closedStoppedNote, GROUP_TITLES, groupHeading, groupId, rowMarks } from "./group-parts";
import { OpensDetailsAt, OpensDetailsOnRefusal } from "./refusal-opens";
import { relationKeys, useRelationTitles } from "./relation-titles";

export const PARENT_ERROR_ID = "issue-parent-error";

const HEADING: RefObject<HTMLElement | null> = {
  get current() {
    return groupHeading("where");
  },
};

type HandOff = (left: HTMLElement) => HTMLElement | null | undefined;

function whereLinks(): HTMLElement[] {
  return [
    ...(document.getElementById(groupId("where"))?.querySelectorAll<HTMLElement>("a[href]") ?? []),
  ];
}

function TitlesFailedLine({ issue, to }: { issue: IssueDetails; to: HandOff }): ReactNode {
  const read = referenceTargetsQuery(
    [...new Set(relationKeys(issue))].map((key) => buildDispatchReference({ key, kind: "issue" }))
  );
  const titles = useQuery({ ...read, enabled: false });
  const retry = useTitlesRetry(titles, read.queryKey, to);
  const failed = useFailedReadLine("titles of these issues", read.queryKey, {
    data: titles.data,
    isFetching: titles.isFetching,
    refetch: retry.onRetry,
  });
  return failed === null ? null : <div ref={retry.retryRef}>{failed}</div>;
}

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
  const advancePages = useGroupListPages<HTMLDivElement>();
  const blockPages = useGroupListPages<HTMLDivElement>();
  const [blockedByEditing, setBlockedByEditing] = useState(false);
  const [blockedByDraft, setBlockedByDraft] = useState("");
  const blockedByWrite = useIssueBlockedBy(issue.key, () => setBlockedByEditing(false));
  const blockedByFailed =
    blockedByWrite.error !== undefined || blockedByWrite.unansweredLine !== undefined;
  const blocks = issue.blocks ?? [];
  const blocksRow = useRef<HTMLDivElement>(null);
  const parentRow = useRef<HTMLDivElement>(null);
  const blockedByRow = useRef<HTMLDivElement>(null);
  const blockers = neededIssues(issue);
  const toBlocks: HandOff = () =>
    firstUsable(
      ...(blocksRow.current?.querySelectorAll<HTMLElement>("a[href]") ?? []),
      ...whereLinks(),
      HEADING.current
    );
  const toParent: HandOff = () =>
    firstUsable(
      parentControl.current,
      ...(parentRow.current?.querySelectorAll<HTMLElement>("a[href]") ?? []),
      ...whereLinks(),
      HEADING.current
    );
  const toBlockedBy: HandOff = () =>
    firstUsable(
      blockedByRow.current?.querySelector<HTMLElement>(
        `button[aria-label="${CSS.escape(blockedByControlName(issue.key, blockers.length))}"]`
      ),
      ...(blockedByRow.current?.querySelectorAll<HTMLElement>("a[href]") ?? []),
      ...whereLinks(),
      HEADING.current
    );
  const titles = useRelationTitles(relationKeys(issue), reading);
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
        <div
          className="flex w-full min-w-0 flex-col items-start gap-1"
          data-testid="issue-advances"
          ref={advancePages.list}
        >
          <OpensDetailsOnRefusal row="advances">
            <IssuePriorityLine
              disabled={isClosed}
              inRow
              issue={issue}
              limit={advancePages.drawn}
              onAdd={advancePages.whole}
            />
          </OpensDetailsOnRefusal>
          <ListMoreControl
            more={advancePages.more(issue.advances?.length ?? 0, {
              entry: (index) => advancePages.list.current?.querySelectorAll("a[href]")[index],
            })}
          />
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.parent} marks={rowMarks(PROPERTY_LABELS.parent, "parent")}>
        <div
          className={`flex min-w-0 flex-col items-start gap-1 ${pressClearance} ${pressClearanceAround}`}
          ref={parentRow}
        >
          {issue.parent === null ? (
            <NoValue />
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
            <PaletteScope name="page">
              <p className="w-full" role="alert">
                <ErrorText id={PARENT_ERROR_ID}>
                  {closedStoppedNote(
                    { error: writes.fieldWrites.parent.error, isClosed },
                    "the new parent",
                    "parent"
                  ) ?? writes.parentError}
                </ErrorText>
              </p>
            </PaletteScope>
          ) : null}
          {issue.parent === null ? null : <TitlesFailedLine issue={issue} to={toParent} />}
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
          <NoValue />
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
        <div className="flex min-w-0 flex-col items-start gap-1" ref={blockedByRow}>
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
          {blockedByFailed ? <OpensDetailsAt row="blocked-by" /> : null}
          {blockers.length === 0 ? null : <TitlesFailedLine issue={issue} to={toBlockedBy} />}
        </div>
      </Property>
      <Property label={PROPERTY_LABELS.blocks} marks={rowMarks(PROPERTY_LABELS.blocks)}>
        <div className="contents" ref={blocksRow}>
          {blocks.length === 0 ? (
            <NoValue />
          ) : (
            <div className="flex w-full min-w-0 flex-col items-start gap-1" ref={blockPages.list}>
              {blocks.slice(0, blockPages.drawn).map((key) => (
                <IssueLine
                  issueKey={key}
                  key={key}
                  status={titles.statusOf(key)}
                  title={titles.titleOf(key)}
                />
              ))}
              <ListMoreControl more={blockPages.more(blocks.length)} />
            </div>
          )}
          {blocks.length === 0 ? null : <TitlesFailedLine issue={issue} to={toBlocks} />}
        </div>
      </Property>
    </PropertyGroup>
  );
}
