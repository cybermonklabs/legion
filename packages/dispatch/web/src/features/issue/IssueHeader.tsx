import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";

import {
  AGENT_LIST_REFILLING,
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  isSubscriberNotFound,
  issuePatchRequest,
  removedEvenIfGone,
} from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import { userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { readWithinBound } from "../../api/read-bound";
import type {
  Artifact,
  ExternalLink,
  IssueDetails,
  UserIssueState,
  UserState,
} from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { ARM_ON_PRESS, focusOnMount, useFocusPlace } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  badgePrimary,
  bgTransparent,
  borderStrongHover,
  focusBorder,
  hasFocusVisibleRing,
  statusPill,
  statusPillDot,
  surfaceMutedStrongBg,
  textPrimaryOnSurface,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  borderDefault,
  borderTransparent,
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  card,
  dangerText,
  focusVisibleRing,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { issueStatuses, openIssueStatuses, statusText } from "../project/board-model";
import { AgentName, useCachedAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference } from "../refs/routes";
import { useKeymap } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { ApprovalSteps } from "./ApprovalSteps";
import { AssigneeControl } from "./AssigneeControl";
import { ClaimChip } from "./ClaimChip";
import { DueDateControl } from "./DueDateControl";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { gatedStepEntries } from "./gated-steps";
import { HeaderDetails, type HeaderDetailsRow } from "./HeaderDetails";
import { IssueComponentsLine } from "./IssueComponentsLine";
import { IssueParentDetails, IssueRouteDetails } from "./IssueHeaderForms";
import { IssueLabels } from "./IssueLabels";
import { PriorityEditor } from "./PriorityControl";
import { ProgressChips } from "./ProgressChips";
import { IssueStatusNotes } from "./parent-status/IssueStatusNotes";
import { useIssueStatusMove } from "./parent-status/useIssueStatusMove";
import { stateForIssue } from "./pins";
import { RepoControl } from "./RepoControl";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "./RouteReach";
import { SubscribedAgents } from "./SubscribedAgents";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";

const titleRefusals = new Set(["CAP_EXCEEDED", "ISSUE_CLOSED"]);

const STATUS_TRIGGER_ATTRIBUTE = "data-issue-status";
export const STATUS_TRIGGER_SELECTOR = `[${STATUS_TRIGGER_ATTRIBUTE}]`;

function statusMarks(shown: string): ListMarks {
  return { trigger: { [STATUS_TRIGGER_ATTRIBUTE]: shown } };
}

function statusPickOnly(input: IssueUpdateInput | undefined): boolean {
  return input !== undefined && Object.keys(input).length === 1 && input.status !== undefined;
}

function issueUpdateLabel(key: string, input: IssueUpdateInput): string {
  const field = Object.keys(input)[0] ?? "field";
  return input.status === undefined ? `${key}: ${field} saved` : `${key} set to ${input.status}`;
}

const headerGroup = "flex min-w-0 max-w-full flex-wrap items-center gap-2";

export function IssueHeader({
  documentArtifact,
  isClosed,
  issue,
  priorityWrite,
  state,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  priorityWrite: IssuePriorityWrite;
  state: UserIssueState;
}): ReactNode {
  const queryClient = useQueryClient();
  const [editingTitle, setEditingTitle] = useState(false);
  const returningTitleFocus = useRef(false);
  const [routeEditing, setRouteEditing] = useState(false);
  const [parentEditing, setParentEditing] = useState(false);
  const [routeUnread, setRouteUnread] = useState<{ route: string; seq: number } | null>(null);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [referencesOpen, setReferencesOpen] = useState(false);
  const agentText = useCachedAgentText();
  const subscribers = useQuery({
    queryKey: ["subscribers", issue.key],
    queryFn: () => api.getIssueSubscribers(issue.key),
  });
  const subscriberList = subscribers.isError ? [] : (subscribers.data ?? []);
  const subscribersCounted = !subscribers.isError && subscribers.data !== undefined;
  const unsubscribe = useKeyedWrite({
    method: "DELETE",
    write: (sessionId: string, bounds) =>
      removedEvenIfGone(
        api.unsubscribeIssueSession(issue.key, sessionId, bounds),
        isSubscriberNotFound
      ),
    inline: true,
    label: (sessionId) =>
      `${agentText.sessionText(sessionId, subscriberList.find((row) => row.session_id === sessionId)?.title)} unsubscribed from ${issue.key}`,
    reread: () =>
      readWithinBound(queryClient.invalidateQueries({ queryKey: ["subscribers", issue.key] })),
  });
  const releaseClaim = useKeyedWrite({
    method: "DELETE",
    write: (_variables, bounds) => api.releaseIssueClaim(issue.key, bounds),
    inline: true,
    label: () => `Claim on ${issue.key} released`,
    onSuccess: (next) => {
      if (next !== null) mergeIssue(queryClient, next);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
      if (next === null) {
        // The write store already refreshed active queries for this answerless landing.
        return readWithinBound(
          queryClient.invalidateQueries(
            { queryKey: ["issue", issue.key] },
            { cancelRefetch: false }
          )
        );
      }
    },
  });
  const attention = useRef<HTMLDivElement>(null);
  const noteAttentionFocus = useFocusPlace(
    () => attention.current,
    () => null
  );
  const statusMove = useIssueStatusMove(issue);
  const updateIssue = useKeyedWrite({
    inline: (input) => !statusPickOnly(input),
    label: (input) => issueUpdateLabel(issue.key, input),
    target: () => `issue:${issue.key}`,
    request: (input: IssueUpdateInput) => issuePatchRequest(issue.key, input),
    onError: (error, input) => {
      statusMove.onError(error, issue.key, input);
    },
    onSettled: (_data, error) => {
      drafts.onIssueSettled(error);
    },
    onSuccess: (next, input) => {
      let reread: Promise<void> | undefined;
      if (next === null) {
        if (input.route !== undefined) {
          setRouteUnread({ route: input.route ?? "", seq: issue.last_seq });
        }
        reread = queryClient.invalidateQueries(
          { queryKey: ["issue", issue.key] },
          { cancelRefetch: false }
        );
      } else {
        mergeIssue(queryClient, next);
      }
      drafts.onIssueSuccess(next ?? issue, input);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
      // Close and Reopen can leave only when this read is drawn.
      if (reread !== undefined && input.status !== undefined) return readWithinBound(reread);
    },
  });
  const labelsMutation = useKeyedWrite({
    label: () => `Labels of ${issue.key}`,
    target: () => `issue:${issue.key}`,
    request: (labels: string[]) => issuePatchRequest(issue.key, { labels }),
    onSuccess: (next) => {
      if (next !== null) mergeIssue(queryClient, next);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    },
  });
  const drafts = useIssueDrafts(issue, updateIssue);
  const requestStatus = (status: string) => {
    statusMove.move(status, () => drafts.requestStatusSubmit(status));
  };
  const statusBusy = updateIssue.isPending || statusMove.pending !== undefined;
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => requestStatus("done"),
      when: () => !isClosed && !statusBusy,
    },
    {
      effect: "moves nothing",
      id: "reopen",
      keys: [],
      label: "Reopen issue",
      run: () => requestStatus("backlog"),
      when: () => isClosed && !statusBusy,
    },
    ...([0, 1, 2, 3] as const).map((level) => ({
      effect: "moves nothing" as const,
      id: `set-p${level}`,
      keys: [],
      label: `Set priority P${level}`,
      run: () => priorityWrite.submit(level),
      // The same condition as `PriorityEditor`'s `disabled` below.
      when: () => !(isClosed || updateIssue.isPending),
    })),
  ]);
  const checkingStatus = statusMove.pending;
  const statusSaving =
    checkingStatus !== undefined ||
    (updateIssue.isPending && updateIssue.variables?.status !== undefined);
  const routeSaving = updateIssue.isPending && updateIssue.variables?.route !== undefined;
  const routeAwaitsRead =
    routeUnread !== null &&
    routeUnread.seq === issue.last_seq &&
    routeUnread.route !== (issue.route ?? "");
  const pendingStatus =
    checkingStatus ?? (statusSaving ? updateIssue.variables?.status : undefined);
  const statusSavingId = useId();
  const selectableStatuses = isClosed ? issueStatuses : openIssueStatuses;
  const shownStatus = pendingStatus ?? issue.status;
  const [statusOpen, setStatusOpen] = useState(false);
  const statusHeld = isClosed || statusBusy;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const waitingForHuman = waitingOnHuman(openAsks);
  const waitingOnAgents = openAsks.length - waitingForHuman.length;
  const whoseTurn =
    openAsks.length === 0 || !knowsWhoseTurn
      ? null
      : waitingForHuman.length > 0
        ? `Waiting on you (${waitingForHuman.length})`
        : `Waiting on agents (${waitingOnAgents})`;
  const approvalRequestOpen = openAsks.some((ask) => ask.kind === "approval");
  const entries = gatedStepEntries(issue);
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  const showApprovalActions =
    documentArtifact?.approval !== undefined &&
    (documentArtifact.approval.state !== "draft" || approvalRequestOpen);
  const pinGuard = useSubmitGuard();
  const updateState = useKeyedWrite({
    holds: () => ({ keys: [userStateQuery().queryKey] }),
    label: (pinned: boolean) => `${issue.key} ${pinned ? "pinned" : "unpinned"}`,
    method: "PUT",
    write: (pinned: boolean, bounds) => api.putIssueState(issue.key, { pinned }, bounds),
    onSettled: () => {
      pinGuard.release();
      void queryClient.invalidateQueries({ queryKey: userStateQuery().queryKey });
      // The sidebar lists the pinned issues from their own read, which follows the pin however
      // its write settled: with an answer, landed with none (`null`), or refused.
      void queryClient.invalidateQueries({ exact: true, queryKey: ["issues", "pinned"] });
    },
    onMutate: async (pinned) => {
      await queryClient.cancelQueries({ queryKey: userStateQuery().queryKey });
      const previous = queryClient.getQueryData<UserState>(userStateQuery().queryKey);
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [issue.key]: { ...state, pinned },
      }));
      return { previous };
    },
    onError: (_error, _pinned, context) => {
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [issue.key]: stateForIssue(context?.previous, issue.key),
      }));
    },
    onSuccess: (next) => {
      if (next === null) return;
      replaceQueryData<UserState>(queryClient, userStateQuery().queryKey, (current) => ({
        ...current,
        [issue.key]: next,
      }));
    },
  });
  const saveTitle = () => {
    drafts.requestTitleSubmit();
    setEditingTitle(false);
  };
  const cancelRouteEdit = () => {
    drafts.discardRoute();
    setRouteEditing(false);
  };
  const cancelParentEdit = () => {
    drafts.discardParent();
    setParentEditing(false);
  };
  const parentSaveFailed = updateIssue.isError && updateIssue.variables?.parent !== undefined;
  const parentError =
    updateIssue.error instanceof SendStoppedError
      ? stoppedWriteNote("the new parent", "saved", {
          anew: "Saving it again sends it as a new write.",
        })
      : apiErrorMessage(updateIssue.error, "Could not save parent.");
  const titleRefusal =
    updateIssue.isError &&
    updateIssue.variables?.title !== undefined &&
    apiErrorCodeIn(updateIssue.error, titleRefusals)
      ? updateIssue.error.message
      : null;
  const issueReference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const referencesPanelId = useId();
  const titleId = useId();
  const pullRequests: ExternalLink[] = [];
  const otherLinks: ExternalLink[] = [];
  for (const link of issue.external_links ?? []) {
    (isPullRequestLink(link) ? pullRequests : otherLinks).push(link);
  }
  const discardUnsavedDetailsEdits = () => {
    if (routeEditing) cancelRouteEdit();
    if (parentEditing) cancelParentEdit();
  };
  const detailsRows: HeaderDetailsRow[] = [
    {
      id: "advances",
      label: "Advances",
      value: <IssuePriorityLine disabled={isClosed} issue={issue} />,
    },
    ...(issue.created_by == null
      ? []
      : [
          {
            id: "opened-by",
            label: "Opened by",
            value: (
              <span title={agentText.label(issue.created_by)}>
                <AgentName actor={issue.created_by} inline />
              </span>
            ),
          },
        ]),
    {
      id: "route",
      label: "Message route",
      value: (
        <IssueRouteDetails
          drafts={drafts}
          editing={routeEditing}
          isClosed={isClosed}
          onCancel={cancelRouteEdit}
          onEditingChange={setRouteEditing}
          saving={updateIssue.isPending}
        />
      ),
    },
    {
      id: "subscribers",
      label: "Subscribers",
      value: (
        <button
          aria-expanded={subscribersOpen}
          aria-label={subscribersCounted ? `Subscribers: ${subscriberList.length}` : "Subscribers"}
          className={`inline-flex min-h-11 items-center rounded-full px-3 py-2 text-sm font-medium outline-none focus-visible:ring-2 md:min-h-8 md:py-1 xl:px-2 ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`}
          onClick={() => setSubscribersOpen((open) => !open)}
          type="button"
        >
          {subscribersCounted ? subscriberList.length : "Subscribers"}
        </button>
      ),
    },
    {
      id: "referenced-by",
      label: "Referenced by",
      value:
        issue.referenced_by_count === 0 ? (
          <span className={textMutedOnSurface}>0</span>
        ) : (
          <button
            aria-controls={referencesPanelId}
            aria-expanded={referencesOpen}
            aria-label={`Referenced by (${issue.referenced_by_count})`}
            className={`inline-flex min-h-11 items-center rounded-full px-3 py-2 text-sm font-medium outline-none focus-visible:ring-2 md:min-h-8 md:py-1 xl:px-2 ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`}
            onClick={() => setReferencesOpen((open) => !open)}
            type="button"
          >
            {issue.referenced_by_count}
          </button>
        ),
    },
    {
      id: "parent",
      label: "Parent",
      value: (
        <IssueParentDetails
          drafts={drafts}
          editing={parentEditing}
          isClosed={isClosed}
          onCancel={cancelParentEdit}
          onEditingChange={setParentEditing}
          parent={issue.parent}
          project={issue.project}
          saving={updateIssue.isPending}
        />
      ),
    },
    {
      id: "repository",
      label: "Repository",
      value: (
        <RepoControl
          disabled={isClosed || updateIssue.isPending}
          issueKey={issue.key}
          project={issue.project}
          repo={issue.repo}
          resolvedRepo={issue.resolved_repo}
        />
      ),
    },
    {
      id: "due-date",
      label: "Due date",
      value: <DueDateControl disabled={isClosed} dueDate={issue.due_date} issueKey={issue.key} />,
    },
    {
      id: "components",
      label: "Components",
      value: <IssueComponentsLine issue={issue} />,
    },
    ...[
      { id: "pull-requests", label: "Pull requests", links: pullRequests },
      { id: "links", label: "Links", links: otherLinks },
    ]
      .filter((row) => row.links.length > 0)
      .map((row) => ({
        id: row.id,
        label: row.label,
        value: (
          <CappedGroup
            className="flex min-w-0 flex-col items-start gap-1"
            label={row.label.toLowerCase()}
            name={row.id}
          >
            {row.links.map((link) => (
              <span className="flex min-w-0 max-w-full items-center" key={link.url}>
                <GitHubLink link={link} />
              </span>
            ))}
          </CappedGroup>
        ),
      })),
  ];

  return (
    <header
      className={`mb-3 min-w-0 rounded-xl border p-3 ${card}`}
      data-issue-header=""
      data-testid="issue-header"
    >
      {isClosed ? (
        <div
          className={`mb-2 flex flex-wrap items-center justify-between gap-2 rounded-lg p-3 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
        >
          <span>This issue is closed.</span>
          <button
            aria-label="Reopen issue"
            className={`min-h-11 rounded-lg px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
            {...heldPress(statusBusy, () => requestStatus("backlog"))}
            title="Reopen into Backlog"
            type="button"
          >
            {pendingStatus === "backlog" ? "Reopening…" : "Reopen"}
          </button>
        </div>
      ) : null}
      <div className="flex flex-wrap items-center gap-2">
        <div
          className="flex min-w-0 grow basis-full flex-col gap-2 sm:flex-row sm:items-start 2xl:basis-auto"
          data-testid="issue-identity"
        >
          <div className="flex shrink-0 items-center gap-1 self-start">
            <p
              className={`rounded-md px-2.5 py-1.5 font-mono text-sm font-semibold ${badgePrimary.bg} ${badgePrimary.text}`}
            >
              {issue.key}
            </p>
            <CopyRefButton
              primary={{ label: `issue key ${issue.key}`, value: issue.key }}
              route={{ key: issue.key, kind: "issue" }}
            />
          </div>
          <div className="flex min-w-0 flex-1 items-start gap-2">
            {editingTitle ? (
              <input
                aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
                aria-label="Issue title"
                className={`min-w-0 flex-1 rounded-lg border px-2 py-1 text-[22px] leading-7 font-semibold tracking-tight outline-none md:py-0 ${borderTransparent} ${bgTransparent} ${textPrimaryOnSurface} ${borderStrongHover} ${focusBorder}`}
                disabled={isClosed}
                maxLength={ISSUE_TITLE_MAX}
                onBlur={saveTitle}
                onChange={(event) => drafts.writeTitle(event.target.value)}
                onKeyDown={(event) => {
                  if (inputMethodKey(event)) return;
                  if (event.key === "Escape") {
                    drafts.discardTitle();
                    setEditingTitle(false);
                    return;
                  }
                  if (event.key === "Enter") {
                    event.preventDefault();
                    returningTitleFocus.current = true;
                    saveTitle();
                  }
                }}
                ref={focusOnMount}
                value={drafts.title}
              />
            ) : (
              // The heading holds the title and takes no Tab stop and no press. The Edit title
              // button laid over the heading's box is the control: a screen reader reads it as
              // "Edit title, button", with the title as its description. The button shows no text
              // of its own, since a button that showed the title under the name "Edit title" would
              // leave its visible words out of its name (WCAG 2.5.3, Label in Name). It stands
              // beside the heading and not inside it, since a heading's name is computed from
              // what it holds, a button's `aria-label` included. It opens the editor when the
              // reader activates it - a click, Enter or Space - and never as it takes the focus:
              // an editor that opens on focus changes the page on focus (WCAG 2.2, 3.2.1 On
              // Focus), and a focus can come to the button with no act of the reader's. A closed
              // issue's title edits nothing, so it is the heading alone. Enter in the editor saves
              // the title and gives the focus back to the button the close draws again
              // (`returningTitleFocus`).
              <div className="relative min-w-0 flex-1">
                <h1
                  className={`break-words rounded-lg border px-2 py-1 text-[22px] leading-7 font-semibold tracking-tight md:py-0 ${borderTransparent} ${textPrimaryOnSurface}`}
                  id={titleId}
                  {...{ elementtiming: "issue-page-content" }}
                >
                  {drafts.title}
                </h1>
                {isClosed ? null : (
                  <button
                    aria-describedby={titleId}
                    aria-label="Edit title"
                    className={`absolute inset-0 cursor-text rounded-lg border outline-none focus-visible:ring-2 ${borderTransparent} ${borderStrongHover} ${focusVisibleRing}`}
                    onClick={() => setEditingTitle(true)}
                    ref={(node) => {
                      if (node === null || !returningTitleFocus.current) return;
                      node.focus();
                      returningTitleFocus.current = false;
                    }}
                    type="button"
                  />
                )}
              </div>
            )}
            <PinButton
              busy={
                updateState.isPending
                  ? updateState.variables
                    ? "Pinning issue…"
                    : "Unpinning issue…"
                  : undefined
              }
              label={state.pinned ? "Unpin issue" : "Pin issue"}
              onClick={() => pinGuard.guard(() => updateState.mutate(!state.pinned))}
              pinned={state.pinned}
            />
          </div>
        </div>
        <div
          className="flex w-full min-w-0 flex-wrap items-center gap-x-4 gap-y-2 md:w-auto"
          data-testid="issue-state-actions"
        >
          <div className={headerGroup} data-testid="issue-state">
            {}
            <span
              className={`flex min-h-11 shrink-0 items-center rounded-full border text-sm font-semibold uppercase tracking-wide md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing} ${borderDefault} ${statusPill.bg} ${statusPill.text}`}
            >
              <MultiSelect
                ariaDisabled={statusHeld}
                chevron={false}
                emptyMessage="No status matches that."
                label="Status"
                marks={statusMarks(shownStatus)}
                mode="single"
                onOpenChange={(next) => setStatusOpen(next && !statusHeld)}
                onPick={(picked) => {
                  if (!statusHeld && picked !== shownStatus) requestStatus(picked);
                }}
                open={statusOpen}
                optionLabel={statusText}
                options={selectableStatuses}
                searchLabel="Search statuses"
                triggerClassName="flex cursor-pointer items-center self-stretch rounded-full px-2 outline-none sm:px-3 xl:px-2 refused:cursor-not-allowed refused:opacity-50"
                triggerDescribedBy={statusSaving ? statusSavingId : undefined}
                value={shownStatus}
              >
                <span className="flex items-center gap-2">
                  <span
                    aria-hidden="true"
                    className={`hidden h-2 w-2 rounded-full sm:block ${statusPillDot}`}
                  />
                  {statusText(shownStatus)}
                </span>
              </MultiSelect>
            </span>
            <PriorityEditor
              disabled={isClosed || updateIssue.isPending}
              issueKey={issue.key}
              write={priorityWrite}
            />
            <AssigneeControl
              assignee={issue.assignee}
              disabled={isClosed || updateIssue.isPending}
              issueKey={issue.key}
            />
            <ProgressChips bar progress={issue.progress} />
            {}
            {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : (
              <ApprovalChip
                artifact={documentArtifact}
                layout="contents"
                showActions={showApprovalActions}
                variant="header"
              />
            )}
            {entries.length === 0 ? null : (
              <ApprovalSteps entries={entries} primaryArtifactId={issue.primary_artifact_id} />
            )}
          </div>
          {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the group took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the group (`armOnPress`), so the group needs no role of its own. */}
          <div
            className={`${headerGroup} empty:hidden`}
            data-testid="issue-attention"
            {...ARM_ON_PRESS}
            onFocus={noteAttentionFocus}
            ref={attention}
          >
            {whoseTurn === null ? null : (
              <span
                className={`inline-flex shrink-0 items-center rounded-full border px-3 py-1 text-xs font-semibold ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
                data-testid="issue-whose-turn"
              >
                {whoseTurn}
              </span>
            )}
            {!routeSaving && !routeAwaitsRead ? (
              <>
                <UnreachableRouteMarker issue={issue} showRoute />
                <UnresponsiveRouteMarker issue={issue} showRoute />
                {issue.route !== null && issue.route_status === "unknown" ? (
                  issue.route_status_reason === "refilling" ? (
                    <span
                      className={`shrink-0 text-xs ${textMutedOnSurface}`}
                      data-testid="issue-route-refilling"
                      title="The Envoy listener is refilling its agent list, so Dispatch cannot tell yet whether anyone receives this route."
                    >
                      Route reach unknown: {AGENT_LIST_REFILLING}
                    </span>
                  ) : (
                    <RouteReachUnknownMarker className="shrink-0" testId="issue-route-unknown" />
                  )
                ) : null}
              </>
            ) : null}
            {issue.claim === null ? null : (
              <span className="flex min-w-0 max-w-full grow basis-64 items-center gap-2">
                <ClaimChip claim={issue.claim} liveness={issue} />
                <button
                  aria-label={`Release the claim on ${issue.key}`}
                  className={`min-h-11 shrink-0 rounded-lg px-2 py-2 text-sm font-medium sm:px-3 md:min-h-8 md:py-1 xl:px-2 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
                  {...heldPress(releaseClaim.isPending, () => releaseClaim.mutate())}
                  title="Release this claim so another agent can take the issue"
                  type="button"
                >
                  {releaseClaim.isPending ? "Releasing…" : "Release"}
                </button>
              </span>
            )}
          </div>
        </div>
      </div>
      <HeaderDetails
        after={
          <>
            {subscribersOpen ? (
              <SubscribedAgents
                onUnsubscribe={(sessionId) => unsubscribe.mutate(sessionId)}
                ownerLabel={issue.key}
                subscribers={subscriberList}
                unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
              />
            ) : null}
            {referencesOpen ? (
              <ReferencedBy
                className="mt-3"
                reference={issueReference}
                toggle={{ id: referencesPanelId }}
              />
            ) : null}
          </>
        }
        leading={
          <div className="min-w-0 max-w-full" data-testid="issue-labels-group">
            <IssueLabels
              disabled={isClosed}
              externalLinks={issue.external_links ?? []}
              labels={issue.labels ?? []}
              onSave={(labels) => labelsMutation.mutateAsync(labels)}
              project={issue.project}
              saving={labelsMutation.isPending}
            />
          </div>
        }
        onClose={discardUnsavedDetailsEdits}
        trailing={
          isClosed ? null : (
            <div className={headerGroup} data-testid="issue-actions">
              <button
                aria-label="Close issue"
                className={`min-h-11 shrink-0 rounded-lg px-2 py-2 text-sm font-medium sm:px-3 md:min-h-8 md:py-1 xl:px-2 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
                {...heldPress(statusBusy, () => requestStatus("done"))}
                type="button"
              >
                {pendingStatus === "done" ? (
                  "Closing…"
                ) : (
                  <>
                    <span className="sm:hidden">Close</span>
                    <span className="hidden sm:inline">Close issue</span>
                  </>
                )}
              </button>
            </div>
          )
        }
        rows={detailsRows}
      />
      {drafts.titleError === null ? null : (
        <p className={`mt-1 text-sm ${dangerText}`} id="issue-title-help">
          {drafts.titleError}
        </p>
      )}
      {statusSaving ? (
        <span
          className={`mt-1 block text-xs ${textMutedOnSurface}`}
          id={statusSavingId}
          role="status"
        >
          {pendingStatus === "done"
            ? "Closing…"
            : pendingStatus === "backlog" && isClosed
              ? "Reopening…"
              : "Saving…"}
        </span>
      ) : null}
      {subscribers.isError ? (
        <QueryError
          error={subscribers.error}
          message="Subscribed agents unavailable — Envoy listener unreachable."
          onRetry={() => subscribers.refetch()}
          retrying={subscribers.isFetching}
        />
      ) : null}
      {updateState.isError ? (
        <QueryError
          message={
            stoppedNote(updateState, "the pin status", "saved") ?? "Could not save pin status."
          }
          onRetry={() => pinGuard.retryLast(updateState)}
          retrying={updateState.isPending}
        />
      ) : null}
      {unsubscribe.isError ? (
        <QueryError
          message={
            stoppedNote(unsubscribe, "this agent's unsubscribe", "made") ??
            "Could not unsubscribe this agent."
          }
          onRetry={unsubscribe.retry}
          retrying={unsubscribe.isPending}
        />
      ) : null}
      {releaseClaim.isError ? (
        <QueryError
          message={
            stoppedNote(releaseClaim, "the release of this claim", "made") ??
            "Could not release this claim."
          }
          onRetry={releaseClaim.retry}
          retrying={releaseClaim.isPending}
        />
      ) : null}
      {updateIssue.isError && !statusPickOnly(updateIssue.variables) ? (
        parentSaveFailed ? (
          <p className={`mt-1 text-sm ${dangerText}`} id="issue-parent-error">
            {parentError}
          </p>
        ) : titleRefusal !== null ? (
          <p className={`mt-1 text-sm ${dangerText}`} id="issue-title-error" role="alert">
            {titleRefusal}
          </p>
        ) : (
          <QueryError
            message={
              updateIssue.error instanceof SendStoppedError
                ? stoppedWriteNote("this change to the issue", "saved", {
                    anew: "Retry sends what the field holds now as a new write.",
                  })
                : "Could not update this issue."
            }
            onRetry={drafts.retry}
            retrying={updateIssue.isPending}
          />
        )
      ) : null}
      {}
      <IssueStatusNotes
        issueKey={issue.key}
        noteClassName={`mt-1 text-sm ${dangerText}`}
        statusMove={statusMove}
      />
    </header>
  );
}
