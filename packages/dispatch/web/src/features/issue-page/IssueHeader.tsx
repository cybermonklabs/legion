import type { IssueDetails, UserIssueState } from "@legion/contracts";
import { Button, PaletteScope } from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { QueryError } from "../../components/QueryError";
import { isEditableTarget, useKeymap } from "../../hooks/keymap";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { useMediaQuery } from "../../hooks/useDialog";
import { pageFailedText, pagePaperBg } from "../../theme/classes";
import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../theme/shell-classes";
import { checkInThreadPath, useIssueCheckIn } from "../issue/check-in-thread";
import { keptConversationSwitch } from "../issue/conversation-switch";
import { IssueStatusNotes } from "../issue/parent-status/IssueStatusNotes";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { buildIssuePath } from "../refs/page-routes";
import { buildDispatchReference } from "../refs/routes";
import { doubtedNote, writeFailure } from "../writes/keyed-write";
import { standingDetailsControl } from "./DetailsControl";
import { useSaidFailure } from "./details-error";
import { type FocusFallback, useFocusKeeper } from "./focus-keeper";
import { CLOSE_CONTROL, HeaderActs, PIN_CONTROL } from "./HeaderActs";
import { HeaderStateLine } from "./HeaderStateLine";
import { useHeaderAncestors } from "./header-ancestors";
import { ISSUE_ACTIONS_BUTTON, type IssueAction } from "./IssueActionsMenu";
import type { IssueField } from "./IssueFieldForms";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { EDIT_TITLE_BUTTON, IssueTitleRow } from "./IssueTitleRow";
import { HEADER_SCROLLS_QUERY, useIdentityBlock, useTitleGone } from "./identity-block";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { SubscribersList } from "./subscribers-list";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useIssuePalette } from "./useIssuePalette";
import { useIssueSubscribers } from "./useIssueSubscribers";

const REOPEN_CONTROL = '[data-issue-action="reopen"]';

const FOLLOWING_ATTRIBUTE = "data-agents-following";

const HEADER_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  standingDetailsControl,
  ({ lost, root }) =>
    lost.matches(CLOSE_CONTROL) ? root.querySelector<HTMLElement>(REOPEN_CONTROL) : null,
  ({ lost, root }) =>
    lost.matches(REOPEN_CONTROL) ? root.querySelector<HTMLElement>(CLOSE_CONTROL) : null,
  ({ root }) => root.querySelector<HTMLElement>(PIN_CONTROL),
  ({ root }) => root.querySelector<HTMLElement>(ISSUE_ACTIONS_BUTTON),
  ({ root }) => root.querySelector<HTMLElement>(EDIT_TITLE_BUTTON),
];

