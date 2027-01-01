import { type ReactNode, useRef, useState } from "react";

import type { Artifact, IssueDetails, UserIssueState } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { pageFailedText, pagePaperBg } from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  pageInkText,
  pageMutedText,
} from "../../theme/shell-classes";
import { IssueStatusNotes } from "../issue/parent-status/IssueStatusNotes";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { SendStoppedError, stoppedWriteNote, writeFailure } from "../writes/keyed-write";
import { chipOfLostAction } from "./approval-chip-box";
import { standingDetailsControl } from "./DetailsControl";
import { type FocusFallback, useFocusKeeper } from "./focus-keeper";
import { ISSUE_ACTIONS_BUTTON, type IssueAction } from "./IssueActionsMenu";
import type { IssueField } from "./IssueFieldForms";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { IssuePropertiesRow } from "./IssuePropertiesRow";
import { EDIT_TITLE_BUTTON, IssueTitleRow } from "./IssueTitleRow";
import { useIdentityBlock } from "./identity-block";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { type IssueHeaderWrites, statusPickOnly } from "./useIssueHeaderWrites";
import { useIssuePalette } from "./useIssuePalette";

const HEADER_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  chipOfLostAction,
  standingDetailsControl,
  ({ root }) => root.querySelector<HTMLElement>(ISSUE_ACTIONS_BUTTON),
  ({ root }) => root.querySelector<HTMLElement>(EDIT_TITLE_BUTTON),
];

export function IssueHeader({
  documentArtifact,
  isClosed,
  issue,
  onOpenField,
  onOpenLabels,
  priorityWrite,
  state,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  onOpenField: (field: IssueField) => void;
  onOpenLabels: () => void;
  priorityWrite: IssuePriorityWrite;
  state: UserIssueState;
  writes: IssueHeaderWrites;
}): ReactNode {
  const { drafts, pendingStatus, updateIssue } = writes;
  const block = useRef<HTMLDivElement | null>(null);
  const { condensed, scrolled } = useIdentityBlock(block);
  const header = useRef<HTMLElement | null>(null);
  useFocusKeeper(header, HEADER_FOCUS_FALLBACKS);
  useIssuePalette({
    isClosed,
    priorityWrite,
    requestStatus: writes.requestStatus,
    saving: updateIssue.isPending,
  });

  const actions: IssueAction[] = [
    {
      disabled: writes.pin.isPending,
      id: "pin",
      run: writes.togglePin,
      text: state.pinned ? CONTROL_LABELS.unpin_issue : CONTROL_LABELS.pin_issue,
    },
    isClosed
      ? {
          disabled: updateIssue.isPending,
          id: "reopen",
          run: () => writes.requestStatus("backlog"),
          text:
            pendingStatus === "backlog"
              ? ANSWER_LINES.saving_reopen
              : CONTROL_LABELS.reopen_into_backlog,
        }
      : {
          disabled: updateIssue.isPending,
          id: "close",
          run: () => writes.requestStatus("done"),
          text: pendingStatus === "done" ? ANSWER_LINES.saving_close : CONTROL_LABELS.close_issue,
        },
    {
      id: "parent",
      opensField: true,
      refused: isClosed ? STATE_LINES.closed : undefined,
      run: () => onOpenField("parent"),
      text: issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit_parent,
    },
  ];

  const issueRefused =
    updateIssue.isError &&
    !statusPickOnly(updateIssue.variables?.input) &&
    !writes.parentSaveFailed;
  const pinFailure = writeFailure(
    writes.pin,
    "the pin status",
    "saved",
    "Could not save pin status."
  );

  return (
    <header
      className="contents"
      data-condensed={condensed ? "true" : "false"}
      data-issue-header=""
      data-testid="issue-header"
      ref={header}
    >
      {}
      <div
        // biome-ignore lint/plugin/literal-style: the title's line and shade lie over the head of the Spec view, which sticks under it on the design's layer for a bar of the page (15)
        className={`z-20 flex min-w-0 flex-col px-3 pt-2 pb-1 min-[761px]:sticky min-[761px]:top-0 min-[761px]:px-6 min-[761px]:pb-0 ${pagePaperBg} ${pageInkText} ${
          condensed
            ? "shadow-[0_1px_0_var(--color-page-line),0_6px_14px_var(--color-header-shadow)]"
            : scrolled
              ? "shadow-[0_1px_0_var(--color-page-line)]"
              : ""
        }`}
        data-identity-block=""
        ref={block}
      >
        {isClosed ? (
          <p
            className={`mb-1 rounded-lg border px-3 py-1 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
            {...pageChrome}
          >
            {STATE_LINES.closed}
          </p>
        ) : null}
        <IssueIdentityRow
          actions={actions}
          issueKey={issue.key}
          parent={issue.parent}
          project={issue.project}
        />
        <IssueTitleRow drafts={drafts} isClosed={isClosed} />
        {drafts.titleError === null ? null : (
          <p className={`text-sm ${pageFailedText}`} id="issue-title-help">
            {drafts.titleError}
          </p>
        )}
      </div>
      <IssuePropertiesRow
        documentArtifact={documentArtifact}
        isClosed={isClosed}
        issue={issue}
        onOpenLabels={onOpenLabels}
        priorityWrite={priorityWrite}
        writes={writes}
      />
      {}
      <div className="flex min-w-0 flex-col gap-1 px-3 pb-2 empty:hidden min-[761px]:px-6">
        {writes.statusSaving ? (
          <span className={`block text-xs ${pageMutedText}`} role="status" {...pageChrome}>
            {pendingStatus === "done"
              ? ANSWER_LINES.saving_close
              : pendingStatus === "backlog" && isClosed
                ? ANSWER_LINES.saving_reopen
                : ANSWER_LINES.saving_field}
          </span>
        ) : null}
        {}
        <RefusalLine
          failed={writes.pin.isError}
          message={pinFailure.message}
          onRetry={pinFailure.retryable ? () => writes.pinGuard.retryLast(writes.pin) : undefined}
          pending={writes.pin.isPending}
        />
        {writes.titleRefusal !== null ? (
          <p className={`text-sm ${pageFailedText}`} id="issue-title-error" role="alert">
            {writes.titleRefusal}
          </p>
        ) : null}
        <RefusalLine
          failed={issueRefused && writes.titleRefusal === null}
          message={
            updateIssue.error instanceof SendStoppedError
              ? stoppedWriteNote("this change to the issue", "saved", {
                  anew: "Retry sends what the field holds now as a new write.",
                })
              : "Could not update this issue."
          }
          onRetry={drafts.retry}
          pending={updateIssue.isPending}
        />
        <IssueStatusNotes
          issueKey={issue.key}
          noteClassName={`text-sm ${pageFailedText}`}
          statusMove={writes.statusMove}
        />
      </div>
    </header>
  );
}

function RefusalLine({
  failed,
  message,
  onRetry,
  pending,
}: {
  failed: boolean;
  message: string;
  onRetry: (() => void) | undefined;
  pending: boolean;
}): ReactNode {
  const [drawn, setDrawn] = useState(failed);
  const draw = failed || (drawn && pending);
  if (draw !== drawn) setDrawn(draw);
  return draw ? (
    <QueryError
      message={failed ? message : ANSWER_LINES.saving_field}
      onRetry={onRetry}
      retrying={pending}
    />
  ) : null;
}
