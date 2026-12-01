import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useCallback, useId, useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";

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
import { projectsQuery, userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  Artifact,
  ExternalLink,
  IssueDetails,
  UserIssueState,
  UserState,
} from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import {
  ChevronDownIcon,
  dsGhostSelectBox,
  dsOverlaySelect,
} from "../../components/design-controls";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  bgTransparent,
  borderStrongHover,
  dsOrangeText,
  focusBorder,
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
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import {
  type IssueStatus,
  issueStatuses,
  openIssueStatuses,
  statusLabel,
} from "../project/board-model";
import { AgentName, useAgentText } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { useKeymap } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { ApprovalSteps } from "./ApprovalSteps";
import { AssigneeControl } from "./AssigneeControl";
import { ClaimChip } from "./ClaimChip";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { gatedStepEntries, isProjectRoot } from "./gated-steps";
import { HeaderTree } from "./HeaderTree";
import { IssueComponentsLine } from "./IssueComponentsLine";
import { IssueParentDetails, IssueRouteDetails } from "./IssueHeaderForms";
import { IssueHeaderMenu } from "./IssueHeaderMenu";
import { IssueLabels } from "./IssueLabels";
import {
  CollaboratorsValue,
  EmptyValue,
  SidebarGroup,
  SidebarRefusals,
  SidebarRow,
} from "./IssueSidebar";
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
import { StatusIcon } from "./StatusIcon";
import { SubscribedAgents } from "./SubscribedAgents";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";

const titleRefusals = new Set(["CAP_EXCEEDED", "ISSUE_CLOSED"]);

/** Whether `input` is the Status pill's pick alone: that control shows its write in the shell's
 *  indicator and rolls back on a refusal, where every other header field holds its draft and
 *  says why itself. */
function statusPickOnly(input: IssueUpdateInput | undefined): boolean {
  return input !== undefined && Object.keys(input).length === 1 && input.status !== undefined;
}

/** What the shell's indicator names one header write of `key`. */
function issueUpdateLabel(key: string, input: IssueUpdateInput): string {
  const field = Object.keys(input)[0] ?? "field";
  return input.status === undefined ? `${key}: ${field} saved` : `${key} set to ${input.status}`;
}

/** A GitHub pull request link's number, read from its address (`/pull/<n>`), or 0. */
function pullNumber(link: ExternalLink): number {
  return Number(link.url.match(/\/pull\/(\d+)/)?.[1] ?? 0);
}

/**
 * Today's issue header, in the reviewed design (dispatch://INFRA-6758; the design's Part 2, 11.1):
 *
 * 1. The tree (`HeaderTree`): the project, the parent with its title, the issue's key and its
 *    copy control; at its right the pin and Close issue. A closed issue reads "This issue is
 *    closed." above it, with Reopen.
 * 2. The title, whole, at the page-title size; a press or `e` edits it.
 * 3. One line of state: the status as one icon, the priority, the pull request with its state and
 *    checks and "+N more", whose turn it is, and a route that reaches nobody.
 *
 * Every other property stands in the sidebar (the design's 11.2), which this header draws into
 * the page's `sidebar` slot in named groups: People, Labels, Where it sits, Review, Code and
 * About. Nothing is behind a Details panel.
 */