export function IssueHeader({
  isClosed,
  issue,
  onOpenField,
  priorityWrite,
  state,
  writes,
}: {
  isClosed: boolean;
  issue: IssueDetails;
  onOpenField: (field: IssueField) => void;
  priorityWrite: IssuePriorityWrite;
  state: UserIssueState;
  writes: IssueHeaderWrites;
}): ReactNode {
  const { drafts, pendingStatus, statusWrite, updateIssue } = writes;
  const block = useRef<HTMLDivElement | null>(null);
  const titleBox = useRef<HTMLDivElement | null>(null);
  const { condensed, scrolled } = useIdentityBlock(block);
  const titleGone = useTitleGone(block, titleBox);
  const narrow = useMediaQuery(HEADER_SCROLLS_QUERY);
  const header = useRef<HTMLElement | null>(null);
  const followingBox = useRef<HTMLDivElement | null>(null);
  const menuButton = useRef<HTMLElement | null>(null);
  const [followingAsked, setFollowingAsked] = useState(false);
  const [followingOpen, setFollowingOpen] = useState(false);
  const [followingMarked, setFollowingMarked] = useState(false);
  const subscribers = useIssueSubscribers(issue.key, followingAsked);
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const followingFailure =
    subscribers.error || unsubscribeRefusal !== null
      ? `${subscribers.error ? subscribers.errorUpdateCount : 0}:${unsubscribeRefusal?.count ?? 0}`
      : null;
  const followingFailureSeen = useRef<string | null>(null);
  useLayoutEffect(() => {
    const before = followingFailureSeen.current;
    followingFailureSeen.current = followingFailure;
    if (
      !followingAsked ||
      followingFailure === null ||
      followingFailure === before ||
      followingOpen
    )
      return;
    if (isEditableTarget(document.activeElement)) {
      setFollowingMarked(true);
      return;
    }
    setFollowingOpen(true);
    requestAnimationFrame(() => followingBox.current?.scrollIntoView({ block: "nearest" }));
  }, [followingAsked, followingFailure, followingOpen]);
  const ancestors = useHeaderAncestors(issue.key, issue.parent);
  const copy = useCopyFeedback();
  useFocusKeeper(header, HEADER_FOCUS_FALLBACKS, `[${FOLLOWING_ATTRIBUTE}]`);
  const closing = pendingStatus === "done" && statusWrite.isPending;
  const reopening = pendingStatus === "backlog" && statusWrite.isPending;
  useIssuePalette({
    isClosed,
    priorityWrite,
    requestStatus: writes.requestStatus,
    saving: closing || reopening,
  });

  const status = pendingStatus ?? issue.status;

  const checkIn = useIssueCheckIn(issue.key);
  const toCheckIn = useRef<(() => void) | null>(null);
  const toGraph = useRef<(() => void) | null>(null);
  const actions: IssueAction[] = [
    {
      id: "parent",
      opensField: true,
      refused: isClosed ? STATE_LINES.closed : undefined,
      run: () => onOpenField("parent"),
      text: issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit_parent,
    },
    {
      id: "agents",
      marked: followingMarked,
      run: () => {
        menuButton.current =
          header.current?.querySelector<HTMLElement>(ISSUE_ACTIONS_BUTTON) ?? null;
        setFollowingAsked(true);
        setFollowingMarked(false);
        setFollowingOpen((open) => !open);
        requestAnimationFrame(() => followingBox.current?.scrollIntoView({ block: "nearest" }));
      },
      text: subscribers.counted
        ? `${CONTROL_LABELS.agents_following} (${subscribers.rows.length})`
        : CONTROL_LABELS.agents_following,
    },
    ...(checkIn === undefined
      ? []
      : [
          {
            id: "check-in",
            run: () => toCheckIn.current?.(),
            text: CONTROL_LABELS.see_check_in,
          } as const,
        ]),
    {
      id: "copy",
      run: () => copy.copy(buildDispatchReference({ key: issue.key, kind: "issue" })),
      text: CONTROL_LABELS.copy_reference,
    },
    {
      id: "graph",
      opensField: true,
      run: () => toGraph.current?.(),
      text: CONTROL_LABELS.graph,
    },
  ];

  const { route: routeWrite, title: titleWrite } = writes.fieldWrites;
  const fieldRefused = titleWrite.isError ? titleWrite : routeWrite.isError ? routeWrite : null;
  const retryRefused = () => {
    if (titleWrite.isError) drafts.requestTitleSubmit();
    else if (routeWrite.isError) drafts.requestRouteSubmit();
  };
  const pinFailure = writeFailure(
    writes.pin,
    "the pin status",
    "saved",
    "Could not save pin status."
  );

  const stateLine = (part: "all" | "pull" | "state") => (
    <HeaderStateLine
      isClosed={isClosed}
      issue={issue}
      onPickStatus={writes.requestStatus}
      part={part}
      priorityWrite={priorityWrite}
      status={status}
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
      <div
        // biome-ignore lint/plugin/literal-style: the first line lies over the head of the Spec view, which sticks under it on the design's layer for a bar of the page (15), and under the open navigation and every dialog (50)
        className={`z-20 flex min-w-0 flex-col px-3 pt-2 pb-1 any-pointer-coarse:max-[761px]:pt-1 min-[761px]:sticky min-[768px]:z-40 min-[761px]:pb-0 min-[761px]:top-0 min-[761px]:px-6 ${pagePaperBg} ${pageInkText} ${
          condensed
            ? "shadow-[0_1px_0_var(--color-page-line),0_6px_14px_var(--color-header-shadow)]"
            : scrolled
              ? "shadow-[0_1px_0_var(--color-page-line)]"
              : ""
        }`}
        data-identity-block=""
        ref={block}
      >
        <IssueIdentityRow
          actions={actions}
          ancestors={ancestors}
          issueKey={issue.key}
          note={
            copy.status === "idle"
              ? null
              : copy.status === "copied"
                ? ANSWER_LINES.copied
                : ANSWER_LINES.copy_failed
          }
          project={issue.project}
          title={drafts.title}
          titleGone={titleGone}
        >
          <HeaderActs
            closing={closing}
            isClosed={isClosed}
            onClose={() => writes.requestStatus("done")}
            onPin={writes.togglePin}
            pinned={state.pinned}
            pinning={writes.pin.isPending}
          />
        </IssueIdentityRow>
      </div>
      <div className="flex min-w-0 flex-col px-3 min-[761px]:px-6" data-issue-head-body="">
        {followingAsked ? (
          <div
            className="flex min-w-0 flex-col gap-2 pb-2"
            data-testid="issue-following"
            {...{ [FOLLOWING_ATTRIBUTE]: "" }}
            hidden={!followingOpen}
            ref={followingBox}
          >
            <SubscribersList
              issueKey={issue.key}
              open
              opener={menuButton}
              subscribers={subscribers}
            />
          </div>
        ) : null}
        {isClosed ? (
          <p
            className={`mb-1 flex flex-wrap items-center gap-2 rounded-lg border px-3 py-1 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
            {...pageChrome}
          >
            {STATE_LINES.closed}
            <PaletteScope name="page">
              <Button
                data-issue-action="reopen"
                onClick={() => writes.requestStatus("backlog")}
                pending={reopening}
                size="compact"
                variant="ghost"
                {...pageChrome}
              >
                {reopening ? ANSWER_LINES.saving_reopen : CONTROL_LABELS.reopen_into_backlog}
              </Button>
            </PaletteScope>
          </p>
        ) : null}
        {narrow ? (
          <div
            className="flex min-h-12 min-w-0 flex-wrap items-center gap-x-3 gap-y-2 pt-1 pb-2 text-sm"
            data-testid="issue-head-state"
          >
            {stateLine("state")}
          </div>
        ) : null}
        <div className="min-w-0" ref={titleBox}>
          <IssueTitleRow drafts={drafts} isClosed={isClosed} />
        </div>
        {drafts.titleError === null ? null : (
          <p className={`text-sm ${pageFailedText}`} id="issue-title-help">
            {drafts.titleError}
          </p>
        )}
      </div>
      <div
        className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-1 text-sm any-pointer-coarse:gap-y-2 any-pointer-coarse:max-[761px]:not-empty:pt-3 any-pointer-coarse:max-[761px]:not-empty:pb-2 min-[761px]:gap-x-3 min-[761px]:px-6 md:any-pointer-coarse:gap-y-4 md:any-pointer-coarse:pt-2 md:any-pointer-coarse:pb-4 ${pageLineBorder} ${pageMutedText}`}
        data-testid="issue-state-actions"
      >
        {stateLine(narrow ? "pull" : "all")}
      </div>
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
          failed={fieldRefused !== null && writes.titleRefusal === null}
          message={
            doubtedNote(
              fieldRefused?.error,
              "this change to the issue",
              "saved",
              "Retry sends what the field holds now as a new write."
            ) ?? "Could not update this issue."
          }
          onRetry={retryRefused}
          pending={updateIssue.isPending}
        />
        <IssueStatusNotes
          issueKey={issue.key}
          noteClassName={`text-sm ${pageFailedText}`}
          statusMove={writes.statusMove}
        />
      </div>
      {checkIn === undefined ? null : (
        <CheckInRoute go={toCheckIn} issueKey={issue.key} threadId={checkIn.thread_id} />
      )}
      <GraphRoute go={toGraph} issueKey={issue.key} />
    </header>
  );
}

function CheckInRoute({
  go,
  issueKey,
  threadId,
}: {
  go: RefObject<(() => void) | null>;
  issueKey: string;
  threadId: string;
}): null {
  const { search } = useLocation();
  const navigate = useNavigate();
  useLayoutEffect(() => {
    go.current = () => navigate(checkInThreadPath(issueKey, threadId, search));
    return () => {
      go.current = null;
    };
  }, [go, issueKey, navigate, search, threadId]);
  return null;
}

function GraphRoute({
  go,
  issueKey,
}: {
  go: RefObject<(() => void) | null>;
  issueKey: string;
}): null {
  const { search } = useLocation();
  const navigate = useNavigate();
  const openGraph = () =>
    navigate({
      pathname: buildIssuePath({ key: issueKey, kind: "graph" }),
      search: keptConversationSwitch(search),
    });
  useLayoutEffect(() => {
    go.current = openGraph;
    return () => {
      go.current = null;
    };
  });
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "tab-graph",
      keys: "t g",
      label: CONTROL_LABELS.graph,
      run: openGraph,
    },
  ]);
  return null;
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
    <QueryError message={failed ? message : ANSWER_LINES.saving_field} onRetry={onRetry} />
  ) : null;
}
