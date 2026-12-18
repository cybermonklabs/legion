import { type ReactNode, useRef, useState } from "react";

import type { IssueDetails, UserIssueState } from "../../api/types";
import { CloseIssueIcon } from "../../components/design-controls";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { PinIcon } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import {
  pageFailedText,
  pageHeaderAct,
  pagePaneBg,
  pagePaperBg,
  pageRowBorder,
} from "../../theme/classes";
import {
  framePageInset,
  frameRailOffset,
  pageInkText,
  pageMutedText,
} from "../../theme/shell-classes";
import type { RefusedRow } from "../issue/IssueSidebar";
import { IssueStatusNotes } from "../issue/parent-status/IssueStatusNotes";
import { pageChrome } from "../issue/text-marks";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote } from "../writes/useKeyedWrite";
import { type FocusFallback, useFocusKeeper } from "./focus-keeper";
import { HeaderFollowing } from "./HeaderFollowing";
import { ISSUE_ACTIONS_BUTTON, type IssueAction } from "./IssueActionsMenu";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { IssuePropertiesRow } from "./IssuePropertiesRow";
import { EDIT_TITLE_BUTTON, IssueTitleRow } from "./IssueTitleRow";
import { HEADER_SCROLLS_QUERY, useIdentityBlock } from "./identity-block";
import { useFrameQuery } from "./page-frame";
import { PROPERTY_LABELS } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { openSidebarRow } from "./sidebar-reach";
import { type IssueHeaderWrites, statusPickOnly } from "./useIssueHeaderWrites";
import { useIssuePalette } from "./useIssuePalette";
import { useIssueSubscribers } from "./useIssueSubscribers";

/**
 * Where the header's keeper puts the focus once a write takes away the control that held it -
 * a close that disables the status, a refusal line that goes once its write lands - in this
 * order (decision 216). "Issue actions" comes first: the header draws it in every state and no
 * write disables it, and it opens the actions a reader goes on with. The title's Edit title
 * button comes last, as the control of the field the issue's refusal line stands for, which is
 * the place the decision names: the heading itself takes no focus, as it is no control
 * (`IssueTitleRow.tsx`). It stands in the same block as "Issue actions", so it is reached only
 * should that control ever be missing. The approval chip and its two actions stand in the
 * sidebar now (the design's 11.2), which keeps them with its own keeper
 * (`slots/sidebar.tsx`).
 */
const HEADER_FOCUS_FALLBACKS: readonly FocusFallback[] = [
  ({ root }) => root.querySelector<HTMLElement>(ISSUE_ACTIONS_BUTTON),
  ({ root }) => root.querySelector<HTMLElement>(EDIT_TITLE_BUTTON),
];

/**
 * The header: what tells a reader to act, and nothing else, drawn as the prototype's
 * `#hdr-sticky` and `#hdr-props` draw it.
 *
 * 1. The breadcrumb, the key, the control that copies it, Pin, Close issue and the one overflow
 *    menu (`IssueIdentityRow.tsx`).
 * 2. The title, which is its own editor (`IssueTitleRow.tsx`).
 * 3. One line of state: the status, the priority, the pull request, the count of what waits on
 *    the reader or whose turn it is, and the one marker where the route reaches nobody
 *    (`IssuePropertiesRow.tsx`). Under it, while the page has folded the sidebar away, what a
 *    row of the sidebar holds refused (`sidebarRefusals`).
 *
 * Every other property, and every control of one, stands in the sidebar (`slots/sidebar.tsx`,
 * the design's 11.2). The header and the sidebar each call `useIssueHeaderWrites` and keep their
 * own drafts; every write either makes goes in the issue's one line of the keyed store
 * (`issue:<key>`), so the two keep their order, and both read one pending status (`pickStatus`).
 *
 * Rows one and two are the identity block, which stays at the top of the screen from 761 px up
 * while the properties line scrolls away under it, and which scrolls away with the rest of the
 * header at 760 px and below, where the filter row stays instead (the prototype's
 * `#hdr-sticky`): the `<header>` itself draws no box (`display: contents`), so the block and the
 * box that holds its place in the page's flow are `position: sticky` against the page's whole
 * column rather than against the header. That box keeps the block's whole height while the
 * block draws its slim band, so the page under it does not move as the band turns slim. The
 * block publishes the height of whatever stays (`identity-block.ts`), so the tree's focused row
 * can clear it rather than guess at it.
 *
 * `data-issue-header` is load-bearing for the keyboard: the `issue` scope's bindings find the
 * status, the priority, the title and the pin through it, and scoping to it is what keeps a
 * child issue's row - which carries the same accessible names - out of their reach.
 */
