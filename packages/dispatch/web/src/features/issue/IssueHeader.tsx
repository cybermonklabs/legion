import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, XL_CLEARANCE_FOR_28 } from "@legion/design/ui";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { issueCheckInQuery } from "../../api/check-ins";
import {
  AGENT_LIST_REFILLING,
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  claimReleaseRequest,
  issuePatchRequest,
  subscribersIn,
} from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import { usePageRead } from "../../api/page-error";
import { issueQuery, userStateQuery } from "../../api/queries";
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
import {
  ARM_ON_PRESS,
  armAcceptedPress,
  ownStopOf,
  useFocusPlace,
} from "../../components/focus-place";
import { HeadingEditor, headingBox } from "../../components/HeadingEditor";
import { armHeldClick } from "../../components/held-press";
import { useKeptWords } from "../../components/kept-room";
import { ClaimChip } from "../../components/list/holder";
import { PriorityEditor } from "../../components/list/priority";
import { StatusSelectPill } from "../../components/list/status";
import {
  type ListMarks,
  type MenuControl,
  MultiSelect,
  useMenuOpen,
} from "../../components/MultiSelect";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { SectionError } from "../../components/SectionError";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { badgePrimary, borderStrongHover, pageWaitingChip } from "../../theme/classes";
import {
  borderTransparent,
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  card,
  dangerText,
  focusVisibleRing,
  pressClearanceMore,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { issueStatuses, openIssueStatuses, statusText } from "../project/board-model";
import { AgentName, useCachedAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { IssueReferencedBy } from "../refs/IssueReferencedBy";
import { buildIssuePath, THREADS_TAB } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useReferencedByMargin } from "../refs/referenced-by-pages";
import { buildDispatchReference } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { useKeymap } from "../shell/keymap";
import { useMediaQuery } from "../shell/useDialog";
import { doubtedNote, writeFailure } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ApprovalSteps } from "./ApprovalSteps";
import { AssigneeControl } from "./AssigneeControl";
import { keptConversationSwitch } from "./conversation-switch";
import { DueDateControl } from "./DueDateControl";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { gatedStepEntries } from "./gated-steps";
import {
  HeaderDetails,
  HeaderDetailsPanel,
  HeaderDetailsRow,
  HeaderDetailsRows,
  HeaderDetailsToggle,
} from "./HeaderDetails";
import { IssueComponentsLine } from "./IssueComponentsLine";
import { IssueParentDetails, IssueRouteDetails } from "./IssueHeaderForms";
import { IssueLabels } from "./IssueLabels";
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
import { unsubscribeFailure } from "./unsubscribe-words";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";
import { useKeptFailure } from "./useKeptFailure";
import { subscribedIssue, useUnsubscribe } from "./useUnsubscribe";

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

const SM_VIEWPORT_QUERY = "(min-width: 40rem)";
const headerGroup = "flex min-w-0 max-w-full flex-wrap items-center gap-2";
const TURN_PILL =
  "inline-flex shrink-0 items-center rounded-full border px-3 py-1 text-xs font-semibold";
const CHECK_IN_LINK = `inline-flex h-9 shrink-0 items-center gap-2 rounded-md border ${borderTransparent} px-3 text-sm font-medium whitespace-nowrap text-text hover:bg-surface-hover md:h-7 ${focusVisibleRing}`;

function checkInThreadPath(issueKey: string, threadId: string, search: string): string {
  const query = new URLSearchParams(keptConversationSwitch(search));
  query.set(THREADS_TAB.name, THREADS_TAB.value);
  return `${buildIssuePath({ key: issueKey, kind: "threads", record: threadId })}?${query}`;
}

