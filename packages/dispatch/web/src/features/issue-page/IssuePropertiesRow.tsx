import { type ReactNode, useState } from "react";
import type { IssueDetails } from "../../api/types";
import { ChevronDownIcon, dsGhostTrigger } from "../../components/design-controls";
import { MultiSelect } from "../../components/MultiSelect";
import { StatusGlyph } from "../../components/StatusGlyph";
import { dsOrangeText, pageWaitingBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { HeaderPullRequest } from "../issue/HeaderPullRequest";
import { PriorityEditor } from "../issue/PriorityControl";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { type IssueStatus, openIssueStatuses, statusLabel } from "../project/board-model";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useWaitingPress } from "./waiting";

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
  // The count's press (dispatch://INFRA-3940 R5, the plan's ST-3): the focus goes to the next
  // item of Dashboard's list, and Dashboard opens first where another control of the row or a
  // document is drawn (`waiting.ts`).
  const pressCount = useWaitingPress(issue.key);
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
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  // What waits on the reader: Dashboard's items, from the one rule and the reads Dashboard reads
  // (`features/dashboard/useWaitingItems.ts`), so the count is the number of Dashboard's items on
  // every view (dispatch://INFRA-5702/spec#b-r-header-count), one item for each approval
  // request however many documents it covers (root R13).
  const waiting = useWaitingItems(issue.key).items;
  // The detail carries waiting_on on every open ask; a response without it cannot say whose
  // turn it is, so the indicator stays off rather than shown wrong.
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const agentsTurn = openAsks.length - waitingOnHuman(openAsks).length;

  // The pull request alone stands under the title at 760 px and below; every other member of
  // the line stands above it there, and all of them on one line from 761 px up.
  const drawsState = part !== "pull";
  const drawsPull = part !== "state";
  return (
    <div
      // The `state` part stands inside the identity block, which has the header's own padding
      // already, so it draws bare there, 12 px below the row above it and 8 px above the
      // title. A control is 36 px tall below 768 px and its press square 44 px (the design's
      // 15.1), so each line's squares reach 4 px past it: at 8 px the waiting count's square,
      // which `styles.css` centres a pixel above its box, reached 1 px into the square of the
      // copy control and of Pin on the row above (step 9's review, the 390 px hit targets of
      // Part 5, 22.3). 12 px is the step of the scale that leaves the two lines apart.
      // Below 768 px the state line's controls stand 12 px apart, not 8: each is 36 px with a
      // 44 px press square, which reaches 4 px past it on each side, so at 8 px the status's
      // square and the priority's overlapped by 3 px (the audit of press squares, Part 5,
      // 22.3). The card's head holds its controls apart by the same step (`AskFrameHead`).
      className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-2 text-sm leading-5 empty:hidden ${
        part === "state"
          ? "mt-3 pb-2 max-md:gap-x-3"
          : `border-b px-4 pt-1 pb-2 min-[761px]:gap-x-3 min-[761px]:px-8 min-[761px]:pb-2 ${pageLineBorder}`
      } ${pageMutedText}`}
      data-testid={part === "pull" ? "issue-pull-line" : "issue-state-actions"}
    >
      {drawsState ? (
        <>
          {/* The status as one compact icon with no word beside it (dispatch://INFRA-6758 R2):
          the status is the select's value, which a screen reader reads with its name, and its
          menu lists each status by its word. The control carries no tooltip - no element of this
          page does (root R6) - so its name holds the status's word itself (the INFRA-6758
          architect, 2026-12-03, dispatch://INFRA-6758/comment/b2241d92-8d4a-4d19-aa96-4bb091dd9f03),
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
                <StatusGlyph set="chosen" status={status} />
                <span className="sr-only">
                  {`${PROPERTY_LABELS.status} ${statusLabel(status as IssueStatus)}`}
                </span>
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
                optionLabel={(choice) => statusLabel(choice as IssueStatus)}
                options={openIssueStatuses}
                searchLabel="Search statuses"
                triggerClassName={dsGhostTrigger}
                value={status}
              >
                {/* One inline row: the shared trigger draws what it is given inside a box of
                    its own, which lays it out inline, so a squeezed line wrapped the mark and
                    the chevron onto lines of their own. */}
                <span className="inline-flex items-center gap-1">
                  <StatusGlyph set="chosen" status={status} />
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
          {waiting.length > 0 ? (
            // What waits on the reader is an orange dot and orange words, not a filled, ringed
            // pill: the page's one orange says what waits and nothing else wears it (the
            // design's Part 5, 22.4 fault 9, which revises 15.2's "The only orange fill", and
            // 21.2 rules 7 and 8; the triage's item 55). It is a control, because the reader
            // acts on what it counts (the prototype's `.waitchip`).
            <button
              className={`ds-control inline-flex h-7 shrink-0 items-center gap-2 text-xs font-semibold max-md:h-9 ${dsOrangeText} ${focusVisibleRing}`}
              data-testid="issue-whose-turn"
              onClick={pressCount}
              type="button"
              {...pageChrome}
            >
              <span
                aria-hidden="true"
                className={`size-2 shrink-0 rounded-full ${pageWaitingBg}`}
              />
              {/* The words are one item, so the flex gap is the dot's alone: as items of their
              own, the middle dot and the number each took the gap and the count drew
              "Waiting on you ·  2". The count stands after a middle dot, as the design's 11.1
              row 6 draws it ("Waiting on you · N"), where brackets stood before. */}
              <span>
                {PROPERTY_LABELS.waiting_on_you} · <span {...authorText}>{waiting.length}</span>
              </span>
            </button>
          ) : agentsTurn > 0 && knowsWhoseTurn ? (
            <span
              className={`inline-flex h-7 shrink-0 items-center text-xs font-semibold max-md:h-9 ${pageQuietText}`}
              data-testid="issue-whose-turn"
              {...pageChrome}
            >
              {/* One item, as the count's words are above, so they are laid out as a line of
              words and not as flex items side by side, and the count stands after a middle dot
              as the design's 11.1 row 6 draws it ("Waiting on agents · N"). */}
              <span>
                {PROPERTY_LABELS.waiting_on_agents} · <span {...authorText}>{agentsTurn}</span>
              </span>
            </span>
          ) : null}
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
