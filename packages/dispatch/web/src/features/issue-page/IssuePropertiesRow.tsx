import { type ReactNode, useState } from "react";
import type { IssueDetails } from "../../api/types";
import { ChevronDownIcon, dsGhostTrigger } from "../../components/design-controls";
import { MultiSelect } from "../../components/MultiSelect";
import { StatusGlyph } from "../../components/StatusGlyph";
import { dsOrangeText, pageWaitingBg } from "../../theme/classes";
import {
  focusVisibleRing,
  framePageInset,
  frameRailOffset,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { HeaderPullRequest } from "../issue/HeaderPullRequest";
import { PriorityEditor } from "../issue/PriorityControl";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import { authorText, pageChrome } from "../issue/text-marks";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useWhoseTurn } from "../issue/useWhoseTurn";
import { openIssueStatuses, statusText } from "../project/board-model";
import { PROPERTY_LABELS } from "./page-structure";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useWaitingPress, WaitingPressHold } from "./waiting";

/** Which members of the header's state line this element draws (the design's 11.1, "Order"):
 *  `all`, the one line after the title from 761 px up; `state`, the status, the priority, what
 *  waits on the reader and the route's warning, which stand before the title at 760 px and
 *  below; and `pull`, the pull request, which stands after it there. */
export type HeaderStatePart = "all" | "pull" | "state";

/**
 * The header's one line of state (the prototype's `#hdr-props`, the design's Part 2, 11.1):
 * the status, the priority, the pull request with its state and checks, the count of what
 * waits on the reader - or, while nothing does, whose turn the issue is - and the one marker
 * where the issue's message route reaches nobody. Nothing else: the assignee, the children's
 * progress, the approval and the labels stand in the sidebar (the design's 11.2).
 *
 * At 760 px and below the line is drawn in two parts, so a 1,000-character title never pushes
 * the status off the first screen (11.1, "Order"): `state` above the title and `pull` under it.
 *
 * The line wraps rather than scrolling: nothing here is reached by dragging a row sideways.
 */
