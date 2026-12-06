import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useCallback, useId, useState } from "react";
import { createPortal } from "react-dom";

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
import type {
  Artifact,
  ExternalLink,
  IssueDetails,
  UserIssueState,
  UserState,
} from "../../api/types";
import {
  ChevronDownIcon,
  CloseIssueIcon,
  dsGhostControl,
  dsGhostTrigger,
} from "../../components/design-controls";
import { focusOnMount } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { StatusGlyph } from "../../components/StatusGlyph";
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
  dangerText,
  focusVisibleRing,
  secondaryButtonDisabledText,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import {
  type IssueStatus,
  issueStatuses,
  openIssueStatuses,
  statusLabel,
} from "../project/board-model";
import { useAgentText } from "../refs/AgentName";
import { buildDispatchReference } from "../refs/routes";
import { useKeymap } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { HeaderPullRequest } from "./HeaderPullRequest";
import { HeaderTree } from "./HeaderTree";
import { IssueHeaderMenu } from "./IssueHeaderMenu";
import { SidebarRefusals } from "./IssueSidebar";
import { IssueSidebarGroups } from "./IssueSidebarGroups";
import { PriorityEditor } from "./PriorityControl";
import { IssueStatusNotes } from "./parent-status/IssueStatusNotes";
import { useIssueStatusMove } from "./parent-status/useIssueStatusMove";
import { stateForIssue } from "./pins";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "./RouteReach";
import { SubscribedAgents } from "./SubscribedAgents";
import { useIssueBlockedBy } from "./useIssueBlockedBy";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";

const titleRefusals = new Set(["CAP_EXCEEDED", "ISSUE_CLOSED"]);

/** The Status list's trigger carries this attribute, valued with the status it shows (`Todo`
 *  shows `todo`): the issue page's `s` and Escape find the trigger by it, since the shared list
 *  hands out no element of its own, and a reader outside the page (the docs' screenshots) reads
 *  the status off it as it read a select's value. */
const STATUS_TRIGGER_ATTRIBUTE = "data-issue-status";
/** The Status list's trigger (`STATUS_TRIGGER_ATTRIBUTE`). */
export const STATUS_TRIGGER_SELECTOR = `[${STATUS_TRIGGER_ATTRIBUTE}]`;

