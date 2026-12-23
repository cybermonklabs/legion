import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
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
import { userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Artifact, IssueDetails, UserIssueState, UserState } from "../../api/types";
import {
  ChevronDownIcon,
  CloseIssueIcon,
  dsGhostControl,
  dsGhostTrigger,
  dsHeight,
} from "../../components/design-controls";
import { focusOnMount } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PriorityEditor } from "../../components/list/priority";
import { StatusGlyph } from "../../components/list/status";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  bgTransparent,
  borderStrongHover,
  dsOrangeText,
  focusBorder,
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
import { WAITING_IN_VIEW } from "../dashboard/waiting-in-view";
import { placeInView } from "../doc/readers-place";
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { issueStatuses, openIssueStatuses, statusText } from "../project/board-model";
import { useCachedAgentText } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { dialogOpen, useMediaQuery } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { HeaderPullRequest } from "./HeaderPullRequest";
import { HeaderTree } from "./HeaderTree";
import { IssueHeaderMenu } from "./IssueHeaderMenu";
import { CODE_GROUP_ID, SidebarRefusals, sidebarRowSelector, useRowRefusals } from "./IssueSidebar";
import { IssueStatusNotes } from "./parent-status/IssueStatusNotes";
import { useIssueStatusMove } from "./parent-status/useIssueStatusMove";
import { stateForIssue } from "./pins";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "./RouteReach";
import { SubscribedAgents } from "./SubscribedAgents";
import { IssueSidebarGroups } from "./sidebar/IssueSidebarGroups";
import { PARENT_ERROR_ID } from "./sidebar/WhereItSitsGroup";
import { useSidebarBlockedBy } from "./useIssueBlockedBy";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";
import { useWhoseTurn } from "./useWhoseTurn";

/** Edit title: an invisible control laid over the heading's first letters that shows on focus. */
const EDIT_TITLE_CONTROL = `ds-control absolute! top-0 left-0 h-7 w-7 cursor-text rounded-md border opacity-0 outline-none focus-visible:opacity-100 focus-visible:ring-2 max-md:h-9 max-md:w-9 ${borderTransparent} ${focusVisibleRing}`;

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