export function IssuePropertiesRow({
  isClosed,
  issue,
  part = "all",
  priorityWrite,
  writes,
}: {
  isClosed: boolean;
  issue: IssueDetails;
  part?: HeaderStatePart;
  priorityWrite: IssuePriorityWrite;
  writes: IssueHeaderWrites;
}): ReactNode {
  // A status picked while a write of the issue is in flight - the title saved by the blur that
  // the press on this control caused, or an earlier pick of the status still being saved - is
  // held by the header's writes (`pickStatus`: a keyed write in the issue's line, sent after the
  // write in flight), so the press lands on the control as it does with nothing edited, and the
  // header and the sidebar read one status, the newest one held. No write disables the select:
  // the browser moves the focus off a control that turns disabled, so disabling it while its
  // pick saves would leave a keyboard pick's focus on the page's body. A closed issue draws no
  // select at all (below), so the choices are the open statuses.
  const status = writes.pendingStatus ?? issue.status;
  const [statusOpen, setStatusOpen] = useState(false);
  // The pull request alone stands under the title at 760 px and below; every other member of
  // the line stands above it there, and all of them on one line from 761 px up.
  const drawsState = part !== "pull";
  const drawsPull = part !== "state";
  return (
    <div
      // The `state` part stands inside the identity block, which has the header's own padding
      // already, so it draws bare there, 12 px below the row above it and 8 px above the
      // title. A control is 36 px tall below a 768 px frame and its press square 44 px (the
      // design's 15.1), so each line's squares reach 4 px past it: at 8 px the waiting count's
      // square, which `styles.css` centres a pixel above its box, reached 1 px into the square
      // of the copy control and of Pin on the row above (step 9's review, the 390 px hit targets
      // of Part 5, 22.3). 12 px is the step of the scale that leaves the two lines apart.
      // Below a 768 px frame the state line's controls stand 12 px apart, not 8: each is 36 px
      // with a 44 px press square, which reaches 4 px past it on each side, so at 8 px the
      // status's square and the priority's overlapped by 3 px (the audit of press squares,
      // Part 5, 22.3). The card's head holds its controls apart by the same step (`AskFrameHead`).
      // The line below the title leaves 12 px below a 768 px frame, where Edit title's 36 px box
      // extends past the title's 30 px line, and under any coarse pointer, where its 44 px
      // press square extends farther. The title and its sticky band keep their own height;
      // this line clears the whole target without changing either control's press behavior.
      // At 760 px and below this line holds the pull request alone, under the title (the
      // design's 11.1, "Order"), and leaves 4 px under the link, not 8. The 12 px above the
      // link cannot shrink, since Edit title's press square reaches 11 px past the title, so
      // the room under the link gives way: at 390 px the 12 px, the link's two 20 px lines with
      // 8 px between them, the 4 px and the 1 px rule make 65 px, inside the 68 px the design
      // leaves for the pull request there (`PULL_REQUEST_AT_390`, `e2e/issue-page-p.ts`). From
      // 761 px up the line keeps 8 px under it.
      className={`flex min-w-0 flex-wrap items-center gap-y-2 text-sm leading-5 empty:hidden ${
        part === "state"
          ? "mt-3 gap-x-3 pb-2 layout-md:gap-x-2"
          : `gap-x-2 border-b pt-3 pb-1 layout-md:pt-1 [@media(any-pointer:coarse)]:pt-3 @min-[761px]/frame:gap-x-3 @min-[761px]/frame:pb-2 ${frameRailOffset} ${framePageInset} ${pageLineBorder}`
      } ${pageMutedText}`}
      data-issue-header-inset={part === "state" ? undefined : "properties"}
      data-testid={part === "pull" ? "issue-pull-line" : "issue-state-actions"}
    >
      {drawsState ? (
        <>
          {/* The status as one compact icon with no word beside it:
          the status is the select's value, which a screen reader reads with its name, and its
          menu lists each status by its word. The control carries no tooltip - no element of this
          page does (root R6) - so its name holds the status's word itself,
          which is what the tooltip said.

          A closed issue's status is a value and no control: its mark alone, with no chevron to
          say a menu opens and no list under it, and its word for a screen reader (the
          design's 11.1 row 3 and 22.9's fault 9; a disabled select with a chevron was a
          regression against `main`). */}
          {/* A ghost control, with no outline of its own among the header's other ghosts (the
              design's Part 5, 21.2 rule 3; the triage's item 28). The open issue's status is
              the shared list's single pick (`MultiSelect`), whose trigger draws the mark and
              the chevron and whose own panel lists each status by its word. The mark carries
              the word itself (`StatusGlyph`'s `aria-label`), so the trigger's name reads
              "Status In progress" with no word of its own beside it: a second copy there had a
              screen reader say the status twice. */}
          <span data-header-status={status}>
            {isClosed ? (
              <span className={dsGhostTrigger}>
                <StatusGlyph decorative set="rings" status={status} />
                <span className="sr-only">{`${PROPERTY_LABELS.status} ${statusText(status)}`}</span>
              </span>
            ) : (
              <MultiSelect
                chevron={false}
                emptyMessage="No status matches that."
                label={PROPERTY_LABELS.status}
                mode="single"
                onOpenChange={setStatusOpen}
                onPick={(choice) => writes.pickStatus(choice)}
                open={statusOpen}
                optionLabel={statusText}
                options={openIssueStatuses}
                searchLabel="Search statuses"
                triggerClassName={dsGhostTrigger}
                value={status}
              >
                {/* One inline row: the shared trigger draws what it is given inside a box of
                    its own, which lays it out inline, so a squeezed line wrapped the mark and
                    the chevron onto lines of their own. */}
                <span className="inline-flex items-center gap-1">
                  <StatusGlyph set="rings" status={status} />
                  <ChevronDownIcon />
                </span>
              </MultiSelect>
            )}
          </span>
          {/* The priority stays enabled while another write is in flight and queues a pick behind
          it, as the status does and as its own control says: a press straight out of the
          title's editor lands on it. The assignee and the children's progress stand in the
          sidebar now (the design's 11.2). */}
          <PriorityEditor
            disabled={isClosed}
            issueKey={issue.key}
            variant="header"
            write={priorityWrite}
          />
        </>
      ) : null}
      {drawsPull ? <HeaderPullRequest issue={issue} /> : null}
      {drawsState ? (
        <>
          {/* The count's press reads the address, and so does the hold of a press whose focus
              is owed (`waiting.ts`), each in a component of its own: the line reads none, so a
              change of the address, as a press of the view row makes, draws the count again and
              neither the line nor its other controls. */}
          <WaitingPressHold />
          <WhoseTurnCount issue={issue} />
          {/* One marker, where the route reaches nobody; whether it reaches anyone otherwise, and
          the route itself, are the sidebar's. It speaks for the saved route only. The approval
          and the labels stand in the sidebar's Review and Labels groups. */}
          {writes.drafts.route === (issue.route ?? "") ? (
            <UnreachableRouteMarker issue={issue} showRoute />
          ) : null}
        </>
      ) : null}
    </div>
  );
}