export function IssueHeader({
  documentArtifact,
  documentPageVersion,
  documentReads,
  isClosed,
  issue,
  priorityMenu,
  priorityWrite,
  state,
  statusMenu = {},
}: {
  documentArtifact: Artifact | undefined;
  documentPageVersion: number | undefined;
  documentReads?: readonly QueryKey[] | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  priorityMenu?: MenuControl;
  priorityWrite: IssuePriorityWrite;
  state: UserIssueState;
  statusMenu?: MenuControl;
}): ReactNode {
  const queryClient = useQueryClient();
  const [editingTitle, setEditingTitle] = useState(false);
  const returningTitleFocus = useRef(false);
  const [routeEditing, setRouteEditing] = useState(false);
  const [parentEditing, setParentEditing] = useState(false);
  const [routeUnread, setRouteUnread] = useState<{ route: string; seq: number } | null>(null);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [referencesOpen, setReferencesOpen] = useState(false);
  const smViewport = useMediaQuery(SM_VIEWPORT_QUERY);
  const agentText = useCachedAgentText();
  const { search } = useLocation();
  const liveCheckIn =
    useQuery({ ...issueCheckInQuery(issue.key), ...EVENT_FRESH }).data?.check_in ?? undefined;
  const subscribers = useQuery({
    queryKey: ["subscribers", issue.key],
    queryFn: () => api.getIssueSubscribers(issue.key),
  });
  const subscribersRead = usePageRead(["subscribers", issue.key], subscribers);
  const subscriberList = subscribersRead.replaced ? [] : subscribersIn(subscribers.data);
  const subscribersCounted = !subscribersRead.replaced && subscribers.data !== undefined;
  const unsubscribe = useUnsubscribe(subscribedIssue(issue.key), subscriberList);
  const releaseClaim = useKeyedWrite({
    request: () => claimReleaseRequest(issue.key),
    target: () => undefined,
    write: (_variables, bounds) => api.releaseIssueClaim(issue.key, bounds),
    inline: true,
    label: () => `Claim on ${issue.key} released`,
    onSuccess: (next) => {
      if (next !== null) mergeIssue(queryClient, next);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
      if (next === null) {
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
      if (reread !== undefined && input.status !== undefined) return readWithinBound(reread);
    },
  });
  const removeLabelsOnly = isClosed && issue.status === "done";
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
  const statusHeld = isClosed || statusBusy;
  const [statusOpen, setStatusOpen] = useMenuOpen(statusMenu, statusHeld);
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
  const keptTurn = useKeptWords(whoseTurn === null ? {} : { turn: whoseTurn }, issue.key).turn;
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
    const sent = drafts.requestTitleSubmit();
    setEditingTitle(false);
    return sent;
  };
  const cancelRouteEdit = () => {
    drafts.discardRoute();
    setRouteEditing(false);
  };
  const cancelParentEdit = () => {
    drafts.discardParent();
    setParentEditing(false);
  };
  const pinFailure = writeFailure(
    updateState,
    "the pin status",
    "saved",
    "Could not save pin status."
  );
  const releaseFailure = writeFailure(
    releaseClaim,
    "the release of this claim",
    "made",
    "Could not release this claim."
  );
  const parentSaveFailed = updateIssue.isError && updateIssue.variables?.parent !== undefined;
  const parentError =
    doubtedNote(
      updateIssue.error,
      "the new parent",
      "saved",
      "Saving it again sends it as a new write."
    ) ?? apiErrorMessage(updateIssue.error, "Could not save parent.");
  const titleRefusal =
    updateIssue.isError &&
    updateIssue.variables?.title !== undefined &&
    apiErrorCodeIn(updateIssue.error, titleRefusals)
      ? updateIssue.error.message
      : null;
  const { keep: keepIssueFailure, ...issueFailure } = useKeptFailure({
    failed:
      updateIssue.isError &&
      !statusPickOnly(updateIssue.variables) &&
      !parentSaveFailed &&
      titleRefusal === null,
    pending: updateIssue.isPending,
    retry: drafts.retry,
  });
  const header = useRef<HTMLElement>(null);
  const titleButton = useRef<HTMLButtonElement>(null);
  const handsOn = useRef(false);
  useEffect(() => {
    handsOn.current = issueFailure.saving;
  }, [issueFailure.saving]);
  const issueRetryRef = useFocusHandOff(
    () => titleButton.current ?? (header.current && ownStopOf(header.current)),
    handsOn
  );
  const issueReference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const referencesPanelId = useId();
  const referencesListed = useReferencedByMargin(issueReference, "header");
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

  return (
    <header
      className={`mb-3 min-w-0 rounded-xl border p-3 ${card}`}
      data-issue-header=""
      ref={header}
      data-testid="issue-header"
    >
      {isClosed ? (
        <div
          className={`mb-2 flex flex-wrap items-center justify-between gap-2 rounded-lg p-3 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
        >
          <span>This issue is closed.</span>
          <Button
            aria-label={pendingStatus === "backlog" ? "Reopening issue…" : "Reopen issue"}
            onClick={(event) => {
              armHeldClick(event);
              requestStatus("backlog");
            }}
            pending={statusBusy}
            title="Reopen into Backlog"
            variant="ghost"
          >
            {pendingStatus === "backlog" ? "Reopening…" : "Reopen"}
          </Button>
        </div>
      ) : null}
      <div
        className={`flex flex-wrap items-center gap-2 ${issue.claim === null ? "" : "xl:any-pointer-coarse:mb-2"}`}
      >
        <div
          className="flex min-w-0 grow basis-full flex-col gap-2 sm:flex-row sm:items-start 2xl:basis-auto"
          data-testid="issue-identity"
        >
          <div className="flex shrink-0 items-center gap-1 self-start">
            <code
              className={`rounded-md px-2.5 py-1.5 font-mono text-sm font-semibold ${badgePrimary.bg} ${badgePrimary.text}`}
            >
              {issue.key}
            </code>
            <CopyRefButton
              primary={{ label: `issue key ${issue.key}`, value: issue.key }}
              route={{ key: issue.key, kind: "issue" }}
            />
          </div>
          <div className="flex min-w-0 flex-1 items-start gap-2">
            {editingTitle ? (
              <div className="min-w-0 flex-1">
                <HeadingEditor
                  aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
                  disabled={isClosed}
                  label="Issue title"
                  maxLength={ISSUE_TITLE_MAX}
                  onBlur={() => {
                    if (saveTitle()) keepIssueFailure();
                  }}
                  onKeyDown={(event) => {
                    if (inputMethodKey(event)) return;
                    if (event.key === "Escape") {
                      returningTitleFocus.current = true;
                      drafts.discardTitle();
                      setEditingTitle(false);
                      return;
                    }
                    if (event.key === "Enter") {
                      event.preventDefault();
                      armAcceptedPress(event.currentTarget);
                      returningTitleFocus.current = true;
                      saveTitle();
                    }
                  }}
                  onWrite={drafts.writeTitle}
                  value={drafts.title}
                />
              </div>
            ) : (
              <div className="relative min-w-0 flex-1">
                <h1
                  className={headingBox}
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
                      titleButton.current = node;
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
          <div className={`${headerGroup} ${XL_CLEARANCE_FOR_28}`} data-testid="issue-state">
            {}
            <StatusSelectPill status={shownStatus}>
              {(label) => (
                <MultiSelect
                  ariaDisabled={statusHeld}
                  chevron={false}
                  emptyMessage="No status matches that."
                  menuKeys
                  label="Status"
                  marks={statusMarks(shownStatus)}
                  mode="single"
                  onOpenChange={setStatusOpen}
                  onPick={(picked) => {
                    if (!statusHeld && picked !== shownStatus) requestStatus(picked);
                  }}
                  open={statusOpen}
                  optionLabel={statusText}
                  options={selectableStatuses}
                  restoreFocusTo={statusMenu.restoreFocusTo}
                  searchLabel="Search statuses"
                  triggerClassName="flex cursor-pointer items-center self-stretch rounded-full px-2 outline-none sm:px-3 xl:px-2 refused:cursor-not-allowed refused:opacity-50"
                  triggerDescribedBy={statusSaving ? statusSavingId : undefined}
                  value={shownStatus}
                >
                  {label}
                </MultiSelect>
              )}
            </StatusSelectPill>
            <PriorityEditor
              disabled={isClosed || updateIssue.isPending}
              issueKey={issue.key}
              write={priorityWrite}
              {...priorityMenu}
            />
            <AssigneeControl
              assignee={issue.assignee}
              disabled={isClosed}
              held={updateIssue.isPending}
              issueKey={issue.key}
            />
            <ProgressChips bar progress={issue.progress} />
            {}
            {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : (
              <ApprovalChip
                alsoReads={documentReads}
                artifact={documentArtifact}
                layout="contents"
                pageVersion={documentPageVersion}
                read={issueQuery(issue.key).queryKey}
                showActions={showApprovalActions}
                variant="header"
              />
            )}
            {entries.length === 0 ? null : (
              <ApprovalSteps
                entries={entries}
                primaryArtifactId={issue.primary_artifact_id}
                primaryPageVersion={documentPageVersion}
                primaryReads={documentReads}
                read={issueQuery(issue.key).queryKey}
              />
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
            {whoseTurn !== null ? (
              <span
                className={`${TURN_PILL} ${waitingForHuman.length > 0 ? pageWaitingChip : `${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}`}
                data-testid="issue-whose-turn"
              >
                {whoseTurn}
              </span>
            ) : keptTurn === undefined ? null : (
              // The pill shown on this visit keeps its room when the last question is answered,
              // so the header keeps its lines and nothing under it moves. CSS draws its words,
              // so no one reads them.
              <span
                aria-hidden="true"
                className={`${TURN_PILL} invisible before:content-[attr(data-kept)]`}
                data-kept={keptTurn}
              />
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
                <Button
                  aria-label={`${releaseClaim.isPending ? "Releasing" : "Release"} the claim on ${issue.key}`}
                  onClick={(event) => {
                    armHeldClick(event);
                    releaseClaim.mutate();
                  }}
                  pending={releaseClaim.isPending}
                  title="Release this claim so another agent can take the issue"
                  variant="ghost"
                >
                  {releaseClaim.isPending ? "Releasing…" : "Release"}
                </Button>
              </span>
            )}
          </div>
        </div>
      </div>
      <HeaderDetails onClose={discardUnsavedDetailsEdits}>
        <div className="flex min-w-0 flex-wrap items-end justify-between gap-x-4 gap-y-2">
          <div className="min-w-0 max-w-full" data-testid="issue-labels-group">
            <IssueLabels
              disabled={isClosed && !removeLabelsOnly}
              externalLinks={issue.external_links ?? []}
              labels={issue.labels ?? []}
              onSave={(labels) => labelsMutation.mutateAsync(labels)}
              project={issue.project}
              removeOnly={removeLabelsOnly}
              saving={labelsMutation.isPending}
            />
          </div>
          <div className="ml-auto flex shrink-0 items-center gap-2">
            {liveCheckIn == null ? null : (
              <WorkspaceLink
                className={CHECK_IN_LINK}
                data-issue-check-in={liveCheckIn.state}
                to={checkInThreadPath(issue.key, liveCheckIn.thread_id, search)}
              >
                See check-in
              </WorkspaceLink>
            )}
            {isClosed ? null : (
              <div className={headerGroup} data-testid="issue-actions">
                <Button
                  aria-label={pendingStatus === "done" ? "Closing issue…" : "Close issue"}
                  onClick={(event) => {
                    armHeldClick(event);
                    requestStatus("done");
                  }}
                  pending={statusBusy}
                  variant="ghost"
                >
                  {pendingStatus === "done" ? "Closing…" : smViewport ? "Close issue" : "Close"}
                </Button>
              </div>
            )}
            <HeaderDetailsToggle />
          </div>
        </div>
        <HeaderDetailsPanel>
          <HeaderDetailsRows>
            <HeaderDetailsRow id="advances" label="Advances">
              <IssuePriorityLine disabled={isClosed} issue={issue} />
            </HeaderDetailsRow>
            {issue.created_by == null ? null : (
              <HeaderDetailsRow id="opened-by" label="Opened by">
                <span title={agentText.label(issue.created_by)}>
                  <AgentName actor={issue.created_by} inline />
                </span>
              </HeaderDetailsRow>
            )}
            <HeaderDetailsRow id="route" label="Message route">
              <IssueRouteDetails
                drafts={drafts}
                editing={routeEditing}
                isClosed={isClosed}
                onCancel={cancelRouteEdit}
                onEditingChange={setRouteEditing}
                saving={updateIssue.isPending}
                writing={routeSaving}
              />
            </HeaderDetailsRow>
            <HeaderDetailsRow id="subscribers" label="Subscribers">
              <Button
                aria-expanded={subscribersOpen}
                aria-label={
                  subscribersCounted ? `Subscribers: ${subscriberList.length}` : "Subscribers"
                }
                onClick={() => setSubscribersOpen((open) => !open)}
              >
                {subscribersCounted ? String(subscriberList.length) : "Subscribers"}
              </Button>
            </HeaderDetailsRow>
            <HeaderDetailsRow id="referenced-by" label="Referenced by">
              <Button
                aria-controls={referencesPanelId}
                aria-expanded={referencesOpen}
                onClick={() => setReferencesOpen((open) => !open)}
              >
                {referencesListed === undefined
                  ? "Referenced by"
                  : `Referenced by (${referencesListed})`}
              </Button>
            </HeaderDetailsRow>
            <HeaderDetailsRow id="parent" label="Parent">
              <IssueParentDetails
                drafts={drafts}
                editing={parentEditing}
                isClosed={isClosed}
                onCancel={cancelParentEdit}
                onEditingChange={setParentEditing}
                parent={issue.parent}
                project={issue.project}
                saving={updateIssue.isPending}
                writing={updateIssue.isPending && updateIssue.variables?.parent !== undefined}
              />
            </HeaderDetailsRow>
            <HeaderDetailsRow id="repository" label="Repository">
              <RepoControl
                disabled={isClosed}
                held={updateIssue.isPending}
                issueKey={issue.key}
                project={issue.project}
                repo={issue.repo}
                resolvedRepo={issue.resolved_repo}
              />
            </HeaderDetailsRow>
            <HeaderDetailsRow id="due-date" label="Due date">
              <DueDateControl disabled={isClosed} dueDate={issue.due_date} issueKey={issue.key} />
            </HeaderDetailsRow>
            <HeaderDetailsRow id="components" label="Components">
              <IssueComponentsLine issue={issue} />
            </HeaderDetailsRow>
            {[
              { id: "pull-requests", label: "Pull requests", links: pullRequests },
              { id: "links", label: "Links", links: otherLinks },
            ]
              .filter((row) => row.links.length > 0)
              .map((row) => (
                <HeaderDetailsRow id={row.id} key={row.id} label={row.label}>
                  <CappedGroup
                    className={`flex min-w-0 flex-col items-start gap-1 ${pressClearanceMore}`}
                    label={row.label.toLowerCase()}
                    name={row.id}
                  >
                    {row.links.map((link) => (
                      <span className="flex min-w-0 max-w-full items-center" key={link.url}>
                        <GitHubLink link={link} />
                      </span>
                    ))}
                  </CappedGroup>
                </HeaderDetailsRow>
              ))}
          </HeaderDetailsRows>
          {subscribersOpen ? (
            <SubscribedAgents
              onUnsubscribe={unsubscribe.mutate}
              ownerLabel={issue.key}
              subscribers={subscriberList}
              unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
            />
          ) : null}
          {referencesOpen ? (
            <IssueReferencedBy
              className="mt-3"
              reference={issueReference}
              toggle={{ id: referencesPanelId }}
            />
          ) : null}
        </HeaderDetailsPanel>
      </HeaderDetails>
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
      {subscribersRead.replaced ? (
        <SectionError
          error={subscribers.error}
          message="Subscribed agents unavailable — Envoy listener unreachable."
          reads={[subscribersRead]}
        />
      ) : null}
      {updateState.isError ? (
        <QueryError
          message={pinFailure.message}
          onRetry={pinFailure.retryable ? () => pinGuard.retryLast(updateState) : undefined}
          retrying={updateState.isPending}
        />
      ) : null}
      {unsubscribe.isError ? (
        <QueryError
          message={unsubscribeFailure(unsubscribe.error)}
          onRetry={unsubscribe.retry}
          retrying={unsubscribe.isPending}
        />
      ) : null}
      {releaseClaim.isError ? (
        <QueryError
          message={releaseFailure.message}
          onRetry={releaseFailure.retryable ? releaseClaim.retry : undefined}
          retrying={releaseClaim.isPending}
        />
      ) : null}
      {issueFailure.shown ? (
        <QueryError
          message={
            issueFailure.saving
              ? "Saving…"
              : (doubtedNote(
                  updateIssue.error,
                  "this change to the issue",
                  "saved",
                  "Retry sends what the field holds now as a new write."
                ) ?? "Could not update this issue.")
          }
          onRetry={issueFailure.retry}
          retryRef={issueRetryRef}
          retrying={updateIssue.isPending}
        />
      ) : parentSaveFailed ? (
        <p className={`mt-1 text-sm ${dangerText}`} id="issue-parent-error">
          {parentError}
        </p>
      ) : titleRefusal !== null ? (
        <p className={`mt-1 text-sm ${dangerText}`} id="issue-title-error" role="alert">
          {titleRefusal}
        </p>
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