/** The Status list's marks: its trigger's attribute, valued with the status it shows. */
function statusMarks(shown: string): ListMarks {
  return { trigger: { [STATUS_TRIGGER_ATTRIBUTE]: shown } };
}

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
function _pullNumber(link: ExternalLink): number {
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
  // The issues this one waits on, which the sidebar's Blocked by row edits (root R13, "nothing
  // becomes read-only"): its draft and its write are held here with the other editors', so the
  // row keeps what the reader typed and the refusal that landed while the sidebar was folded.
  const [blockedByEditing, setBlockedByEditing] = useState(false);
  const [blockedByDraft, setBlockedByDraft] = useState("");
  const blockedByWrite = useIssueBlockedBy(issue.key, () => setBlockedByEditing(false));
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
  const [_referencesOpen, _setReferencesOpen] = useState(false);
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
  // Every status write of the header - the Status pick, Close, Reopen and the palette's rows - goes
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
  // A write of the header's fields is out - its status, title, route or parent - or the rule's
  // question is checking or asking about a status: no second status write can start.
  const statusBusy = updateIssue.isPending || statusMove.pending !== undefined;
  // Palette-only: closing and reopening an issue are too consequential for a single key, so they
  // are reachable from `$mod+k` alone, through the same handlers and the same guards as the
  // Close and Reopen buttons below. `IssuePage` pushes the `issue` scope these are offered under.
  // Each is a write of the issue and moves nobody: the palette that offers it took the focus.
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => requestStatus("done"),
      // The button is held (`heldPress`) while a write of the header's fields or the rule's
      // question is out (`statusBusy`), and `isClosed` decides whether it is rendered at all; a
      // row offered while a status write is in flight would submit a second one.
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
  // The status the Status pick and the closed line show while it is out: the one the rule's question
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
  // The status the Status shows: `pendingStatus`, else the issue's.
  const shownStatus = pendingStatus ?? issue.status;
  const [statusOpen, setStatusOpen] = useState(false);
  // A closed issue's Status takes no pick, and while a write of the header's fields is out, or the
  // rule's question is checking or asking about a status (`statusBusy`), it takes no second one.
  // Either way it is held (`aria-disabled`), never disabled: it keeps the focus the reader's pick
  // handed back to it, and a press of it opens nothing.
  const statusHeld = isClosed || statusBusy;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  // The detail carries waiting_on on every open ask; a response without it cannot say whose
  // turn it is, so the indicator stays off rather than shown wrong.
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const waitingOnAgents = openAsks.length - waitingOnHuman(openAsks).length;
  // What waits on the reader is the Dashboard's items - the open questions, the approval items,
  // the review decisions waiting on them and the unread threads
  // (`dashboard/useWaitingItems.ts`) - which is the new page's count and the approved one (the
  // design's 11.1 row 6; its section 5 recorded that the two pages counted this differently,
  // today's from the open asks waiting on a person alone). Both pages write it the same way
  // now, "Waiting on you · N", with the design language's middle dot where brackets stood.
  const waitingOnYou = useWaitingItems(issue.key).items.length;
  const whoseTurn =
    waitingOnYou > 0
      ? `Waiting on you · ${waitingOnYou}`
      : openAsks.length === 0 || !knowsWhoseTurn || waitingOnAgents === 0
        ? null
        : `Waiting on agents · ${waitingOnAgents}`;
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
  const _issueReference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const _referencesPanelId = useId();
  const titleId = useId();
  const pullRequestNode = <HeaderPullRequest issue={issue} />;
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
  const _quietButton = `ds-control inline-flex h-7 items-center rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 max-md:h-9 ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`;
  // The sidebar (the design's Part 2, 11.2): every property Details held, in the groups both
  // issue pages draw (`IssueSidebarGroups`). The page places it (`IssuePage`): in the margin's
  // column above Comments and Pinned on a desktop, beside the body while that margin is
  // collapsed, under the header folded to one line from 761 to 1279 px, after the body on a
  // phone. It is drawn from here because its editors - the route, the parent - share this
  // header's one write of the issue. Today's page keeps Referenced by in About; the new page
  // has the foot of its own page for it (the design's 11.4).
  const sidebarContent = (
    <SidebarRefusals.Provider value={reportRefusal}>
      <IssueSidebarGroups
        blockedBy={{
          draft: blockedByDraft,
          editing: blockedByEditing,
          onDraft: setBlockedByDraft,
          onEditing: setBlockedByEditing,
          write: blockedByWrite,
        }}
        claim={{ release: () => releaseClaim.mutate(), releasing: releaseClaim.isPending }}
        documentArtifact={documentArtifact}
        drafts={drafts}
        isClosed={isClosed}
        issue={issue}
        labels={{
          save: (next) => labelsMutation.mutateAsync(next),
          saving: labelsMutation.isPending,
        }}
        onParentEditing={setParentEditing}
        onRouteEditing={setRouteEditing}
        parentEditing={parentEditing}
        routeEditing={routeEditing}
        routeMarkers={quietRouteMarkers}
        saving={updateIssue.isPending}
      />
    </SidebarRefusals.Provider>
  );

  return (
    // `data-issue-header` is load-bearing for the keyboard: the `issue` scope's bindings find
    // the Status, priority, labels, title and pin controls through it, and scoping to it is
    // what keeps a child issue's row in the Children tab, which carries the same accessible
    // names, out of their reach.
    //
    // The title's rule and the padding inside it stand 5 px to each side of the column, which
    // the title pulls itself out by so its words start at the column's edge. That pull is
    // given back here and on each box between, so no box of the header draws past its own
    // (Part 5, 21.2): the rule stands in the page's own inset, as it does on the new page,
    // where the header's inset holds it.
    <header className="-mx-1 mb-4 min-w-0 px-1" data-issue-header="" data-testid="issue-header">
      {isClosed ? (
        // The closed line stands on the card's neutral surface, never on a yellow fill: yellow
        // says an issue in progress or in review and nothing else (the design's Part 5, 21.2
        // rule 7, and 15 "the closed line is neutral"; step 9's review, fix 32). Reopen is a
        // ghost control, as every act of the header is (rule 3; fix 17).
        <div
          className={`mb-2 flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-sm ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnSurface}`}
        >
          <span>This issue is closed.</span>
          <button
            aria-label="Reopen issue"
            className={dsGhostControl}
            // Held, not disabled, while a write of the header's fields or the rule's question is
            // out (`statusBusy`): the pressed Reopen keeps the keyboard focus, and a second press
            // sends nothing.
            {...heldPress(statusBusy, () => requestStatus("backlog"))}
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
            design
            disabled={updateState.isPending}
            label={state.pinned ? "Unpin issue" : "Pin issue"}
            onClick={() => pinGuard.guard(() => updateState.mutate(!state.pinned))}
            pinned={state.pinned}
          />
          {isClosed ? null : (
            // Below 768 px it is its mark alone, with its words in its name and drawn nowhere,
            // as the pin beside it is: drawn, "Close issue" took more room than the row has at
            // 390 px and fell onto a row of its own under the tree (step 9's review, fix 7; the
            // design's Part 5, 21.2 rule 9). `ds-control` keeps its 44 px press square.
            <button
              aria-label="Close issue"
              className={`ds-control flex h-7 shrink-0 items-center justify-center rounded-md px-2 text-sm font-medium max-md:h-9 max-md:w-9 ${textSecondaryHoverToPrimary} ${secondaryButtonDisabledText}`}
              // Held, not disabled, while a write of the header's fields or the rule's question
              // is out (`statusBusy`): the pressed Close keeps the keyboard focus, and a second
              // press sends nothing.
              {...heldPress(statusBusy, () => requestStatus("done"))}
              type="button"
            >
              <CloseIssueIcon className="md:hidden" />
              <span className="max-md:sr-only">
                {pendingStatus === "done" ? "Closing…" : "Close issue"}
              </span>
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
          status off the first screen (the design's 11.1, "Order"). Below 768 px the two lines
          stand 12 px apart, not 8: each control there is 36 px with a 44 px press square, which
          reaches 4 px past it above and below, and `styles.css` centres that square a pixel
          above its box, so at 8 px the status's square and Edit title's overlapped by a pixel
          (the audit of press squares, Part 5, 22.3). */}
      <div className="-mx-1 mt-1 flex min-w-0 flex-col gap-2 px-1 max-md:gap-3">
        <div className="-mx-1 flex min-w-0 items-start px-1">
          {editingTitle ? (
            <input
              aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
              aria-label="Issue title"
              className={`-mx-1 min-w-0 flex-1 rounded-md border px-1 text-xl leading-7 font-semibold outline-none ${borderTransparent} ${bgTransparent} ${textPrimaryOnSurface} ${borderStrongHover} ${focusBorder}`}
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
              ref={focusOnMount}
              value={drafts.title}
            />
          ) : (
            <div className="relative -mx-1 min-w-0 flex-1">
              {/* The heading holds the title and is no control: a press on it opens the editor
                  (the design's 11.1 row 2), and it takes no Tab stop and answers no key of its
                  own. Edit title below is the control the keyboard and a voice reader reach,
                  since a heading that took a Tab stop and opened the editor itself would be a
                  control with no role (WCAG 2.2, 4.1.2). A closed issue's title is a heading
                  alone. The new page's title row draws the same pair the same way
                  (`IssueTitleRow`).
                  biome-ignore lint/a11y/useKeyWithClickEvents: Edit title below takes the Tab
                  stop and the keys for this press; a key handler here would make the heading a
                  second control. */}
              <h1
                className={`break-words rounded-md border px-1 text-xl leading-7 font-semibold ${borderTransparent} ${textPrimaryOnSurface} ${
                  isClosed ? "" : `cursor-text ${borderStrongHover}`
                }`}
                id={titleId}
                onClick={isClosed ? undefined : () => setEditingTitle(true)}
              >
                {drafts.title}
              </h1>
              {isClosed ? null : (
                // Edit title, the control the keys and a voice reader name, at the design
                // language's one control height (Part 3, 15.1) at the start of the heading's
                // own box: a press on the title itself lands on the heading, which opens the
                // same editor, so the control takes no room of its own and hides none of the
                // title. It holds no words: its name is its label and the heading's words are
                // its description, so a screen reader reads "Edit title, button" and then the
                // title (WCAG 2.5.3, Label in Name). It opens the editor when the reader
                // activates it - a click, Enter or Space - and never as it takes the focus: an
                // editor that opens on focus changes the page on focus (WCAG 2.2, 3.2.1 On
                // Focus). `!` wins over the shared control's own `position: relative`, which
                // every design control takes under a coarse pointer so that its 44 px press
                // square can hang off it (`styles.css`).
                <button
                  aria-describedby={titleId}
                  aria-label="Edit title"
                  className={`ds-control absolute! top-0 left-0 h-7 w-7 cursor-text rounded-md border opacity-0 outline-none focus-visible:opacity-100 focus-visible:ring-2 max-md:h-9 max-md:w-9 ${borderTransparent} ${focusVisibleRing}`}
                  onClick={() => setEditingTitle(true)}
                  type="button"
                />
              )}
            </div>
          )}
        </div>
        <div
          className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 max-[760px]:order-first"
          data-testid="issue-state"
        >
          {/* The status as one compact icon with no word beside it (dispatch://INFRA-6758 R2;
              the architect's ruling of 2026-11-30: the header too): the status is the list's
              value, which a screen reader reads with the list's name, and the list's panel names
              each status by its word. On a closed issue it is a value to read, held and with no
              chevron over it; Reopen is its one act. */}
          <span
            // A ghost control, with no outline of its own among the header's other ghosts (the
            // design's Part 5, 21.2 rule 3; the triage's item 28). The pick is the shared list
            // (`MultiSelect`, #3729), whose trigger carries the status it shows
            // (`STATUS_TRIGGER_ATTRIBUTE`), which the page's `s` and Escape find it by. The
            // mark speaks the word itself (`StatusGlyph`'s `aria-label`), so the trigger's name
            // reads "Status In progress" and a screen reader says the status once.
            className="inline-flex shrink-0"
            data-header-status={shownStatus}
            title={statusLabel(shownStatus as IssueStatus)}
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
              optionLabel={(status) => statusLabel(status as IssueStatus)}
              options={selectableStatuses}
              searchLabel="Search statuses"
              triggerClassName={dsGhostTrigger}
              value={shownStatus}
            >
              {/* One inline row: the shared trigger draws the words it is given inside a box
                  of its own, which lays them out inline, so a squeezed head wrapped the mark
                  and the chevron onto lines of their own. */}
              <span className="inline-flex items-center gap-1">
                <StatusGlyph set="chosen" status={shownStatus} />
                {isClosed ? null : <ChevronDownIcon />}
              </span>
            </MultiSelect>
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
                waitingOnYou > 0 ? dsOrangeText : textMutedOnSurface
              }`}
              data-testid="issue-whose-turn"
            >
              {waitingOnYou > 0 ? (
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
          // The parent's editor stands in the sidebar, which the page may have folded away, so
          // its refusal is said here, named by its field as every refusal of a sidebar row is
          // ("Repository: …", the design's 11.6), with the field's own submit as its Retry.
          <div id="issue-parent-error">
            <QueryError
              message={`Parent: ${parentError}`}
              onRetry={drafts.retry}
              retrying={updateIssue.isPending}
            />
          </div>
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