/**
 * What waits on the reader - or, while nothing does, whose turn the issue is - in the state
 * line (`useWhoseTurn`). A component of its own, drawn only in the part of the line that shows
 * it, so the pull request's own line at 760 px and below makes none of its reads.
 */
function WhoseTurnCount({ issue }: { issue: IssueDetails }): ReactNode {
  const { agentsTurn, waitingOnYou } = useWhoseTurn(issue);
  return waitingOnYou > 0 ? (
    // What waits on the reader is an orange dot and orange words, not a filled, ringed
    // pill: the page's one orange says what waits and nothing else wears it (the
    // design's Part 5, 22.4 fault 9, which revises 15.2's "The only orange fill", and
    // 21.2 rules 7 and 8; the triage's item 55). It is a control, because the reader
    // acts on what it counts (the prototype's `.waitchip`).
    <WaitingCount count={waitingOnYou} issueKey={issue.key} />
  ) : agentsTurn > 0 ? (
    <span
      className={`inline-flex h-9 shrink-0 items-center text-xs font-semibold layout-md:h-7 ${pageQuietText}`}
      data-testid="issue-whose-turn"
      {...pageChrome}
    >
      {/* One item, as the count's words are (`WaitingCount`), so they are laid out as a line
          of words and not as flex items side by side, and the count stands after a middle dot
          as the design's 11.1 row 6 draws it ("Waiting on agents · N"). */}
      <span>
        {PROPERTY_LABELS.waiting_on_agents} · <span {...authorText}>{agentsTurn}</span>
      </span>
    </span>
  ) : null;
}

/**
 * The count of what waits on the reader, `count` of the issue `issueKey`'s Dashboard items. Its
 * press (the plan's ST-3) moves the focus to the next item of Dashboard's list, and opens
 * Dashboard first where another control of the row or a document is drawn (`waiting.ts`), so it
 * reads the address, here and not in the line around it.
 */
function WaitingCount({ count, issueKey }: { count: number; issueKey: string }): ReactNode {
  const press = useWaitingPress(issueKey);
  return (
    <button
      className={`ds-control inline-flex h-9 shrink-0 items-center gap-2 text-xs font-semibold layout-md:h-7 ${dsOrangeText} ${focusVisibleRing}`}
      data-testid="issue-whose-turn"
      onClick={press}
      type="button"
      {...pageChrome}
    >
      <span aria-hidden="true" className={`size-2 shrink-0 rounded-full ${pageWaitingBg}`} />
      {/* The words are one item, so the flex gap is the dot's alone: as items of their
          own, the middle dot and the number each took the gap and the count drew
          "Waiting on you ·  2". The count stands after a middle dot, as the design's 11.1
          row 6 draws it ("Waiting on you · N"), where brackets stood before. */}
      <span>
        {PROPERTY_LABELS.waiting_on_you} · <span {...authorText}>{count}</span>
      </span>
    </button>
  );
}
