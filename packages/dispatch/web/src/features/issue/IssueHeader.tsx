import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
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
import { readWithinBound } from "../../api/read-bound";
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
import { useFocusKeeper } from "../issue-page/focus-keeper";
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
import { CODE_GROUP_ID, SidebarRefusals, sidebarRowSelector, useRowRefusals, useSidebarMount } from "./IssueSidebar";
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
import { TitleEditButton, titleEditHeading } from "./TitleEditButton";
import { useSidebarBlockedBy } from "./useIssueBlockedBy";
import { type IssueUpdateInput, useIssueDrafts } from "./useIssueDrafts";
import type { IssuePriorityWrite } from "./useIssuePriority";
import { useWhoseTurn } from "./useWhoseTurn";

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

export function IssueHeader({
  deferBackgroundReads = false,
  documentArtifact,
  isClosed,
  issue,
  onRevealSidebar,
  priorityWrite,
  sidebar = null,
  sidebarAfterContent,
  sidebarFolded = false,
  state,
}: {
  /** Explicit non-Dashboard views use known or cached facts rather than starting those reads. */
  deferBackgroundReads?: boolean;
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  onRevealSidebar?: () => void;
  priorityWrite: IssuePriorityWrite;
  /** Where the page places the sidebar (`IssuePage`); null until it is mounted, and on a host
   *  that draws no sidebar. */
  sidebar?: HTMLElement | null;
  sidebarAfterContent?: ReactNode;
  /** Whether the page has folded the sidebar away (`SidebarFold`, closed): a refusal a row of it
   *  reports then opens the fold to that row (`onRevealSidebar`). */
  sidebarFolded?: boolean;
  state: UserIssueState;
}): ReactNode {
  const queryClient = useQueryClient();
  const [editingTitle, setEditingTitle] = useState(false);
  const returningTitleFocus = useRef(false);
  const [routeEditing, setRouteEditing] = useState(false);
  const [parentEditing, setParentEditing] = useState(false);
  const blockedBy = useSidebarBlockedBy(issue.key);
  const sidebarRefusals = useRowRefusals();
  const sidebarMount = useSidebarMount(sidebar);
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
  const [routeUnread, setRouteUnread] = useState<{ route: string; seq: number } | null>(null);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const followersList = useRef<HTMLDivElement>(null);
  const moreButton = useRef<HTMLButtonElement>(null);
  const header = useRef<HTMLElement>(null);
  useFocusKeeper(header, [
    ({ lost, root }) => {
      const name = lost.getAttribute("aria-label");
      if (name === "Reopen issue") {
        return root.querySelector<HTMLElement>("[data-header-tree] button[aria-label^=\"Copy issue key \"]");
      }
      if (name === "Close issue") return moreButton.current;
      const session = lost.closest<HTMLElement>("[data-unsubscribe-retry]")?.dataset.unsubscribeRetry;
      if (session !== undefined) {
        return followersList.current?.querySelector<HTMLButtonElement>(
          `[data-details-property="subscriber:${CSS.escape(session)}"] button:not([aria-disabled="true"])`
        ) ?? moreButton.current;
      }
      return lost.closest('[data-details-property^="subscriber:"]') ? moreButton.current : undefined;
    },
  ]);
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
        return readWithinBound(
          queryClient.invalidateQueries(
            { queryKey: ["issue", issue.key] },
            { cancelRefetch: false }
          )
        );
      }
    },
  });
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
  const [statusOpen, setStatusOpen] = useState(false);
  const statusHeld = isClosed || statusBusy;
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
    drafts.requestTitleSubmit();
    setEditingTitle(false);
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
  const titleId = useId();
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
  const sidebarContent = (
    <SidebarRefusals.Provider value={sidebarRefusals.report}>
      <IssueSidebarGroups
        after={sidebarAfterContent}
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
    <header className="-mx-1 mb-4 min-w-0 px-1" data-issue-header="" data-testid="issue-header" ref={header}>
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
            issueAction
            busy={updateState.isPending ? (updateState.variables ? "Pinning issue…" : "Unpinning issue…") : undefined}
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
              data-issue-action="close"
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
            unsubscribing={unsubscribe.isPending ? unsubscribe.variables : undefined}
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
      <div
        className="-mx-1 mt-1 flex min-w-0 flex-col gap-2 px-1 max-md:gap-3 max-md:[@media(any-pointer:coarse)]:mt-3"
        data-testid="issue-state-actions"
      >
        <div className="-mx-1 flex min-w-0 items-start px-1">
          {editingTitle ? (
            <input
              aria-describedby={drafts.titleError === null ? undefined : "issue-title-help"}
              aria-label="Issue title"
              className={`-mx-1 min-w-0 flex-1 rounded-md border px-1 text-xl leading-7 font-semibold outline-none ${borderTransparent} ${bgTransparent} ${textPrimaryOnSurface} ${borderStrongHover} ${focusBorder}`}
              disabled={isClosed}
              maxLength={ISSUE_TITLE_MAX}
              onBlur={saveTitle}
              onChange={(event) => drafts.writeTitle(event.target.value)}
              onKeyDown={(event) => {
                if (inputMethodKey(event)) return;
                if (event.key === "Escape") {
                  event.preventDefault();
                  event.stopPropagation();
                  returningTitleFocus.current = true;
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
            <>
              {/* biome-ignore lint/a11y/useKeyWithClickEvents: The title button also activates on Enter and Space. */}
              <h1
                aria-labelledby={titleId}
                className={`grid min-w-0 flex-1 rounded-md px-1 text-xl font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface} ${isClosed ? "" : titleEditHeading}`}
                {...{ elementtiming: "issue-page-content" }}
                onClick={isClosed ? undefined : () => setEditingTitle(true)}
              >
                <span className="[grid-area:1/1] min-w-0" id={titleId}>{drafts.title}</span>
                {isClosed ? null : (
                  <TitleEditButton
                    heading={titleId}
                    ref={(node) => {
                      if (node === null || !returningTitleFocus.current) return;
                      node.focus({ preventScroll: true });
                      returningTitleFocus.current = false;
                    }}
                  />
                )}
              </h1>
            </>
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
              triggerDescribedBy={statusSaving ? statusSavingId : undefined}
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
      {createPortal(sidebarContent, sidebarMount)}
      {sidebarFolded && sidebarRefusals.rows.length > 0 ? (
        <div className={`mt-2 space-y-1 text-sm ${dangerText}`} data-testid="issue-sidebar-refusals">
          {sidebarRefusals.rows.map(([label, message]) => (
            <p key={label} role="alert">{label}: {message}</p>
          ))}
        </div>
      ) : null}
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
        <div data-unsubscribe-retry={unsubscribe.variables}>
          <QueryError
            message={
              stoppedNote(unsubscribe, "this agent's unsubscribe", "made") ??
              "Could not unsubscribe this agent."
            }
            onRetry={unsubscribe.retry}
            retrying={unsubscribe.isPending}
          />
        </div>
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