/**
 * Today's issue header, in the reviewed design (the design's Part 2, 11.1):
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
  deferBackgroundReads = false,
  documentArtifact,
  isClosed,
  issue,
  onRevealSidebar,
  priorityWrite,
  sidebar = null,
  sidebarFolded = false,
  state,
}: {
  /** Explicit non-Dashboard views use known or cached facts rather than starting those reads. */
  deferBackgroundReads?: boolean;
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
   *  reports then opens the fold to that row (`onRevealSidebar`). */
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
  const blockedBy = useSidebarBlockedBy(issue.key);
  // What each row of the sidebar holds that Dispatch refused, by that row's label. A refusal a
  // row reports while the sidebar is folded away opens the fold to that row, so the refusal
  // stands where the reader reads it; each refusal opens it once, and the reader may fold it
  // again over one they have read.
  const sidebarRefusals = useRowRefusals();
  const newestRefusal = sidebarRefusals.rows.at(-1);
  const refusalKey = newestRefusal === undefined ? null : newestRefusal.join("\n");
  const refusalSeen = useRef<string | null>(null);
  const sidebarScroll = useRef<string | null>(null);
  useEffect(() => {
    if (newestRefusal === undefined || !sidebarFolded) {
      refusalSeen.current = refusalKey;
      return;
    }
    if (refusalKey === refusalSeen.current) return;
    refusalSeen.current = refusalKey;
    sidebarScroll.current = sidebarRowSelector(newestRefusal[0]);
    onRevealSidebar?.();
  }, [newestRefusal, onRevealSidebar, refusalKey, sidebarFolded]);
  // The slot is kept mounted while hidden. Scroll only after React commits the fold open.
  useLayoutEffect(() => {
    if (sidebarFolded || sidebarScroll.current === null) return;
    const target = sidebar?.querySelector<HTMLElement>(sidebarScroll.current);
    if (target === undefined || target === null) return;
    sidebarScroll.current = null;
    placeInView(target, { block: "nearest" });
  }, [sidebar, sidebarFolded]);
  const revealCode =
    !sidebarFolded || onRevealSidebar === undefined
      ? undefined
      : () => {
          sidebarScroll.current = `#${CODE_GROUP_ID}`;
          onRevealSidebar();
        };
  /** The route a save landed with when Dispatch kept no answer for it, and the issue's sequence
   *  then, until the issue is read again (`onSuccess`): the route's warnings would otherwise
   *  judge the route the issue held before the save. */
  const [routeUnread, setRouteUnread] = useState<{ route: string; seq: number } | null>(null);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const followersList = useRef<HTMLDivElement>(null);
  const moreButton = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!subscribersOpen) return;
    const close = (event: globalThis.KeyboardEvent) => {
      if (
        event.key !== "Escape" ||
        event.defaultPrevented ||
        inputMethodKey(event) ||
        dialogOpen() ||
        moreButton.current?.getAttribute("aria-expanded") === "true"
      ) {
        return;
      }
      const focusInList = followersList.current?.contains(document.activeElement) === true;
      event.preventDefault();
      setSubscribersOpen(false);
      if (focusInList) moreButton.current?.focus({ preventScroll: true });
    };
    document.addEventListener("keydown", close);
    return () => document.removeEventListener("keydown", close);
  }, [subscribersOpen]);
  const agentText = useCachedAgentText();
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
  // through the rule's question (`useIssueStatusMove`): a dry run first for a close of an issue
  // with an open child, then the write below, or the question where Dispatch's rule would refuse
  // it.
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
  // A cold issue tab counts the open asks already read, without fetching Dashboard's items.
  const { agentsTurn, waitingOnYou } = useWhoseTurn(issue, !deferBackgroundReads);
  const whoseTurn =
    waitingOnYou === null
      ? "See what waits on you"
      : waitingOnYou > 0
        ? `Waiting on you · ${waitingOnYou}`
        : agentsTurn > 0
          ? `Waiting on agents · ${agentsTurn}`
          : null;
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
  const titleId = useId();
  // The pull request is drawn once, where the width puts it (the design's 11.1, "Order"): in the
  // state line from 761 px up, and under the title at 760 px and below, as the new page's header
  // places it (`issue-page/IssueHeader.tsx`).
  const narrow = useMediaQuery(HEADER_SCROLLS_QUERY);
  const pullRequestNode = (
    <HeaderPullRequest
      deferDetails={deferBackgroundReads}
      issue={issue}
      onRevealSidebar={revealCode}
    />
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
  // The sidebar (the design's Part 2, 11.2): every property Details held, in the groups both
  // issue pages draw (`IssueSidebarGroups`). The page places it (`IssuePage`): in the margin's
  // column above Comments and Pinned on a desktop, beside the body while that margin is
  // collapsed, under the header folded to one line from 761 to 1279 px, after the body on a
  // phone. It is drawn from here because its editors - the route, the parent - share this
  // header's one write of the issue. Today's page keeps Referenced by in About; the new page
  // has the foot of its own page for it (the design's 11.4).
  const sidebarContent = (
    <SidebarRefusals.Provider value={sidebarRefusals.report}>
      <IssueSidebarGroups
        blockedBy={blockedBy}
        claim={{ release: () => releaseClaim.mutate(), releasing: releaseClaim.isPending }}
        collaboratorsAtAddress={false}
        deferLinkDetails={deferBackgroundReads}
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
            triggerRef={moreButton}
          />
        </span>
      </div>
      {subscribersOpen ? (
        <div className="mt-2" ref={followersList}>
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
          (the audit of press squares, Part 5, 22.3). Under a finger below 768 px the tree's line
          stands 12 px above the first line, not 4: the state at 760 px and below, the title at
          761–767 px. With no parent the tree's tallest part is the 36 px copy control, whose
          press square at a 4 px gap reached into the next line's targets. A mouse draws no
          press square, so it keeps the 4 px. */}
      <div className="-mx-1 mt-1 flex min-w-0 flex-col gap-2 px-1 max-md:gap-3 max-md:[@media(any-pointer:coarse)]:mt-3">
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
                  event.preventDefault();
                  event.stopPropagation();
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
                className={`break-words rounded-md px-1 text-xl leading-7 font-semibold ${textPrimaryOnSurface} ${
                  isClosed
                    ? ""
                    : "cursor-text hover:outline hover:outline-1 hover:outline-line-strong"
                }`}
                id={titleId}
                {...{ elementtiming: "issue-page-content" }}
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
                  className={EDIT_TITLE_CONTROL}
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
          {/* The status as one compact icon with no word beside it:
              the status is the list's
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
            title={statusText(shownStatus)}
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
              triggerClassName={dsGhostTrigger}
              value={shownStatus}
            >
              {/* One inline row: the shared trigger draws the words it is given inside a box
                  of its own, which lays them out inline, so a squeezed head wrapped the mark
                  and the chevron onto lines of their own. */}
              <span className="inline-flex items-center gap-1">
                <StatusGlyph status={shownStatus} />
                {isClosed ? null : <ChevronDownIcon />}
              </span>
            </MultiSelect>
          </span>
          {/* On a closed issue the priority is a value to read (the design's Part 2, 11.1 row 4),
              as the status beside it is: held, with no chevron, as the card's head holds it (the
              triage's item 71) and the new page's header draws it (`variant="header"`). */}
          <PriorityEditor
            chevron={!isClosed}
            disabled={isClosed || updateIssue.isPending}
            issueKey={issue.key}
            variant="design"
            write={priorityWrite}
          />
          {narrow ? null : pullRequestNode}
          {/* Whose turn it is: what waits on the reader in the one orange, as a dot and words
              with no fill, and what waits on agents in the quiet grey (the design's Part 5,
              21.2 rule 7, and 22.4 row 9). What waits on the reader is a link to the Dashboard,
              which opens with its list of what waits in view, and N is that list's count
              (`useWaitingItems`; plan PR 5 row 12, the design's Part 2, 11.1 row 6). */}
          {whoseTurn === null ? null : waitingOnYou === null || waitingOnYou > 0 ? (
            <Link
              className={`ds-control inline-flex ${dsHeight} shrink-0 items-center gap-2 rounded-md text-xs font-semibold outline-none hover:underline focus-visible:ring-2 ${waitingOnYou === null ? textMutedOnSurface : dsOrangeText} ${focusVisibleRing}`}
              data-testid="issue-whose-turn"
              state={WAITING_IN_VIEW}
              to={buildIssuePath({ key: issue.key, kind: "dashboard" })}
            >
              {waitingOnYou === null ? null : (
                <span aria-hidden="true" className="size-2 rounded-full bg-current" />
              )}
              {whoseTurn}
            </Link>
          ) : (
            <span
              className={`inline-flex h-7 shrink-0 items-center gap-2 text-xs font-semibold ${textMutedOnSurface}`}
              data-testid="issue-whose-turn"
            >
              {whoseTurn}
            </span>
          )}
          {waitingOnYou === null && agentsTurn > 0 ? (
            <span className={`text-xs font-semibold ${textMutedOnSurface}`}>
              {`Waiting on agents · ${agentsTurn}`}
            </span>
          ) : null}
          {routeSaving || routeAwaitsRead ? null : (
            <UnreachableRouteMarker issue={issue} showRoute />
          )}
        </div>
        {/* The pull request's own line is its flex item here, so an issue with none draws no
            empty item, which the column's gap would stand beside. */}
        {narrow ? pullRequestNode : null}
      </div>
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
          <div id={PARENT_ERROR_ID}>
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