export function IssueHeader({
  documentArtifact,
  isClosed,
  issue,
  onRevealSidebar,
  priorityWrite,
  sidebar = null,
  sidebarFolded = false,
  state,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  /** Opens the sidebar's place where it is folded, so an editor the header opens in it shows
   *  (`IssuePage`); absent where the place never folds. */
  onRevealSidebar?: () => void;
  /** The page's one priority write, shared with the keyboard's `0`–`3` and the palette's Set
   *  priority rows, so a refusal of any of them is reported once and by this header. */
  priorityWrite: IssuePriorityWrite;
  /** Where the page places the sidebar (`IssuePage`); null until it is mounted, and on a host
   *  that draws no sidebar. */
  sidebar?: HTMLElement | null;
  /** Whether the page has folded the sidebar away (`SidebarFold`, closed): a refusal a row of it
   *  holds is then said under this header's state line, named by its row. */
  sidebarFolded?: boolean;
  state: UserIssueState;
}): ReactNode {
  const queryClient = useQueryClient();
  const [editingTitle, setEditingTitle] = useState(false);
  // Whether the route's and the parent's editors in the sidebar are open: the header holds
  // them, so the "⋯" menu's Set the parent opens one of them in a sidebar the header does not
  // own. The Advances picker saves its draft as it closes, which a press outside it does, so it
  // needs no such hold.
  const [routeEditing, setRouteEditing] = useState(false);
  const [parentEditing, setParentEditing] = useState(false);
  /** What each row of the sidebar holds that Dispatch refused, by that row's label: said under
   *  the state line below while the sidebar is folded out of sight, since a write refused there
   *  would otherwise roll back with no word anywhere. */
  const [refusals, setRefusals] = useState<Readonly<Record<string, string>>>({});
  const reportRefusal = useCallback((label: string, refusal: string | null) => {
    setRefusals((current) => {
      if ((current[label] ?? null) === refusal) return current;
      const { [label]: _gone, ...rest } = current;
      return refusal === null ? rest : { ...rest, [label]: refusal };
    });
  }, []);
  // In the order the rows reported them, which is the order the sidebar draws them.
  const refusedRows = Object.entries(refusals);
  /** The route a save landed with when Dispatch kept no answer for it, and the issue's sequence
   *  then, until the issue is read again (`onSuccess`): the route's warnings would otherwise
   *  judge the route the issue held before the save. */
  const [routeUnread, setRouteUnread] = useState<{ route: string; seq: number } | null>(null);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [referencesOpen, setReferencesOpen] = useState(false);
  const agentText = useAgentText();
  const subscribers = useQuery({
    queryKey: ["subscribers", issue.key],
    queryFn: () => api.getIssueSubscribers(issue.key),
  });
  const subscriberList = subscribers.isError ? [] : (subscribers.data ?? []);
  // The count is a claim about who is subscribed, so only a read that answered makes it.
  const subscribersCounted = !subscribers.isError && subscribers.data !== undefined;
  // Every write here names `write` before its callbacks: its answer and its variables are what
  // the callbacks below read.
  const unsubscribe = useKeyedWrite({
    // An unsubscribe made again after one that landed finds the session no longer subscribed
    // (`404 SUBSCRIBER_NOT_FOUND`), which is the unsubscribe done (`removedEvenIfGone`).
    method: "DELETE",
    write: (sessionId: string, bounds) =>
      removedEvenIfGone(
        api.unsubscribeIssueSession(issue.key, sessionId, bounds),
        isSubscriberNotFound
      ),
    inline: true,
    label: (sessionId) =>
      `${agentText.sessionText(sessionId, subscriberList.find((row) => row.session_id === sessionId)?.title)} unsubscribed from ${issue.key}`,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["subscribers", issue.key] });
    },
  });
  const releaseClaim = useKeyedWrite({
    // A release made again after one that landed needs no `removedEvenIfGone`: Dispatch answers a
    // release of an issue nobody holds with the issue, as it answers the first.
    method: "DELETE",
    write: (_variables, bounds) => api.releaseIssueClaim(issue.key, bounds),
    inline: true,
    label: () => `Claim on ${issue.key} released`,
    onSuccess: (next) => {
      if (next !== null) mergeIssue(queryClient, next);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    },
  });
  // Every status write of the header - the select, Close, Reopen and the palette's rows - goes
  // through the rule's question (`useIssueStatusMove`): a dry run first for an issue with a
  // parent or an open child, then the write below, or the question where Dispatch's rule would
  // refuse it.
  const statusMove = useIssueStatusMove(issue);
  // A title, route, parent or close the header shows refused itself, beside its draft; a status
  // pick is a control, so its refusal is the shell's (`PendingWritesIndicator`), and the pick
  // rolls back. Every field write goes in the issue's line (`issue:<key>`), so an older one still
  // being tried never lands after a newer one, whatever left the page meanwhile. A landing with no
  // answer to give is merged by reading the issue again.
  const updateIssue = useKeyedWrite({
    inline: (input) => !statusPickOnly(input),
    label: (input) => issueUpdateLabel(issue.key, input),
    target: () => `issue:${issue.key}`,
    request: (input: IssueUpdateInput) => issuePatchRequest(issue.key, input),
    // A status the page took for one the rule could not refuse, which Dispatch refused under it
    // all the same, asks as a refused dry run does (`statusMove.onError`).
    onError: (error, input) => {
      statusMove.onError(error, issue.key, input);
    },
    onSettled: (_data, error) => {
      drafts.onIssueSettled(error);
    },
    onSuccess: (next, input) => {
      if (next === null) {
        if (input.route !== undefined) {
          setRouteUnread({ route: input.route ?? "", seq: issue.last_seq });
        }
        void queryClient.invalidateQueries({ queryKey: ["issue", issue.key] });
      } else {
        mergeIssue(queryClient, next);
      }
      drafts.onIssueSuccess(next ?? issue, input);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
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
  // A status write is out, or the rule's question is checking or asking about one: no second
  // status write can start.
  const statusBusy = updateIssue.isPending || statusMove.pending !== undefined;
  // Palette-only: closing and reopening an issue are too consequential for a single key, so they
  // are reachable from `$mod+k` alone, through the same handlers and the same guards as the
  // Close and Reopen buttons below. `IssuePage` pushes the `issue` scope these are offered under.
  useKeymap("issue", [
    {
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => requestStatus("done"),
      // `disabled={statusBusy}` on the button, and `isClosed` decides whether it is rendered at
      // all; a row offered while a status write is in flight would submit a second one.
      when: () => !isClosed && !statusBusy,
    },
    {
      id: "reopen",
      keys: [],
      label: "Reopen issue",
      run: () => requestStatus("backlog"),
      when: () => isClosed && !statusBusy,
    },
    ...([0, 1, 2, 3] as const).map((level) => ({
      id: `set-p${level}`,
      keys: [],
      label: `Set priority P${level}`,
      run: () => priorityWrite.submit(level),
      // The same condition as `PriorityEditor`'s `disabled` below.
      when: () => !(isClosed || updateIssue.isPending),
    })),
  ]);
  // The status the select and the closed line show while it is out: the one the rule's question
  // is checking or asking about, else the one the write is saving.
  const checkingStatus = statusMove.pending;
  const statusSaving =
    checkingStatus !== undefined ||
    (updateIssue.isPending && updateIssue.variables?.status !== undefined);
  const routeSaving = updateIssue.isPending && updateIssue.variables?.route !== undefined;
  // A route saved with no answer stands for the issue until the issue is read again: until then
  // the issue's own route, and the reach Dispatch judged for it, are the route before the save.
  const routeAwaitsRead =
    routeUnread !== null &&
    routeUnread.seq === issue.last_seq &&
    routeUnread.route !== (issue.route ?? "");
  const pendingStatus =
    checkingStatus ?? (statusSaving ? updateIssue.variables?.status : undefined);
  const selectableStatuses = isClosed ? issueStatuses : openIssueStatuses;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  // The detail carries waiting_on on every open ask; a response without it cannot say whose
  // turn it is, so the indicator stays off rather than shown wrong.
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
  // The one shared read of the projects, under the key the shell's sidebar and the search
  // palette already hold, so the daemon's `project.updated` publish refreshes these steps with
  // no reload and the header makes no second, per-issue read. While that read is pending or
  // failed there is no row, so the steps are empty and the header draws its one chip below
  // rather than claiming a gate it has not read. Only a root of the issue's project has steps at
  // all (`isProjectRoot`: no parent, or a parent of another project), so a child issue does not
  // ask for the list: a disabled query still reads whatever the shared cache holds, and a child
  // draws the single chip either way.
  const projects = useQuery({ ...projectsQuery(), enabled: isProjectRoot(issue) });
  const projectRow = projects.data?.find((candidate) => candidate.key === issue.project);
  const entries = gatedStepEntries(projectRow, issue);
  // Which document a step reviews is `gated-steps.ts`'s to say, so the chip asks the drawn
  // entries rather than the gate's words: a gate that names no step for the primary document
  // leaves that document's own state and its two controls to the chip.
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  const showApprovalActions =
    documentArtifact?.approval !== undefined &&
    (documentArtifact.approval.state !== "draft" || approvalRequestOpen);
  const pinGuard = useSubmitGuard();
  const updateState = useKeyedWrite({
    // A read of the state asked while the pin is out could be answered before Dispatch takes it,
    // with the pin as it was: it waits for the answer, for at most `SEND_DEADLINE_MS`. The state
    // is the viewer's alone, so the wait keeps back nobody else's change.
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
      // Over any read of the state still out, asked before the answer (`replaceQueryData`).
      replaceQueryData<UserState>(queryClient, userStateQuery().queryKey, (current) => ({
        ...current,
        [issue.key]: next,
      }));
    },
  });
  const saveTitleOnEnter = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === "Enter") {
      event.currentTarget.blur();
    }
  };
  // The one way each editor of Details gives up an edit: its own Cancel and Escape, and Details
  // closing over it.
  const cancelRouteEdit = () => {
    drafts.discardRoute();
    setRouteEditing(false);
  };
  const cancelParentEdit = () => {
    drafts.discardParent();
    setParentEditing(false);
  };
  // A refused parent save (PARENT_INPUT, ISSUE_CLOSED) renders the server's reason inline,
  // like a route validation error, instead of the generic update failure line. One the reader
  // stopped may have been saved; the editor has closed, and saving it again is a press of its own
  // (`requestParentSubmit`).
  const parentSaveFailed = updateIssue.isError && updateIssue.variables?.parent !== undefined;
  const parentError =
    updateIssue.error instanceof SendStoppedError
      ? stoppedWriteNote("the new parent", "saved", {
          anew: "Saving it again sends it as a new write.",
        })
      : apiErrorMessage(updateIssue.error, "Could not save parent.");
  // A title Dispatch refused (CAP_EXCEEDED past ISSUE_TITLE_MAX, ISSUE_CLOSED) shows its reason
  // with no Retry, since the same title is refused every time; any other failure keeps the generic
  // line and its Retry.
  const titleRefusal =
    updateIssue.isError &&
    updateIssue.variables?.title !== undefined &&
    apiErrorCodeIn(updateIssue.error, titleRefusals)
      ? updateIssue.error.message
      : null;
  const issueReference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const referencesPanelId = useId();
  const pullRequests: ExternalLink[] = [];
  const otherLinks: ExternalLink[] = [];
  for (const link of issue.external_links ?? []) {
    (isPullRequestLink(link) ? pullRequests : otherLinks).push(link);
  }
  // The header's one pull request (the design's Part 2, 11.1 row 5): the one Dispatch attributed
  // to the issue, else the link with the highest number. The others are one press away, in the
  // sidebar's Code group.
  const attributed: ExternalLink | undefined =
    issue.pull_request === undefined ? undefined : { kind: "url", url: issue.pull_request.url };
  const headerPullRequest =
    attributed ??
    pullRequests.reduce<ExternalLink | undefined>(
      (best, link) => (best === undefined || pullNumber(link) > pullNumber(best) ? link : best),
      undefined
    );
  const morePullRequests = pullRequests.filter(
    (link) => link.url !== headerPullRequest?.url
  ).length;
  const pullRequestNode =
    headerPullRequest === undefined ? null : (
      <span className="flex min-w-0 max-w-full items-center gap-2" data-header-pull-request="">
        <GitHubLink link={headerPullRequest} />
        {morePullRequests === 0 ? null : (
          <a className={`shrink-0 text-xs ${linkText} ${linkHoverText}`} href="#issue-sidebar-code">
            +{morePullRequests} more
          </a>
        )}
      </span>
    );
  const quietRouteMarkers =
    routeSaving || routeAwaitsRead ? null : (
      <>
        <UnresponsiveRouteMarker issue={issue} showRoute />
        {issue.route !== null && issue.route_status === "unknown" ? (
          issue.route_status_reason === "refilling" ? (
            <span
              className={`text-xs ${textMutedOnSurface}`}
              data-testid="issue-route-refilling"
              title="The Envoy listener is refilling its agent list, so Dispatch cannot tell yet whether anyone receives this route."
            >
              Route reach unknown: {AGENT_LIST_REFILLING}
            </span>
          ) : (
            <RouteReachUnknownMarker testId="issue-route-unknown" />
          )
        ) : null}
      </>
    );
  const linkList = (name: string, label: string, links: ExternalLink[]) =>
    links.length === 0 ? (
      <EmptyValue>None</EmptyValue>
    ) : (
      <CappedGroup className="flex min-w-0 flex-col items-start gap-1" label={label} name={name}>
        {links.map((link) => (
          <span className="flex min-w-0 max-w-full items-center" key={link.url}>
            <GitHubLink link={link} />
          </span>
        ))}
      </CappedGroup>
    );
  const quietButton = `inline-flex h-7 items-center rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`;
  const blockers = issue.blocked_by ?? [];
  // What the issue blocks, and every issue under it, read from the issue read itself: its
  // `blocks`, and the subtree counts each of its children carries (the design's Part 2, 11.2,
  // "Where it sits"; no read of its own).
  const blocked = issue.blocks ?? [];
  const children = issue.children ?? [];
  const underIt = children.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  const keyList = (keys: readonly string[], name: string, label: string) =>
    keys.length === 0 ? (
      <EmptyValue>None</EmptyValue>
    ) : (
      <CappedGroup className="flex min-w-0 flex-col items-start gap-1" label={label} name={name}>
        {keys.map((key) => (
          <Link
            className={`${linkText} ${linkHoverText}`}
            key={key}
            to={buildIssuePath({ key, kind: "issue" })}
          >
            {key}
          </Link>
        ))}
      </CappedGroup>
    );
  // The sidebar (the design's Part 2, 11.2): every property Details held, in named groups that
  // always show. The page places it (`IssuePage`): in the margin's column above Comments and
  // Pinned on a desktop, beside the body while that margin is collapsed, under the header folded
  // to one line from 761 to 1279 px, after the body on a phone. It is drawn from here because its
  // editors - the route, the parent - share this header's one write of the issue.
  const sidebarGroups = (
    // As many columns of groups as the sidebar's place holds: one in a column, two or more where
    // it opens under the header, so it costs the body little height there.
    <div
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(min(18rem,100%),1fr))] gap-x-8 gap-y-4"
      data-issue-sidebar=""
    >
      <SidebarGroup title="People">
        <SidebarRow label="Assignee">
          <AssigneeControl
            assignee={issue.assignee}
            disabled={isClosed || updateIssue.isPending}
            issueKey={issue.key}
          />
        </SidebarRow>
        <SidebarRow label="Claimed by">
          {issue.claim === null ? (
            <EmptyValue>No one</EmptyValue>
          ) : (
            <>
              <ClaimChip claim={issue.claim} liveness={issue} />
              <button
                aria-label={`Release the claim on ${issue.key}`}
                className={quietButton}
                disabled={releaseClaim.isPending}
                onClick={() => releaseClaim.mutate()}
                title="Release this claim so another agent can take the issue"
                type="button"
              >
                {releaseClaim.isPending ? "Releasing…" : "Release"}
              </button>
            </>
          )}
        </SidebarRow>
        <SidebarRow label="Messages go to">
          <IssueRouteDetails
            drafts={drafts}
            editing={routeEditing}
            isClosed={isClosed}
            onCancel={cancelRouteEdit}
            onEditingChange={setRouteEditing}
            saving={updateIssue.isPending}
          />
          {quietRouteMarkers}
        </SidebarRow>
        <SidebarRow label="Collaborators">
          <CollaboratorsValue issueKey={issue.key} />
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="Labels">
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
      </SidebarGroup>
      <SidebarGroup title="Where it sits">
        <SidebarRow label="Advances">
          <IssuePriorityLine disabled={isClosed} issue={issue} />
        </SidebarRow>
        <SidebarRow label="Parent">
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
        </SidebarRow>
        <SidebarRow label="Progress">
          {issue.progress === undefined ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <ProgressChips bar progress={issue.progress} />
          )}
        </SidebarRow>
        <SidebarRow label="All under it">
          {children.length === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <span data-sidebar-under-it="">{`${underIt.done} of ${underIt.total} done`}</span>
          )}
        </SidebarRow>
        <SidebarRow label="Blocked by">{keyList(blockers, "blocked-by", "blockers")}</SidebarRow>
        <SidebarRow label="Blocks">{keyList(blocked, "blocks", "blocked issues")}</SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="Review">
        <div className="flex min-w-0 flex-wrap items-center gap-2" data-testid="issue-review">
          {/* A root issue of a gated project reads its gate step by step; the chip stays beside
              those steps whenever no step drawn reviews the primary document, so an open request
              on that document can always be answered here. Every other issue keeps the chip. */}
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
          {documentArtifact === undefined && entries.length === 0 ? (
            <EmptyValue>Not requested</EmptyValue>
          ) : null}
        </div>
      </SidebarGroup>
      <SidebarGroup id="issue-sidebar-code" title="Code">
        <SidebarRow label="Pull requests">
          {linkList("pull-requests", "pull requests", pullRequests)}
        </SidebarRow>
        <SidebarRow label="Links">{linkList("links", "links", otherLinks)}</SidebarRow>
        <SidebarRow label="Repository">
          <RepoControl
            disabled={isClosed || updateIssue.isPending}
            issueKey={issue.key}
            project={issue.project}
            repo={issue.repo}
            resolvedRepo={issue.resolved_repo}
          />
        </SidebarRow>
        <SidebarRow label="Components">
          <IssueComponentsLine issue={issue} />
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="About">
        <SidebarRow label="Opened by">
          {issue.created_by == null ? (
            <EmptyValue>Unknown</EmptyValue>
          ) : (
            <span title={agentText.label(issue.created_by)}>
              <AgentName actor={issue.created_by} inline />
            </span>
          )}
        </SidebarRow>
        <SidebarRow label="Updated">
          <Timestamp at={issue.updated_at} />
        </SidebarRow>
        <SidebarRow label="Referenced by">
          {issue.referenced_by_count === 0 ? (
            <EmptyValue>0</EmptyValue>
          ) : (
            <button
              aria-controls={referencesPanelId}
              aria-expanded={referencesOpen}
              aria-label={`Referenced by (${issue.referenced_by_count})`}
              className={quietButton}
              onClick={() => setReferencesOpen((open) => !open)}
              type="button"
            >
              {issue.referenced_by_count}
            </button>
          )}
        </SidebarRow>
      </SidebarGroup>
      {referencesOpen ? (
        <div className="col-span-full">
          <ReferencedBy reference={issueReference} toggle={{ id: referencesPanelId }} />
        </div>
      ) : null}
    </div>
  );
  const sidebarContent = (
    <SidebarRefusals.Provider value={reportRefusal}>{sidebarGroups}</SidebarRefusals.Provider>
  );

  return (
    // `data-issue-header` is load-bearing for the keyboard: the `issue` scope's bindings find
    // the Status, priority, labels, title and pin controls through it, and scoping to it is
    // what keeps a child issue's row in the Children tab, which carries the same accessible
    // names, out of their reach.
    <header className="mb-4 min-w-0" data-issue-header="" data-testid="issue-header">
      {isClosed ? (
        <div
          className={`mb-2 flex flex-wrap items-center justify-between gap-2 rounded-lg px-3 py-2 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
        >
          <span>This issue is closed.</span>
          <button
            aria-label="Reopen issue"
            className={`h-7 rounded-md px-3 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
            disabled={statusBusy}
            onClick={() => requestStatus("backlog")}
            title="Reopen into Backlog"
            type="button"
          >
            {pendingStatus === "backlog" ? "Reopening…" : "Reopen"}
          </button>
        </div>
      ) : null}
      {/* Line one: the tree, then at its right the pin and Close issue (the design's 11.1 rows
          1 and 9). */}
      <div className="flex min-w-0 flex-wrap items-center gap-2" data-testid="issue-identity">
        <HeaderTree issue={issue} />
        <span className="ml-auto flex shrink-0 items-center gap-2" data-testid="issue-actions">
          <PinButton
            disabled={updateState.isPending}
            label={state.pinned ? "Unpin issue" : "Pin issue"}
            onClick={() => pinGuard.guard(() => updateState.mutate(!state.pinned))}
            pinned={state.pinned}
          />
          {isClosed ? null : (
            <button
              aria-label="Close issue"
              className={`ds-control h-7 shrink-0 rounded-md px-2 text-sm font-medium max-md:h-9 ${textSecondaryHoverToPrimary} ${secondaryButtonDisabledText}`}
              disabled={statusBusy}
              onClick={() => requestStatus("done")}
              type="button"
            >
              {pendingStatus === "done" ? "Closing…" : "Close issue"}
            </button>
          )}
          <IssueHeaderMenu
            agentsFollowing={subscribersCounted ? subscriberList.length : undefined}
            issueKey={issue.key}
            onAgentsFollowing={() => setSubscribersOpen((open) => !open)}
            onSetParent={() => {
              setParentEditing(true);
              onRevealSidebar?.();
            }}
            setParentDisabled={isClosed}
          />
        </span>
      </div>
      {subscribersOpen ? (
        <div className="mt-2">
          <SubscribedAgents
            onUnsubscribe={(sessionId) => unsubscribe.mutate(sessionId)}
            ownerLabel={issue.key}
            subscribers={subscriberList}
          />
        </div>
      ) : null}
      {/* The title, then the one line of state. At 760 px and below the state stands before the
          title and the pull request after it, so a 1,000-character title never pushes the
          status off the first screen (the design's 11.1, "Order"). */}
      <div className="mt-1 flex min-w-0 flex-col gap-2">
        <div className="flex min-w-0 items-start">
          {editingTitle ? (
            <input
              aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
              aria-label="Issue title"
              className={`-mx-[5px] min-w-0 flex-1 rounded-md border px-1 text-xl leading-7 font-semibold outline-none ${borderTransparent} ${bgTransparent} ${textPrimaryOnSurface} ${borderStrongHover} ${focusBorder}`}
              disabled={isClosed}
              maxLength={ISSUE_TITLE_MAX}
              onBlur={() => {
                drafts.requestTitleSubmit();
                setEditingTitle(false);
              }}
              onChange={(event) => drafts.writeTitle(event.target.value)}
              onKeyDown={(event) => {
                // A key that ends an input method's composition - the Enter that takes the word
                // composed, the Escape that drops it - is no key of the reader's: it neither
                // writes the title nor closes its editor. Safari sends it after its
                // compositionend, with `isComposing` false and keyCode 229 (`inputMethodKey`).
                if (inputMethodKey(event)) return;
                if (event.key === "Escape") {
                  drafts.discardTitle();
                  setEditingTitle(false);
                  return;
                }
                saveTitleOnEnter(event);
              }}
              ref={(node) => node?.focus()}
              value={drafts.title}
            />
          ) : (
            <h1
              className={`-mx-[5px] min-w-0 flex-1 break-words rounded-md border px-1 text-xl leading-7 font-semibold ${borderTransparent} ${textPrimaryOnSurface} ${
                isClosed ? "" : `cursor-text ${borderStrongHover}`
              }`}
              onClick={() => {
                if (!isClosed) {
                  setEditingTitle(true);
                }
              }}
              onFocus={() => {
                if (!isClosed) {
                  setEditingTitle(true);
                }
              }}
              onKeyDown={(event) => {
                if (!isClosed && (event.key === "Enter" || event.key === " ")) {
                  event.preventDefault();
                  setEditingTitle(true);
                }
              }}
              tabIndex={isClosed ? -1 : 0}
            >
              {drafts.title}
            </h1>
          )}
        </div>
        <div
          className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 max-[760px]:order-first"
          data-testid="issue-state"
        >
          {/* The status as one compact icon with no word beside it (dispatch://INFRA-6758 R2;
              the architect's ruling of 2026-11-30: the header too): the status is the select's
              value, which a screen reader reads with its name, and its menu lists each status
              by its word. On a closed issue it is a value to read; Reopen is its one act. */}
          <span
            className={`${dsGhostSelectBox} border ${borderDefault}`}
            data-header-status={pendingStatus ?? issue.status}
            title={statusLabel((pendingStatus ?? issue.status) as IssueStatus)}
          >
            <span className="inline-flex">
              <StatusIcon status={pendingStatus ?? issue.status} />
            </span>
            {isClosed ? null : <ChevronDownIcon />}
            <select
              aria-label="Status"
              className={dsOverlaySelect}
              disabled={isClosed || statusBusy}
              onChange={(event) => requestStatus(event.target.value)}
              value={pendingStatus ?? issue.status}
            >
              {selectableStatuses.map((status) => (
                <option key={status} value={status}>
                  {statusLabel(status)}
                </option>
              ))}
            </select>
          </span>
          <PriorityEditor
            disabled={isClosed || updateIssue.isPending}
            issueKey={issue.key}
            variant="design"
            write={priorityWrite}
          />
          <span className="contents max-[760px]:hidden">{pullRequestNode}</span>
          {/* Whose turn it is: what waits on the reader in the one orange, as a dot and words
              with no fill, and what waits on agents in the quiet grey (the design's Part 5,
              21.2 rule 7, and 22.4 row 9). */}
          {whoseTurn === null ? null : (
            <span
              className={`inline-flex h-7 shrink-0 items-center gap-2 text-xs font-semibold ${
                waitingForHuman.length > 0 ? dsOrangeText : textMutedOnSurface
              }`}
              data-testid="issue-whose-turn"
            >
              {waitingForHuman.length > 0 ? (
                <span aria-hidden="true" className="size-2 rounded-full bg-current" />
              ) : null}
              {whoseTurn}
            </span>
          )}
          {routeSaving || routeAwaitsRead ? null : (
            <UnreachableRouteMarker issue={issue} showRoute />
          )}
        </div>
        {pullRequestNode === null ? null : (
          <div className="min-w-0 min-[761px]:hidden">{pullRequestNode}</div>
        )}
      </div>
      {/* A refusal a sidebar row holds, while that sidebar is folded away: its words under the
          state line, in red, named by its row ("Repository: …"), with no Retry, which nothing
          here can press (the design's Part 2, 11.6). Opened again, the row says it itself. A
          failed read is no refusal and stays in its row. */}
      {!sidebarFolded || refusedRows.length === 0 ? null : (
        <div className="mt-2 min-w-0 space-y-1" data-testid="issue-sidebar-refusals">
          {refusedRows.map(([label, refusal]) => (
            <p
              className={`text-sm [overflow-wrap:anywhere] ${dangerText}`}
              key={label}
              role="alert"
            >
              {label}: {refusal}
            </p>
          ))}
        </div>
      )}
      {sidebar === null ? null : createPortal(sidebarContent, sidebar)}
      {drafts.titleError === null ? null : (
        <p className={`mt-1 text-sm ${dangerText}`} id="issue-title-help">
          {drafts.titleError}
        </p>
      )}
      {statusSaving ? (
        <span className={`mt-1 block text-xs ${textMutedOnSurface}`} role="status">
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
          // A title or a route save. Its Retry is the field's own submit (`drafts.retry`): a press
          // of its own, of what the field holds now, so a stopped save is never made again under
          // its key from here.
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
      {/* The rule's question and the notes it leaves: a status the rule stops asks here, and the
          answer it gives is written from here (`parent-status/IssueStatusNotes`). */}
      <IssueStatusNotes
        issueKey={issue.key}
        noteClassName={`mt-1 text-sm ${dangerText}`}
        statusMove={statusMove}
      />
    </header>
  );
}
