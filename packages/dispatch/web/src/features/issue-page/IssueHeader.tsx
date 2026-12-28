import { type ReactNode, useRef, useState } from "react";

import type { IssueDetails, UserIssueState } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { pageFailedText, pagePaperBg } from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  pageInkText,
  pageMutedText,
} from "../../theme/shell-classes";
import { HeaderPullRequest } from "../issue/HeaderPullRequest";
import type { RefusedRow } from "../issue/IssueSidebar";
import { IssueStatusNotes } from "../issue/parent-status/IssueStatusNotes";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote } from "../writes/useKeyedWrite";
import { useMediaQuery } from "../shell/useDialog";
import { type FocusFallback, useFocusKeeper } from "./focus-keeper";
import type { IssueAction } from "./IssueActionsMenu";
import { HEADER_SCROLLS_QUERY, useIdentityBlock } from "./identity-block";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { IssuePropertiesRow } from "./IssuePropertiesRow";
import { EDIT_TITLE_BUTTON, IssueTitleRow } from "./IssueTitleRow";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { type IssueHeaderWrites, statusPickOnly } from "./useIssueHeaderWrites";
import { useIssueSubscribers } from "./useIssueSubscribers";
import { useIssuePalette } from "./useIssuePalette";

const HEADER_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  ({ root }) =>
    root.querySelector<HTMLElement>(`button[aria-label="${CONTROL_LABELS.issue_actions}"]`),
  ({ root }) => root.querySelector<HTMLElement>(EDIT_TITLE_BUTTON),
];

export function IssueHeader({
  isClosed,
  issue,
  onOpenField,
  onRevealCode,
  priorityWrite,
  sidebarRefusals,
  state,
  writes,
}: {
  isClosed: boolean;
  issue: IssueDetails;
  onOpenField?: () => void;
  onRevealCode?: () => void;
  priorityWrite: IssuePriorityWrite;
  sidebarRefusals?: readonly RefusedRow[];
  state: UserIssueState;
  writes: IssueHeaderWrites;
}): ReactNode {
  const { drafts, pendingStatus, updateIssue } = writes;
  const block = useRef<HTMLDivElement | null>(null);
  const { condensed, scrolled } = useIdentityBlock(block);
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const header = useRef<HTMLElement | null>(null);
  const subscribers = useIssueSubscribers(issue.key);
  const [showAgents, setShowAgents] = useState(false);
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
      pressed: state.pinned,
      run: () =>
        writes.pinGuard.guard(() =>
          writes.pin.mutate({ issueKey: issue.key, pinned: !state.pinned })
        ),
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
      disabled: isClosed || onOpenField === undefined,
      id: "parent",
      run: () => onOpenField?.(),
      text: issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit_parent,
    },
    ...(subscribers.counted
      ? [{
          id: "subscribers" as const,
          run: () => setShowAgents((open) => !open),
          text: `Agents following ${subscribers.rows.length}`,
        }]
      : []),
  ];

  const issueRefused =
    updateIssue.isError &&
    !statusPickOnly(updateIssue.variables?.input) &&
    !writes.parentSaveFailed;

  const properties = (
    <IssuePropertiesRow
      onRevealCode={onRevealCode}
      isClosed={isClosed}
      issue={issue}
      showPullRequest={!phone}
      priorityWrite={priorityWrite}
      writes={writes}
    />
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
        className={`z-20 flex min-w-0 flex-col px-3.5 pt-2 pb-0.5 min-[761px]:sticky min-[761px]:top-0 min-[761px]:px-7 min-[761px]:pt-[7px] min-[761px]:pb-px ${pagePaperBg} ${pageInkText} ${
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
        <IssueIdentityRow actions={actions} issue={issue} />
        {showAgents ? (
          <SubscribedAgents
            onUnsubscribe={(id) => subscribers.unsubscribe.mutate(id)}
            ownerLabel={issue.key}
            subscribers={subscribers.rows}
            unsubscribing={subscribers.unsubscribe.isPending ? subscribers.unsubscribe.variables : undefined}
          />
        ) : null}
        {phone ? properties : null}
        <IssueTitleRow drafts={drafts} isClosed={isClosed} />
        {phone ? <HeaderPullRequest issue={issue} onRevealSidebar={onRevealCode} /> : null}
        {drafts.titleError === null ? null : (
          <p className={`text-sm ${pageFailedText}`} id="issue-title-help">
            {drafts.titleError}
          </p>
        )}
      </div>
      {phone ? null : properties}
      {subscribers.error ? (
        <QueryError message={STATE_LINES.subscribers_unreadable} onRetry={subscribers.refetch} retrying={subscribers.fetching} />
      ) : null}
      {}
      <div className="flex min-w-0 flex-col gap-1 px-3.5 empty:hidden min-[761px]:px-7">
        {sidebarRefusals?.map(([label, message]) => (
          <p className={`text-sm ${pageFailedText}`} key={label} role="alert">
            {label}: {message}
          </p>
        ))}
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
          message={
            stoppedNote(writes.pin, "the pin status", "saved") ?? STATE_LINES.header_pin_failed
          }
          onRetry={() => writes.pinGuard.retryLast(writes.pin)}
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
              : STATE_LINES.header_update_failed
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
  onRetry: () => void;
  pending: boolean;
}): ReactNode {
  const [drawn, setDrawn] = useState(failed);
  const draw = failed || (drawn && pending);
  if (draw !== drawn) setDrawn(draw);
  return draw ? (
    <QueryError message={failed ? message : ANSWER_LINES.saving_field} onRetry={onRetry} />
  ) : null;
}
