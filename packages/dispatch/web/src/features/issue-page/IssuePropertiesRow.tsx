import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { issueCoverageQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import type {
  Artifact,
  IssueChild,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import {
  bgTransparent,
  focusVisibleRing,
  pageInkText,
  pageLabelChip,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pageSegmentBg,
  pageSegmentDoneBg,
  pageSegmentProgressBg,
  pageWaitingBg,
  pageWaitingChip,
} from "../../theme/classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { gatedStepEntries, isProjectRoot } from "../issue/gated-steps";
import { PriorityEditor } from "../issue/PriorityControl";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { issueStatuses, openIssueStatuses, statusLabel } from "../project/board-model";
import { EVENT_FRESH } from "../refs/reference-target";
import { useMediaQuery } from "../shell/useDialog";
import { APPROVAL_CHIP } from "./approval-chip-box";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import { presetPath } from "./issue-address";
import { statusGlyph, statusTone } from "./issue-status";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { StatusGlyph } from "./StatusGlyph";
import { nodeIdOf as issueNodeIdOf } from "./tree-drafts";
import { type TreeAnswer, useReadUnloadedPages, useTreeRead } from "./tree-read/tree-read";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";
import { useHeldWhilePressed } from "./view-press";
import { type WaitingOnReader, type WaitingPress, waitingOnReader } from "./waiting";

/**
 * The header's one properties line (the prototype's `#hdr-props`): the status, the priority,
 * the assignee, the children's progress as a bar with its two counts, the count of what waits
 * on the reader - or, while nothing does, whose turn the issue is - the approval control, the
 * one marker where the issue's message route reaches nobody, and then the labels, as many as fit
 * on the line, which ends with a count of those left over that opens Details at its Labels row.
 * Nothing else: every other property, and every control of one, is in Details
 * (`IssueMargin.tsx`).
 *
 * The line wraps rather than scrolling: nothing here is reached by dragging a row sideways.
 */
export function IssuePropertiesRow({
  documentArtifact,
  isClosed,
  issue,
  onOpenLabels,
  priorityWrite,
  writes,
}: {
  documentArtifact: Artifact | undefined;
  isClosed: boolean;
  issue: IssueDetails;
  /** Opens Details at its Labels row, which lists every label with its control. */
  onOpenLabels: () => void;
  priorityWrite: IssuePriorityWrite;
  writes: IssueHeaderWrites;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const selectableStatuses = isClosed ? issueStatuses : openIssueStatuses;
  // A status picked while a write of the issue is in flight - the title saved by the blur that
  // the press on this control caused, or an earlier pick of the status still being saved - is
  // held by the header's writes (`pickStatus`: a keyed write in the issue's line, sent after the
  // write in flight), so the press lands on the control as it does with nothing edited, and the
  // header and Details read one status, the newest one held. No write disables the select, not
  // even its own: only a closed issue does. The browser moves the focus off a control that turns
  // disabled, so disabling the select while its pick saves would leave a keyboard pick's focus on
  // the page's body.
  const status = writes.pendingStatus ?? issue.status;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  // What the count counts, read from what the outline already reads under the same keys - the
  // reader's login, the decisions, the coverage's statements, and the tree read, which the
  // outline keeps fresh by its own rule (`TREE_FRESH`), whose decision nodes hang the Changes
  // written on them and whose comments are the Changes of a decision it holds no node for - and
  // kept fresh by the outline's own rule (`reference-target.ts`'s `EVENT_FRESH`): events
  // refresh them, never their age. Staleness is per observer, so each read here
  // takes that rule too, and the count costs no request of its own (`waiting.ts`). Until a
  // decision's node is held the count reads the Changes asked of it by their quotes, as
  // `decision-review.ts` does with no blocks read; a Change in a document the outline does not
  // read is read by its quote alone, as the tree places it.
  const viewerRead = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const decisions = useQuery({ ...issueDecisionsQuery(issue.key, true), ...EVENT_FRESH });
  const coverage = useQuery({ ...issueCoverageQuery(issue.key), ...EVENT_FRESH });
  const treeRead = useTreeRead(issue);
  // What the count is worked out from. `counted`: whether the reads the count is counted from
  // have settled, with their answer or their failure: until then the count may come at all, so
  // the line holds its place (`WaitingSlot`) rather than draw none and then push every control
  // after it along the line as the count arrives (R3: on a load of a large issue the approval
  // control slid 160 px right when the tree read answered). The tree read is not waited on here:
  // while it is out, the count is drawn with its "+" (`waiting.mayWait`, decision 583 (1)), in the
  // place the slot held.
  const reads: CountReads = {
    counted: !viewerRead.isPending && !decisions.isPending && !coverage.isPending,
    covered: coverage.data,
    decided: decisions.data,
    tree: treeRead.answer,
    viewer: viewerRead.data?.login,
  };
  // While a press on the view row waits on its view's reads, the count is worked out from what
  // these reads held as the press was made, and from what they hold once that view has drawn
  // (`useHeldWhilePressed`): a read that answers meanwhile draws the view pressed first, and the
  // count after it, in a task of its own at background priority (load cut 2,
  // dispatch://INFRA-5939/comment/58823816-4624-44ab-90b0-cf7cd63bff7f). The count's box holds its
  // place throughout (`WaitingSlot`, `countHeldGlyphs`).
  const held = useHeldWhilePressed(reads);
  // A count held behind a read that answered while the press waits may be low, so it is not shown
  // as final: it takes the "+" of a count with more to read until the hold is let go (decision
  // 583, amended, as the architect's condition on load cut 2 asks).
  const behind =
    held !== reads &&
    (Object.keys(reads) as (keyof CountReads)[]).some((read) => held[read] !== reads[read]);
  const nodeIdOf = useMemo(() => issueNodeIdOf(issue), [issue]);
  const heldWaiting = useWaitingOnReader(issue, nodeIdOf, held);
  // The detail carries waiting_on on every open ask; a response without it cannot say whose
  // turn it is, so the indicator stays off rather than shown wrong.
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const agentsTurn = openAsks.length - waitingOnHuman(openAsks).length;
  // At 760 px and below the line wraps over the screen's width (the header scrolls away there,
  // `HEADER_SCROLLS_QUERY`), so a count whose box changes - its digits past two, the agents' turn
  // in its place, nothing in its place (`countBox`) - can wrap the line anew, and the header's
  // height with it, moving the view under it. Where the hold would let go a count of another box
  // than it holds, it is let go at once there, in the commit of the read that changes it, and the
  // count is drawn as today until the press's hold ends: so the change comes before the view
  // pressed is drawn, and moves no row of it (rule 2; row 5 of the plan's "The count held while a
  // press waits", load cut 2). To know that, the count of the reads as they stand is worked out
  // in that commit, as today, wherever the held count is behind them at that width. From 761 px
  // up the hold keeps the count as it is: the load rows read the line there at 1440 px, where it
  // stands on one line with room for a count of another box.
  const wraps = useMediaQuery(HEADER_SCROLLS_QUERY);
  const letGoAtOnce = useRef(false);
  if (held === reads) letGoAtOnce.current = false;
  const liveWaiting = useWaitingOnReader(
    issue,
    nodeIdOf,
    behind && (wraps || letGoAtOnce.current) ? reads : undefined
  );
  const agentsDrawn = agentsTurn > 0 && knowsWhoseTurn;
  if (
    liveWaiting !== undefined &&
    countBox(reads.counted, liveWaiting, agentsDrawn) !==
      countBox(held.counted, heldWaiting, agentsDrawn)
  ) {
    letGoAtOnce.current = true;
  }
  const live = letGoAtOnce.current ? liveWaiting : undefined;
  const waiting = live ?? heldWaiting;
  const counted = live === undefined ? held.counted : reads.counted;
  // Whether the count takes "+": while a decision that may wait is marked (`waiting.mayWait`),
  // and while it is held behind a read that answered (`behind`).
  const more = waiting.mayWait > 0 || (behind && live === undefined);
  // A decision whose Change may stand on a page the tree read has not loaded is left out of the
  // count until that page is read (`waiting.ts`): the header reads the next pages and then the
  // older comment pages once the stage's view has drawn (`useTellViewDrawn`), until each such
  // Change is held or no such page is left (decisions 563 (4) and 574 (B)), so the count is right
  // on every view that holds an outline read.
  useReadUnloadedPages(issue, () => waiting.unread > 0);
  // The count holds the width of "(00+)" whether it draws a "+" or not, as the place held before
  // its reads answer does, so the count's box, and every control after it in the line, keeps its
  // place as those reads and the tree read answer (decision 583 (1), amended;
  // dispatch://INFRA-5939/comment/4dd365f7-6a58-4cca-ac93-b64298f71d02).
  const heldGlyphs = countHeldGlyphs(waiting.total, more);
  // The one shared read of the projects, under the key the shell's sidebar and the search
  // palette already hold, kept fresh by the feed's events as the count's reads are
  // (`EVENT_FRESH`), so a header mounted again does not send it a second time. Only a root of the
  // issue's project has gated steps at all (`isProjectRoot`: no parent, or a parent of another
  // project), so a child does not ask for the list, and while the read is pending or failed the
  // issue draws its one chip rather than claiming a gate it has not read.
  const projects = useQuery({ ...projectsQuery(), ...EVENT_FRESH, enabled: isProjectRoot(issue) });
  const projectRow = projects.data?.find((candidate) => candidate.key === issue.project);
  const entries = gatedStepEntries(projectRow, issue);
  // Which document a step reviews is `gated-steps.ts`'s to say, so the chip asks the drawn
  // entries rather than the gate's words: a gate that names no step for the primary document
  // leaves that document's own state and its two controls to the chip.
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  const approval = documentArtifact?.approval;
  const line = useRef<HTMLDivElement>(null);

  // The count's press, where an ask or a decision waits: it sets the Decisions filter's address
  // and leaves the press in that history entry as its `WaitingPress` mark, one number per press.
  // This part draws no view at that address; a later part's Decisions view reads the mark to put
  // the focus on the next item there that waits, each press on the one after the last. An
  // approval request alone puts the focus on the first chip or entry on this line of a document
  // whose request waits. Where the header draws no chip or entry of the waiting document -
  // another document of a child, or a document no step of a gated root names - the request is
  // counted and the press does nothing in the header, rather than put the focus on another
  // document's chip. A press made on the filter already replaces its entry, so Back leaves the
  // filter rather than walking back through the presses.
  const goToWaiting = () => {
    if (waiting.asks + waiting.decisions + waiting.mayWait > 0) {
      const press: WaitingPress = { waitingPress: performance.now() };
      const path = presetPath(issue.key, "decisions");
      navigate(path, { replace: pathname === path, state: press });
      return;
    }
    const control = [...(line.current?.querySelectorAll<HTMLElement>(APPROVAL_CHIP) ?? [])].find(
      (found) => waiting.approvals.includes(found.dataset.approvalArtifact ?? "")
    );
    control?.focus();
  };

  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5 border-b px-3.5 pt-1 pb-2.5 text-sm leading-5 min-[761px]:gap-x-3 min-[761px]:px-7 min-[761px]:pt-0.5 min-[761px]:pb-[7px] ${pageLineBorder} ${pageMutedText}`}
      data-testid="issue-state-actions"
      ref={line}
    >
      {/* The prototype's `.pill`: the status's shape and word inside a rule of its colour. The
          rule is drawn inside the pill's box, so the select can fill that box: 24 px tall at
          every width, the least a target may be (WCAG 2.5.8). The shape is an svg and not text,
          since the page's typeface lacks ◐; it hides itself from assistive technology and holds
          no words, so its span only centres it on the pill while the select stretches. */}
      <label
        className={`inline-flex min-h-6 shrink-0 items-stretch gap-1 rounded-full px-2 text-xs leading-[18px] font-semibold shadow-[inset_0_0_0_1px_currentColor] ${statusTone(status)}`}
      >
        <span className="self-center">
          <StatusGlyph glyph={statusGlyph(status)} />
        </span>
        {/* Sized to the status it shows, as the prototype's pill is; a browser with no
            `field-sizing` draws the select at its longest option, which is its own width. */}
        <select
          aria-label={PROPERTY_LABELS.status}
          className={`min-w-0 cursor-pointer appearance-none font-inherit outline-none [field-sizing:content] disabled:cursor-not-allowed disabled:opacity-50 ${bgTransparent} ${focusVisibleRing}`}
          disabled={isClosed}
          onChange={(event) => writes.pickStatus(event.target.value)}
          value={status}
        >
          {selectableStatuses.map((choice) => (
            <option key={choice} value={choice}>
              {statusLabel(choice)}
            </option>
          ))}
        </select>
      </label>
      {/* The priority and the assignee stay enabled while another write is in flight and queue a
          pick behind it, as the status does and as their own controls say: a press straight out
          of the title's editor lands on them. */}
      <PriorityEditor
        disabled={isClosed}
        issueKey={issue.key}
        variant="header"
        write={priorityWrite}
      />
      <AssigneeControl
        assignee={issue.assignee}
        disabled={isClosed}
        issueKey={issue.key}
        variant="header"
      />
      <ChildrenProgress childIssues={issue.children ?? []} />
      {!counted ? (
        <WaitingSlot />
      ) : waiting.total + waiting.mayWait > 0 ? (
        // The prototype's `.waitchip`: a control, because the reader acts on what it counts.
        <button
          className={`${WAITING_CHIP_BOX} ${pageWaitingChip} ${focusVisibleRing}`}
          data-testid="issue-whose-turn"
          onClick={goToWaiting}
          type="button"
          {...pageChrome}
        >
          <span aria-hidden="true" className={`size-2 shrink-0 rounded-full ${pageWaitingBg}`} />
          {/* The words are one item, so the flex gap is the dot's alone: as items of their own,
              the brackets and the number each took the gap and the count drew "Waiting on
              you ( 2 )". While a decision that may wait is marked (`waiting.mayWait`), or the
              count is held behind a read that answered (`behind`), the number takes "+", as
              every count with more to read does (R15, decisions 580 and 583 (1)): "(1+)", or
              "(0+)" where only such decisions may wait. */}
          <span>
            {PROPERTY_LABELS.waiting_on_you} (
            <span {...authorText}>
              {waiting.total}
              {more ? "+" : ""}
            </span>
            )
            {heldGlyphs === "" ? null : (
              // What the count may still take, held after the brackets so nothing but the
              // number stands between them (`countHeldGlyphs`): glyphs of their own width that
              // are not seen or heard, and that no text of the count holds.
              <span
                aria-hidden="true"
                className="after:invisible after:content-[attr(data-plus-held)]"
                data-plus-held={heldGlyphs}
              />
            )}
          </span>
        </button>
      ) : agentsTurn > 0 && knowsWhoseTurn ? (
        <span
          className={`inline-flex shrink-0 items-center text-xs leading-[22px] font-semibold ${pageQuietText}`}
          data-testid="issue-whose-turn"
          {...pageChrome}
        >
          {/* One item, as the count's words are above, so they are laid out as a line of words
              and not as flex items side by side. */}
          <span>
            {PROPERTY_LABELS.waiting_on_agents} (<span {...authorText}>{agentsTurn}</span>)
          </span>
        </span>
      ) : null}
      {/* The approval control: a root issue of a gated project reads its gate step by
          step, and the one chip stays beside those steps whenever no step reviews the primary
          document, so an open request on that document can always be answered here. Every
          other issue keeps the one chip, which says "Not requested" while nobody has asked.
          Each document whose own request waits on the reader carries its own Approve and
          Request changes here, the chip and each entry alike, and no other does; they are
          Details' otherwise, with the steps' reasons. The chip, and each step's name, chip and
          two actions (`layout="contents"`), are items of this line, the two actions kept
          together as one: the approval control stands beside the count, and where the line has
          no room left the two actions take the line under it together. */}
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : approval === undefined ||
        approval.state === "draft" ? (
        <span className={approvalPillClassName("draft", "compact")} {...pageChrome}>
          {CONTROL_LABELS.not_requested}
        </span>
      ) : (
        <ApprovalChip
          artifact={documentArtifact}
          keepActionsTogether
          layout="contents"
          showActions={waiting.approvals.includes(documentArtifact.id)}
          size="compact"
          variant="header"
        />
      )}
      {/* A root's steps are drawn once the projects read answers; until then the line holds a
          place of a step's height where they will stand, so the line keeps its height and its
          items keep their places when they come (R3). It takes no width, and its margin takes
          back the gap after it, so a gate with no step leaves the line as it was. */}
      {isProjectRoot(issue) && projects.isPending ? (
        <span
          aria-hidden="true"
          className="inline-flex min-h-6 w-0 -mr-2.5 min-[761px]:-mr-3"
          data-approval-steps-slot=""
        />
      ) : entries.length === 0 ? null : (
        <ApprovalSteps
          actionsOn={waiting.approvals}
          entries={entries}
          layout="contents"
          primaryArtifactId={issue.primary_artifact_id}
          reasons={false}
          size="compact"
        />
      )}
      {/* One marker, where the route reaches nobody; whether it reaches anyone otherwise, and
          the route itself, are Details'. It speaks for the saved route only. */}
      {writes.drafts.route === (issue.route ?? "") ? (
        <UnreachableRouteMarker issue={issue} showRoute />
      ) : null}
      <HeaderLabels labels={issue.labels ?? []} onOpenAll={onOpenLabels} />
    </div>
  );
}

/** The box of the count of what waits on the reader, which its held place draws too
 *  (`WaitingSlot`): the prototype's `.waitchip`. Its digits are tabular, so a count of two digits
 *  is as wide as the place held for it. */
const WAITING_CHIP_BOX =
  "inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 text-xs leading-[22px] font-semibold tabular-nums";

/**
 * The place the properties line holds for the count of what waits on the reader while the reads
 * it is counted from are out (R3, "The places held" row 2): the count's own box, its dot and its
 * words with a count of two digits and its "+", "(00)+", drawn invisible and hidden from assistive
 * technology, so the count drawn in its place once the reads answer, which holds that same width
 * (`countHeldGlyphs`), takes the box it held and moves nothing after it. A count of three digits
 * or more, the agents' turn in its place, or no count at all once the reads answer, changes the
 * line by that difference alone.
 */
function WaitingSlot(): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`${WAITING_CHIP_BOX} invisible`}
      data-whose-turn-slot=""
      {...pageChrome}
    >
      <span className="size-2 shrink-0 rounded-full" />
      <span>{PROPERTY_LABELS.waiting_on_you} (00)+</span>
    </span>
  );
}

/** How many digits the count of what waits on the reader holds a place for, as the place the
 *  line holds for it before its reads answer does (`WaitingSlot`'s "(00)+"). */
const HELD_COUNT_DIGITS = 2;

/**
 * The glyphs the count of what waits on the reader holds past its own, so its box keeps its
 * width while the count may still change (decision 583 (1), amended;
 * dispatch://INFRA-5939/comment/4dd365f7-6a58-4cca-ac93-b64298f71d02): a "0" for each digit the
 * number lacks of two, and a "+" where the count draws none. So the place held while the reads
 * are out ("(00)+", `WaitingSlot`), a count drawn as "(9+)" while the tree read is out, which
 * holds "0", and the "(20)" its answer brings, which holds "+", are each as wide as "(00+)", in
 * whatever order the reads answer, and nothing after the count moves. A count of three digits or
 * more changes the line by that difference alone, as the place held before its reads answer does.
 */
export function countHeldGlyphs(total: number, plus: boolean): string {
  const digits = Math.max(0, HELD_COUNT_DIGITS - String(total).length);
  return `${"0".repeat(digits)}${plus ? "" : "+"}`;
}

/** What the count of what waits on the reader is worked out from (`IssuePropertiesRow`), as a
 *  press holds it (`useHeldWhilePressed`): whether its reads have settled, the coverage, the
 *  decisions, the tree read's answer and the reader's login. */
interface CountReads {
  readonly counted: boolean;
  readonly covered: IssueCoverage | undefined;
  readonly decided: IssueDecisions | undefined;
  readonly tree: TreeAnswer | undefined;
  readonly viewer: string | undefined;
}

/** The count of what waits on the reader worked out from `reads` (`waitingOnReader`), once for
 *  each set of them, and none where no reads are given. */
function useWaitingOnReader(
  issue: IssueDetails,
  nodeIdOf: (reference: string) => string | undefined,
  reads: CountReads
): WaitingOnReader;
function useWaitingOnReader(
  issue: IssueDetails,
  nodeIdOf: (reference: string) => string | undefined,
  reads: CountReads | undefined
): WaitingOnReader | undefined;
function useWaitingOnReader(
  issue: IssueDetails,
  nodeIdOf: (reference: string) => string | undefined,
  reads: CountReads | undefined
): WaitingOnReader | undefined {
  const given = reads !== undefined;
  const covered = reads?.covered;
  const decided = reads?.decided;
  const tree = reads?.tree;
  const viewer = reads?.viewer;
  const statements = useMemo(
    () =>
      given ? new Set((covered?.requirements ?? []).map((one) => nodeIdOf(one.ref))) : undefined,
    [covered, given, nodeIdOf]
  );
  return useMemo(
    () =>
      statements === undefined
        ? undefined
        : waitingOnReader(
            issue,
            viewer,
            decided,
            (reference) => statements.has(nodeIdOf(reference)),
            tree
          ),
    [decided, issue, nodeIdOf, statements, tree, viewer]
  );
}

/**
 * All of the count that decides where the properties line wraps: whether the line draws the
 * count, or the place held for it while its reads are out, which is as wide (`WaitingSlot`), and
 * then how many digits its box holds - two, or the count's own where it has more
 * (`countHeldGlyphs`); the agents' turn in its place (`agentsTurn`, whether the line draws it
 * where nothing waits on the reader); or nothing. Two counts of one box lay the line out alike:
 * the "+" changes nothing of it, since the box holds the "+"'s place whether it draws one or not.
 */
function countBox(counted: boolean, waiting: WaitingOnReader, agentsTurn: boolean): string {
  if (!counted) return `a count of ${HELD_COUNT_DIGITS} digits`;
  if (waiting.total + waiting.mayWait > 0) {
    return `a count of ${Math.max(HELD_COUNT_DIGITS, String(waiting.total).length)} digits`;
  }
  return agentsTurn ? "the agents' turn" : "nothing";
}

/** How many segments the bar draws one child each before it is one bar instead: past this the
 *  segments, sharing the bar's 48 px at 760 px and below with a 2 px gap between each two, are
 *  each under 2 px wide, too narrow to tell one child from the next. */
const MOST_SEGMENTS = 12;

/**
 * The children's progress (the prototype's `.kids-prog`): the direct children done of
 * total, the bar, and the whole subtree done of total, each count with its label, because the
 * two numbers differ and a reader cannot tell which is which from the numbers alone. An issue
 * with no children draws none of it.
 *
 * Each count draws "Children 3 of 24" and "All issues under it 3 of 24", with no "done" at any
 * width, and carries its whole sentence as its name, "3 of 24 children done", for a reader who
 * hears it; the bar is 48 px wide at 760 px and below and 64 px above, whatever the number of
 * children: up to `MOST_SEGMENTS` children share it as one segment each, and past that it is one
 * bar filled to the share done. That keeps the line of a large root - 24 children, a gated step
 * waiting on the reader, 20 labels - inside the header's height limits.
 */
export function ChildrenProgress({
  childIssues,
}: {
  childIssues: readonly IssueChild[];
}): ReactNode {
  if (childIssues.length === 0) return null;
  const done = childIssues.filter((child) => child.status === "done").length;
  const subtree = childIssues.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  const moving = childIssues.filter(
    (child) =>
      child.status === "in_progress" ||
      child.status === "testing" ||
      child.status === "needs_review"
  ).length;
  // The words a reader hears, in the order a sentence reads them; the drawn words lead with
  // the label, as the line does, and leave "done" to this name.
  const childrenName = [
    done,
    CONTROL_LABELS.count_of,
    childIssues.length,
    CONTROL_LABELS.children.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  const subtreeName = [
    subtree.done,
    CONTROL_LABELS.count_of,
    subtree.total,
    CONTROL_LABELS.count_of,
    CONTROL_LABELS.whole_tree.toLowerCase(),
    CONTROL_LABELS.count_done,
  ].join(" ");
  return (
    // Two items from 761 px up; at 760 px and below one item, the direct count, the bar, then
    // the whole tree's count, so the line wraps around it rather than between the two, and the
    // item wraps inside itself only where a line is narrower than it, as at 320 px.
    <span className="inline-flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5 min-[761px]:contents">
      {/* `role="img"`: a span's own name is not read, and an image's is, in place of what it
          draws, so the count is heard once, whole. */}
      <span
        aria-label={childrenName}
        className={`inline-flex shrink-0 items-center gap-2 font-medium ${pageInkText}`}
        data-testid="issue-progress-children"
        role="img"
        {...pageChrome}
      >
        <span>
          {CONTROL_LABELS.children} <span {...authorText}>{done}</span> {CONTROL_LABELS.count_of}{" "}
          <span {...authorText}>{childIssues.length}</span>
        </span>
        <span aria-hidden="true" className="inline-flex w-12 shrink-0 gap-0.5 min-[761px]:w-16">
          {childIssues.length > MOST_SEGMENTS ? (
            <span
              className={`relative block h-2 flex-1 overflow-hidden rounded-sm ${pageSegmentBg}`}
            >
              <span
                className={`absolute inset-y-0 left-0 block ${pageSegmentDoneBg}`}
                style={{ width: `${(100 * done) / childIssues.length}%` }}
              />
            </span>
          ) : (
            childIssues.map((child, index) => (
              <span
                className={`block h-2 flex-1 rounded-sm ${
                  index < done
                    ? pageSegmentDoneBg
                    : index < done + moving
                      ? pageSegmentProgressBg
                      : pageSegmentBg
                }`}
                key={child.key}
              />
            ))
          )}
        </span>
      </span>
      <span
        aria-label={subtreeName}
        className={`shrink-0 text-xs leading-5 ${pageMutedText}`}
        data-testid="issue-progress-subtree"
        role="img"
        {...pageChrome}
      >
        {CONTROL_LABELS.whole_tree} <span {...authorText}>{subtree.done}</span>{" "}
        {CONTROL_LABELS.count_of} <span {...authorText}>{subtree.total}</span>
      </span>
    </span>
  );
}

/**
 * The labels, in Dispatch's order, as many as fit on what is left of the line once every other
 * property is drawn, and then the count of those left over, which opens Details at its Labels
 * row, where every label is listed with its control. An issue whose labels fit draws them all
 * and no count. Where what is left of a line holds no label and the count has gone on to the
 * next line anyway, the labels go on with it.
 *
 * What fits is read off the page, never guessed at a width the typeface decides: every chip is
 * laid out, first with no count drawn, and where they all fit on the box's first line the line
 * draws them all and no count; otherwise they are laid out again with the count drawn at its
 * widest, and the chips past the end of the box's first line are then left out, so the line
 * holds no word it hides. The count keeps the width it had in that reading, so the line breaks
 * around it as it did then and the count names every chip left out. That reading is taken in
 * the commit that lays the chips out whenever the labels change, again on the next frame
 * whenever the line's width does, and again whenever the document's fonts finish loading: the
 * typeface can arrive after the first reading, within the short block period of its
 * `font-display: optional` (`styles.css`), and widen the chips while the line keeps its
 * width. The frame between draws the last reading's chips at the new
 * widths: the box wraps and draws its first line only, so a chip that no longer fits goes onto a
 * line the box clips away rather than past its edge, and each frame draws a chip whole or not
 * at all.
 */
function HeaderLabels({
  labels,
  onOpenAll,
}: {
  labels: readonly string[];
  onOpenAll: () => void;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const count = useRef<HTMLButtonElement>(null);
  const key = labels.join("\n");
  const [fit, setFit] = useState<{ readonly key: string; readonly shown: number } | null>(null);
  // Null while the line is being read: every chip laid out, and the count at its widest.
  const shown = fit?.key === key ? fit.shown : null;
  useLayoutEffect(() => {
    const element = box.current;
    if (shown !== null || element === null) return;
    element.style.minWidth = "";
    const counter = count.current;
    // First with no count, and from its own width again after: labels that all fit on the line
    // alone draw no count, where a reading with the count beside them would leave one out
    // for the count's room.
    if (counter !== null) {
      counter.style.minWidth = "";
      counter.style.display = "none";
    }
    const all = labelsThatFit(element) === labels.length;
    if (counter !== null) counter.style.display = "";
    if (all) {
      setFit({ key, shown: labels.length });
      return;
    }
    let fits = labelsThatFit(element);
    // Where what is left of a line holds not even the first chip and the count has gone on to
    // the next line anyway, the box takes that chip's width, or the line's where the chip is
    // wider, and so goes on with the count: that costs the header no line and draws the labels
    // the next line has room for (a property with a value is drawn). Every reading is
    // taken before the commit is drawn.
    const first = element.querySelector<HTMLElement>("[data-header-label]");
    const countTop = counter?.getBoundingClientRect().top;
    if (
      fits === 0 &&
      first !== null &&
      countTop !== undefined &&
      countTop >= element.getBoundingClientRect().bottom
    ) {
      // The first chip stands after the line's gap the box took back, so the box takes that too.
      const lead = -Number.parseFloat(getComputedStyle(element).marginLeft) || 0;
      element.style.minWidth = `min(${Math.ceil(first.getBoundingClientRect().width + lead)}px, calc(100% + ${lead}px))`;
      fits = labelsThatFit(element);
    }
    // The count drawn next names fewer labels and can be narrower: at its own width it would
    // leave room the line breaks differently around - onto the line it had wrapped from - and
    // the box, narrower then, would hide chips the count does not name. Held at the width it
    // has in this reading, the line breaks as it was read.
    if (counter !== null) counter.style.minWidth = `${counter.getBoundingClientRect().width}px`;
    setFit({ key, shown: fits });
  });
  // A width the line changes to is read again on the next frame, so the reading is a commit
  // of its own rather than one inside the observer's notification. A typeface that loads after
  // the reading can widen the chips while the box keeps its width, which the observer does not
  // see, so the line is read again on each `loadingdone` of the document's fonts too. Both are
  // added in a layout effect, which runs in the same commit right after the reading above, so no
  // event falls between the two. Added after the page is drawn, they would miss a typeface that
  // finished loading in that gap: its `loadingdone` would fire with no listener, and the
  // observer's first notification would find the width unchanged, so the line would keep the
  // fit it read with the old typeface.
  const hasLabels = labels.length > 0;
  useLayoutEffect(() => {
    const element = box.current;
    if (!hasLabels || element === null || typeof ResizeObserver === "undefined") return;
    let frame = 0;
    let width = element.clientWidth;
    const observer = new ResizeObserver(() => {
      if (element.clientWidth === width) return;
      width = element.clientWidth;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => setFit(null));
    });
    observer.observe(element);
    // The unit suite's DOM has no font set, and so no typeface to wait for.
    const fonts = "fonts" in document ? document.fonts : undefined;
    const readAgain = () => setFit(null);
    fonts?.addEventListener("loadingdone", readAgain);
    return () => {
      cancelAnimationFrame(frame);
      observer.disconnect();
      fonts?.removeEventListener("loadingdone", readAgain);
    };
  }, [hasLabels]);
  if (labels.length === 0) return null;
  const left = labels.length - (shown ?? 0);
  return (
    <>
      {/* `relative`: the chips' offsets are read against this box (`labelsThatFit`). One chip
          high - 20 px, the chip's 18 px line and its two borders, at any root size - wrapping
          and clipped: a chip that does not fit goes onto a line that is not drawn. A line always
          holds its first item, so that item is an empty one the height of a chip, which takes no
          width: the first chip wraps too when it does not fit. The box takes back the line's gap
          before it (`-ml-2.5`, `-ml-3`, the line's `gap-x-2.5` and `gap-x-3`), and that first item
          gives it to the first chip by its margin and the box's own gap (4 or 6 px and 6 px), so
          a chip stands where it would after the line's gap, and a box that draws no chip costs the
          line no gap: the count after it fits where it and its own gap do. */}
      <div
        className="relative -ml-2.5 flex h-[20px] min-w-0 flex-[1_1_0] flex-wrap gap-1.5 overflow-hidden min-[761px]:-ml-3"
        data-testid="issue-header-labels"
        ref={box}
      >
        <span aria-hidden="true" className="mr-1 h-[20px] w-0 shrink-0 min-[761px]:mr-1.5" />
        {labels.slice(0, shown ?? labels.length).map((label) => (
          <span
            className={`inline-flex shrink-0 items-center rounded-md border px-[7px] text-xs leading-[18px] font-medium whitespace-nowrap ${pageLabelChip}`}
            data-header-label=""
            key={label}
            {...authorText}
          >
            {label}
          </span>
        ))}
      </div>
      {left === 0 ? null : (
        // 24 px tall at every width (WCAG 2.5.8). Tabular digits, so a count is as wide as any
        // other of as many digits.
        <button
          className={`inline-flex min-h-6 shrink-0 items-center text-xs leading-5 font-semibold tabular-nums underline underline-offset-[3px] ${pageInkText} ${focusVisibleRing}`}
          data-testid="issue-labels-left"
          onClick={onOpenAll}
          ref={count}
          type="button"
          {...pageChrome}
        >
          {/* One inline item for the words: a flex box drops the text that is only a space, and
              the count drew "+1label". */}
          <span>
            +<span {...authorText}>{left}</span>{" "}
            {left === 1 ? CONTROL_LABELS.labels_left_one : CONTROL_LABELS.labels_left_many}
          </span>
        </button>
      )}
    </>
  );
}

/** How many of the header's label chips stand on the box's first line and wholly inside it, in
 *  order: the first that wrapped below it or reaches past its end ends the run, as the line
 *  reads left to right. The box is the chips' offset parent, so its top is 0. */
function labelsThatFit(box: HTMLElement): number {
  const width = box.clientWidth;
  let fit = 0;
  for (const chip of box.querySelectorAll<HTMLElement>("[data-header-label]")) {
    if (chip.offsetTop > 0 || chip.offsetLeft + chip.offsetWidth > width + 0.5) break;
    fit += 1;
  }
  return fit;
}