export function IssueHeader({
  isClosed,
  issue,
  priorityWrite,
  sidebarFolded = false,
  sidebarRefusals = [],
  state,
  writes,
}: {
  isClosed: boolean;
  issue: IssueDetails;
  /** The page's one priority write, shared with the keyboard's `0`–`3` and the palette's Set
   *  priority rows, so a refusal of any of them is reported once and by this header. */
  priorityWrite: IssuePriorityWrite;
  /** Whether the page has folded the sidebar away (`IssueOutlinePage`, `SidebarFold`, closed):
   *  what its rows hold refused is then said under the state line, each named by its row. */
  sidebarFolded?: boolean;
  /** What the sidebar's rows hold refused (`useRowRefusals`), said while the sidebar is folded;
   *  while it is in sight each row says its own. */
  sidebarRefusals?: readonly RefusedRow[];
  state: UserIssueState;
  writes: IssueHeaderWrites;
}): ReactNode {
  const { drafts, pendingStatus, updateIssue } = writes;
  const block = useRef<HTMLDivElement | null>(null);
  const { condensed, scrolled, slim } = useIdentityBlock(block);
  // Whether the header draws the phone's order, the status before the title (the design's 11.1,
  // "Order"): the one width the header already reads, the width it scrolls away at.
  const narrowHeader = useFrameQuery(HEADER_SCROLLS_QUERY);
  // Whether this header is the slim band and nothing else: the page has scrolled past the
  // block and the band stays, which it does from 761 px up alone (`HEADER_SCROLLS_QUERY`). At
  // 760 px and below the whole header scrolls away, so the band never stands there and the
  // rows draw whole. For the one commit the block is drawn whole to be measured, before the
  // browser paints, `slim` is false (`useIdentityBlock`).
  const bandOnly = slim && !narrowHeader;
  const header = useRef<HTMLElement | null>(null);
  // The agents' list makes its own hand-offs, including leaving an unsolicited loss on the body.
  // Share its box with the keeper so the header never owns that list's focused control.
  const followingList = useRef<HTMLDivElement>(null);
  // The agents that follow the issue, read as the reader opens the "⋯" that lists them (the
  // design's 11.4: the menu "reads it only when opened"), so the action's own words count them
  // while the menu is open and a page that never opens it makes no such read.
  const [followingAsked, setFollowingAsked] = useState(false);
  const [followingOpen, setFollowingOpen] = useState(false);
  const subscribers = useIssueSubscribers(issue.key, followingAsked);
  useFocusKeeper(header, HEADER_FOCUS_FALLBACKS, { delegated: followingList });
  useIssuePalette({
    isClosed,
    priorityWrite,
    requestStatus: writes.requestStatus,
    saving: updateIssue.isPending,
  });

  // The "⋯" holds the acts a reader needs rarely (the design's 11.1 row 9, 11.3): the parent,
  // the agents that follow the issue, and Copy reference under them. Pin and Close issue are
  // controls of their own, at the right of the tree.
  const actions: IssueAction[] = [
    {
      disabled: isClosed,
      id: "parent",
      run: () => openSidebarRow(PROPERTY_LABELS.parent),
      text: issue.parent === null ? CONTROL_LABELS.set_parent : CONTROL_LABELS.edit_parent,
    },
    {
      id: "agents",
      run: () => {
        setFollowingAsked(true);
        setFollowingOpen((shown) => !shown);
      },
      text: subscribers.counted
        ? `${CONTROL_LABELS.agents_following} (${subscribers.rows.length})`
        : CONTROL_LABELS.agents_following,
    },
  ];

  // Pin and Close issue, at the right of the tree: `data-issue-action="pin"` is the pin's
  // contract with `Shift+P` (`useHeaderKeys.ts`), which presses this control.
  //
  // Below a 768 px frame each is its mark alone, with its words in its name and drawn nowhere
  // (`sr-only layout-md:not-sr-only`, as the Inbox's own controls shrink): drawn, "Pin" and
  // "Close issue" took more room than the row has at 390 px, so the two fell onto a row of their
  // own under the tree (step 9's review, fix 7; the design's Part 5, 21.2 rule 9). Each keeps the
  // 44 px press square `ds-control` draws around it under a finger (`pageHeaderAct`).
  const controls = (
    <>
      <button
        aria-label={state.pinned ? CONTROL_LABELS.unpin_issue : CONTROL_LABELS.pin_issue}
        aria-pressed={state.pinned}
        className={pageHeaderAct}
        data-issue-action="pin"
        disabled={writes.pin.isPending}
        onClick={() =>
          writes.pinGuard.guard(() =>
            writes.pin.mutate({ issueKey: issue.key, pinned: !state.pinned })
          )
        }
        type="button"
        {...pageChrome}
      >
        <PinIcon className="layout-md:hidden" pinned={state.pinned} />
        <span className="sr-only layout-md:not-sr-only">
          {state.pinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
        </span>
      </button>
      {isClosed ? null : (
        <button
          className={pageHeaderAct}
          data-issue-action="close"
          disabled={updateIssue.isPending}
          onClick={() => writes.requestStatus("done")}
          type="button"
          {...pageChrome}
        >
          <CloseIssueIcon className="layout-md:hidden" />
          <span className="sr-only layout-md:not-sr-only">
            {pendingStatus === "done" ? ANSWER_LINES.saving_close : CONTROL_LABELS.close_issue}
          </span>
        </button>
      )}
    </>
  );

  // Whether this header says the issue's refused write: a refused parent is said beside its
  // editor, in the sidebar, and a status pick alone rolls back in its own control.
  const issueRefused =
    updateIssue.isError &&
    !statusPickOnly(updateIssue.variables?.input) &&
    !writes.parentSaveFailed;

  // The room the block keeps in the page's flow while it draws its slim band, the band's one
  // line, and its edge: its lower line once the page has scrolled, and the soft shadow under it
  // too once it is stuck. The comments over the two boxes below say why.
  const flowRoom = bandOnly ? "@min-[761px]/frame:min-h-[var(--issue-identity-whole,0px)]" : "";
  const bandLine = bandOnly
    ? "@min-[761px]/frame:flex-row @min-[761px]/frame:items-baseline @min-[761px]/frame:gap-x-3"
    : "";
  const edge = condensed
    ? "shadow-[0_1px_0_var(--color-page-line),0_6px_14px_var(--color-header-shadow)]"
    : scrolled
      ? "shadow-[0_1px_0_var(--color-page-line)]"
      : "";

  return (
    <header
      {...ARM_ON_PRESS}
      className="contents"
      data-condensed={condensed ? "true" : "false"}
      data-issue-header=""
      data-testid="issue-header"
      ref={header}
    >
      {/* The band stays from 761 px up and scrolls away at 760 px and below: `min-[761px]`
          and no `max-[760px]`, which Tailwind builds as `width < 760px` and so leaves 760 px
          itself sticky. Where it stays it draws its lower line, 1 px in the page's line colour,
          from the first pixel the page scrolls, and its soft shadow under it past 40 px; at the
          page's top, and where it scrolls away, neither (`useIdentityBlock`).

          Once the page has scrolled the band is slim: the key and the title stand on one line,
          the title cut, and the tree's project and ancestors are left out of it (the design's
          11.1, the paragraph under the table). Drawn whole the two rows stood 68 px tall at
          1440 px and 96 px at 1024 px, where the title wrapped
          (`sidebar-1196-new-1440x900-whole-2.png`), and a 1,000-character title would have
          filled the screen, which the change exists to prevent.

          The band takes no padding under its last row. The line under it (`IssuePropertiesRow`)
          holds the gap: 4 px with a mouse from a 768 px frame up, and 12 px below that width or
          under any coarse pointer, so the line clears Edit title's box and its touch square
          without changing the band's height. */}
      {/* The box that holds the block's place in the page's flow. While the block draws its slim
          band the box keeps the height the block draws whole (`useIdentityBlock`), so the page
          under it stays where the reader left it: a block that shrank in the flow would move the
          page under it, and the browser's scroll anchoring would scroll the page back by as
          much, which can put it above 40 px again, where the block draws whole and moves the
          page down, without end. The box sticks to the top with the block, since a box that
          scrolled with the page would carry the block off the screen once the page scrolled past
          it. It takes no press, so a press in the room under the slim band reaches what the page
          draws there, and the block takes its own presses again. It stands over the page's sticky
          columns as the block did (`z-20`). */}
      <div
        className={`pointer-events-none z-20 @min-[761px]/frame:sticky @min-[761px]/frame:top-0 ${flowRoom}`}
      >
        <div
          className={`pointer-events-auto flex min-w-0 flex-col pt-2 @min-[761px]/frame:sticky @min-[761px]/frame:top-0 ${frameRailOffset} ${framePageInset} ${pagePaperBg} ${pageInkText} ${bandLine} ${edge}`}
          data-identity-block=""
          ref={block}
        >
          {isClosed ? (
            // The closed line stands on the page's own pane, never on a yellow fill: yellow says
            // an issue in progress or in review and nothing else (the design's Part 5, 21.2
            // rule 7, and 15 "the closed line is neutral"; step 9's review, fix 32).
            <p
              className={`mb-1 flex flex-wrap items-center gap-2 rounded-lg border px-3 py-1 text-sm ${pageRowBorder} ${pagePaneBg} ${pageMutedText}`}
              {...pageChrome}
            >
              {STATE_LINES.closed}
              {/* Reopen is the one act on a closed issue (the design's 11.1 row 8). */}
              <button
                className={pageHeaderAct}
                data-issue-action="reopen"
                disabled={updateIssue.isPending}
                onClick={() => writes.requestStatus("backlog")}
                type="button"
                {...pageChrome}
              >
                {pendingStatus === "backlog"
                  ? ANSWER_LINES.saving_reopen
                  : CONTROL_LABELS.reopen_into_backlog}
              </button>
            </p>
          ) : null}
          <IssueIdentityRow
            actions={actions}
            condensed={bandOnly}
            controls={controls}
            issueKey={issue.key}
            onActionsOpen={() => setFollowingAsked(true)}
            parent={issue.parent}
            project={issue.project}
          />
          {followingOpen ? (
            <HeaderFollowing
              header={header}
              issueKey={issue.key}
              list={followingList}
              subscribers={subscribers}
            />
          ) : null}
          {/* At 760 px and below the status, the priority and what waits on the reader stand
              before the title, so a 1,000-character title never pushes the status off the first
              screen (the design's 11.1, "Order"); the pull request stands after it, in the line
              under the title. */}
          {narrowHeader ? (
            <IssuePropertiesRow
              isClosed={isClosed}
              issue={issue}
              part="state"
              priorityWrite={priorityWrite}
              writes={writes}
            />
          ) : null}
          <IssueTitleRow condensed={bandOnly} drafts={drafts} isClosed={isClosed} />
          {drafts.titleError === null ? null : (
            <p className={`text-sm ${pageFailedText}`} id="issue-title-help">
              {drafts.titleError}
            </p>
          )}
        </div>
      </div>
      <IssuePropertiesRow
        isClosed={isClosed}
        issue={issue}
        part={narrowHeader ? "pull" : "all"}
        priorityWrite={priorityWrite}
        writes={writes}
      />
      {/* What the page says in answer to a write of the reader's, under the line it came from:
          drawn only while there is one, so the header is its three lines otherwise. */}
      <div
        className={`flex min-w-0 flex-col gap-1 empty:hidden ${frameRailOffset} ${framePageInset}`}
        data-issue-header-inset="refusals"
      >
        {/* A refusal a sidebar row holds, while the page has folded that sidebar away (from 761
            to 1279 px, `SidebarFold`): its words under the state line, named by its row
            ("Repository: …"), with no Retry, which nothing here can press, as today's header
            says it (the design's Part 2, 11.6). Opened again, the row says it itself. The row's
            label is marked as the page's word; the refusal is not marked, since some rows say
            Dispatch's words in it and some the page's. */}
        {!sidebarFolded || sidebarRefusals.length === 0 ? null : (
          <div className="min-w-0 space-y-1" data-testid="issue-sidebar-refusals">
            {sidebarRefusals.map(([label, refusal]) => (
              <p
                className={`text-sm [overflow-wrap:anywhere] ${pageFailedText}`}
                key={label}
                role="alert"
              >
                <span {...pageChrome}>{label}:</span> {refusal}
              </p>
            ))}
          </div>
        )}
        {writes.statusSaving ? (
          <span className={`block text-xs ${pageMutedText}`} role="status" {...pageChrome}>
            {pendingStatus === "done"
              ? ANSWER_LINES.saving_close
              : pendingStatus === "backlog" && isClosed
                ? ANSWER_LINES.saving_reopen
                : ANSWER_LINES.saving_field}
          </span>
        ) : null}
        {/* A write the reader stopped is said as stopped, as today's header says it
            (`stoppedNote`, `stoppedWriteNote`): it may have been saved. The pin's Retry makes the
            same press again; the issue's line's Retry is a press of its own, of what the field
            holds now (`drafts.retry`). Any other refusal keeps its plain line. */}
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

/**
 * A refused write's line with its Retry (decision 209). It is drawn while the write `failed`, and
 * it stays drawn while the write runs again (`pending`), until that write lands or is refused
 * once more. A `QueryError` drawn only while the write failed goes the moment Retry starts it,
 * since a pending write is no longer a failed one, and its `retrying` disables the Retry while
 * the write runs: either way the focus of a keyboard reader who pressed Retry falls to the page's
 * body. Here the line and its Retry stay, and the Retry stays enabled, which the write's own
 * guard makes safe: it ignores a second press while one is out. While the write runs again the
 * line says "Saving…" (`ANSWER_LINES.saving_field`) in place of its message, and says the
 * message again once the write is refused once more: the alert's words change, so a second
 * refusal is shown and announced as the first was, where the same words kept from one refusal to
 * the next would change nothing a reader sees or a screen reader hears. When the write lands the
 * line goes, and the header's keeper then moves the focus. The header draws it at all times, so
 * it remembers across renders that it was drawn when the write started again.
 */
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
  // Whether the line was drawn at the last render: a write that starts while it is drawn - from
  // Retry or from the field itself - keeps it until that write ends.
  const [drawn, setDrawn] = useState(failed);
  const draw = failed || (drawn && pending);
  if (draw !== drawn) setDrawn(draw);
  return draw ? (
    <QueryError message={failed ? message : ANSWER_LINES.saving_field} onRetry={onRetry} />
  ) : null;
}
