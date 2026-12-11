/**
 * The marks every Inbox row wears, drawn the same way in the compact row beside the reading pane
 * and in the phone's row below its width: what kind of row it is, who wrote it, its issue's
 * status, how its issue is prioritised, how urgent the question is and where its issue's
 * approval stands. The status is the shared icon in the set the reader chose
 * (`components/StatusGlyph.tsx`) and the urgency the shared word in its `row` place
 * (`components/UrgencyWord.tsx`), each in this module's fixed column. Each one is `shrink-0`
 * and never wraps, so none of them can grow over the title or over the issue key beside it -
 * the row's own text is what shortens.
 */

import { createContext, type ReactNode, useContext } from "react";

import type {
  Actor,
  ApprovalGateLine,
  ArtifactApproval,
  AskUrgency,
  InboxThreadType,
} from "../../api/types";
import { StatusGlyph } from "../../components/StatusGlyph";
import { UrgencyWord } from "../../components/UrgencyWord";
import {
  dsStatusDoneText,
  pageHairBorder,
  pagePaperBg,
  priorityBadge,
  surfaceMutedStrongBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  pageMutedText,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { inheritedPriorityWords, type PriorityView } from "../issue/issue-priority";
import { PriorityBars, UrgentSquare } from "../issue/PriorityControl";
import { useAgentText } from "../refs/AgentName";
import type { InboxGroupBy } from "../refs/routes";
import { TYPE_LABELS } from "./grouping";

/** What the heading over a row's band says of every row under it, for the marks the row then
 *  leaves to that heading (`RowPriorityTag`; the design's Part 2, 10.1 row 2). Each row of the
 *  Inbox's list hands it inside its own element (`InboxRowShell`'s `groupedBy`): the list's
 *  grouping where the row's band draws a heading that names the band's value of it, and `none`
 *  where nothing over the row says it - under **Later**, whose heading names no value of any
 *  grouping, and where the list draws no heading over the row. A host that draws rows outside a
 *  grouped list leaves it at `none`, where every mark is the row's own to wear. */
export const InboxGroupedByContext = createContext<InboxGroupBy>("none");

/** One character per type, in place of the word the row used to spend a badge on. The ask
 *  card's head draws its kind with the same glyph (`AskFrameHead`'s `KindMark`). The message's
 *  envelope carries the text-presentation selector, so no platform draws it as a colour emoji. */
export const TYPE_GLYPHS: Record<InboxThreadType, string> = {
  agent: "✦",
  approval: "✓",
  comment: "❝",
  decision: "◆",
  message: "✉\uFE0E",
  question: "?",
};

/** What the row is, at the left edge of its first line, in the card's own neutral square
 *  (`AskFrameHead`'s `KindMark`): a hairline and the muted glyph, not a pale blue fill, so the
 *  row's mark and its card's are one mark (the design's Part 2, 9.2 row 1; Part 5, 21.2 rule 7;
 *  the Inbox list's item 7). The glyph is decoration; the name is the image's own label, so a
 *  reader who cannot see it is told the kind just the same. */
export function RowKindIcon({
  badge = false,
  type,
}: {
  badge?: boolean;
  type: InboxThreadType;
}): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[type]}
      className={`${KIND_SQUARE} ${badge ? pagePaperBg : ""}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">{TYPE_GLYPHS[type]}</span>
    </span>
  );
}

const KIND_SQUARE = `grid size-5 shrink-0 place-items-center rounded-md border text-xs leading-none font-semibold ${pageHairBorder} ${pageMutedText}`;

/** Who wrote the row, at its start in the compact row beside the reading pane (spec R15; the
 *  panels design, 18.2): a 36 px tile with their initials, round for a person and square for a
 *  session, as a turn's avatar draws them (`conversation/Avatar.tsx`), and the row's kind as a
 *  20 px badge on the tile's bottom corner, in the kind's own square (`RowKindIcon`). The box
 *  around the two is 36 px wide, as the tile is, and 52 px tall: the badge then sits on the
 *  tile's corner with its top below the initials' own line box, so it covers no letter, and both
 *  stand inside the row's lead at the row's 56 px (the audit of boxes, the design's Part 5,
 *  22.3). The tile is decoration: the row names who wrote on its line two, and the badge names
 *  the kind. `actor` is null where the reader wrote it, an answered ask's row in Done. */
export function RowAvatar({
  actor,
  type,
}: {
  actor: Actor | null;
  type: InboxThreadType;
}): ReactNode {
  const text = useAgentText();
  return (
    <span className="relative flex h-13 w-9 shrink-0" data-inbox-avatar="">
      <span
        aria-hidden="true"
        className={`grid size-9 place-items-center text-sm font-semibold ${
          actor?.kind === "session" ? "rounded-lg" : "rounded-full"
        } ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`}
        data-avatar=""
      >
        {actor === null ? "Y" : text.initials(actor)}
      </span>
      <span className="absolute right-0 bottom-0 flex">
        <RowKindIcon badge type={type} />
      </span>
    </span>
  );
}

/** The issue's status as its one compact mark with no word beside it (spec R2's icon; the
 *  panels design, 18.2), read from the list's own read: the status's rings icon, as the ask card's
 *  head draws it, named and titled by the status's words. Its fixed box gives it the design's
 *  16 px (Part 5, 21.2 rule 3). A row with no issue, or read from a server that sends no status,
 *  draws none. */
export function RowStatusMark({ status }: { status: string | undefined }): ReactNode {
  if (status === undefined || status === "") return null;
  return (
    <span
      className="flex size-4 shrink-0 items-center text-[16px] leading-none"
      data-inbox-status={status}
    >
      <StatusGlyph set="rings" status={status} />
    </span>
  );
}

/** The urgency's word in its `row` place (`UrgencyWord`) in a fixed 64 px column beside the
 *  priority's, kept empty on a row with none, so every row's urgency stands at one x. The
 *  architect approved 64 px at both layouts instead of the mock's 56 px: Blocking measures
 *  57.84375 px in the Inbox's existing font (plan v65,
 *  dispatch://INFRA-6758/comment/d19a2ccb-6ad8-4f7f-a4ef-3f5932450810). */
export function RowUrgencyColumn({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  return (
    <span className="flex w-16 shrink-0 items-center" data-inbox-urgency-column="">
      <UrgencyWord place="row" urgency={urgency} />
    </span>
  );
}

/** The words of a step's document's approval, as the issue page says them (INFRA-4948's R2): no
 *  document, or one still a draft, is "Not requested". */
function approvalWords(line: ApprovalGateLine): {
  readonly changed: boolean;
  readonly state: string;
  readonly words: string;
} {
  const { approval } = line;
  if (approval === null || approval.state === "draft") {
    return { changed: false, state: "not_requested", words: "Not requested" };
  }
  const version = approval.version ?? approval.latest_version;
  switch (approval.state) {
    case "approved":
      return { changed: false, state: "approved", words: gateLineWords(approval, false) };
    case "stale":
      return {
        changed: true,
        state: "stale",
        words: `${approval.kind === "plan_review" ? "Approved by plan review" : "Approved"} v${version}`,
      };
    case "awaiting":
      return { changed: false, state: "awaiting", words: "Awaiting approval" };
    case "changes_requested":
      return { changed: false, state: "changes_requested", words: "Changes requested" };
    default:
      return { changed: false, state: approval.state, words: approval.state };
  }
}

/** Each state's colour (the panels design, 18.2): an approval in the green Part 5's rule 7 gives
 *  it, a state that waits on a person in the text colour, and "Not requested" quiet. The words
 *  state each state, so the colour alone states nothing. The quiet words, these and the mark's
 *  step and "changed since", take the stronger muted shade whether or not the row is selected:
 *  the selected row's background is the muted surface (`InboxRowShell`), on which the plain
 *  muted shade falls under 4.5:1. */
const APPROVAL_TONES: Record<string, string> = {
  approved: dsStatusDoneText,
  awaiting: textPrimaryOnSurface,
  changes_requested: textPrimaryOnSurface,
  not_requested: textMutedOnSurfaceMuted,
  stale: dsStatusDoneText,
};

/**
 * Where the row's issue's approval stands, as words at the start of line two (the panels
 * design, 18.2; the architect's ruling, dispatch://INFRA-6758/comment/a06cf9db-14f3-46c6-8d48-38ebda7f2cc7):
 * `Approved v<N>`, `Approved v<N> · changed since`, `Awaiting approval`, `Changes requested` or
 * `Not requested`, the step's name first where the project gates more than one step and this
 * build names that step (`Verification · Awaiting approval`, `gateStepLabel`); a step it does not
 * know draws the state alone. The line it reads is the first the issue has not had approved, else
 * the last, as cybermonklabs/legion#6927's mark picks it, whether or not its step is named. It is
 * words at 12 px, not a pill, so neither row holds a chip. An issue whose project gates no step
 * carries one line, for its primary document and with no step, and draws that line's state. A
 * row whose read carries no gate - an item on no issue, and every read before #6927 - draws none.
 */
export function RowApprovalMark({
  gate,
}: {
  gate: readonly ApprovalGateLine[] | undefined;
}): ReactNode {
  if (gate === undefined) return null;
  const line = gate.find((each) => each.approval?.state !== "approved") ?? gate.at(-1);
  if (line === undefined) return null;
  const { changed, state, words } = approvalWords(line);
  const step = gate.length > 1 ? gateStepLabel(line.step) : undefined;
  return (
    <span className="shrink-0 text-xs font-medium whitespace-nowrap" data-inbox-approval={state}>
      {step === undefined ? null : <span className={textMutedOnSurfaceMuted}>{`${step} · `}</span>}
      <span
        className={
          Object.hasOwn(APPROVAL_TONES, state) ? APPROVAL_TONES[state] : textPrimaryOnSurface
        }
      >
        {words}
      </span>
      {changed ? <span className={textMutedOnSurfaceMuted}> · changed since</span> : null}
    </span>
  );
}

/** The kind of a thread's card in the reading column, drawn as the ask card's head draws its
 *  own (`AskFrameHead`'s `KindLabel`): the row's glyph in its square and the row's word, the
 *  type of the item the thread starts from, "❝ Comment" or "✦ Agent message" (the design's
 *  Part 2, 10.3 row 1). The word is drawn, not only labelled: a thread card carries no other
 *  word for what it is, which is the fault PreviewSmoke read in the column (c-fixes row 19). */
export function ThreadKindLabel({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      className="inline-flex h-7 shrink-0 items-center gap-2 text-sm font-semibold max-md:h-9"
      data-inbox-kind={type}
    >
      <span aria-hidden="true" className={KIND_SQUARE}>
        {TYPE_GLYPHS[type]}
      </span>
      {TYPE_LABELS[type]}
    </span>
  );
}

/** The owning issue's priority; a row whose issue has none, and every row with no issue at all,
 *  wears no tag. The tag draws the level the issue works at. A row has no room for the link the
 *  board and the issue page draw beside an inherited one, so the tag says where it comes from in
 *  its name and its tooltip instead: "P0, from ACME-1" (`inheritedPriorityWords`).
 *
 *  A band of a list grouped by priority says it in the heading over its rows, so no row under a
 *  priority's heading the list draws repeats the tag. A band whose heading names no priority -
 *  **Later**, which holds every snoozed ask whatever its priority - and a band drawn without its
 *  heading - the first band on a phone and at the middle widths - leave the tag to each of their
 *  rows (`InboxGroupedByContext`; the design's Part 2, 10.1 row 2; step 9's review, fix 16).
 *
 *  Each face keeps the place it is drawn in:
 *
 *  - by default, a thread's card (`ThreadRowCard.tsx`): the coloured tag the board and the issue
 *    header use, and nothing at all where the row wears no tag;
 *  - `compact`, the compact row beside the reading pane and the phone's row: Part 3's form, its
 *    bars - the exclamation square for P0 - and its label, "P1", in a 36 px column that a row
 *    wearing no tag keeps empty, so the urgency after it stands at one x on every row (the
 *    panels design, 18.2 and 18.6's K1). */
export function RowPriorityTag({
  compact = false,
  priority,
}: {
  compact?: boolean;
  priority: PriorityView;
}): ReactNode {
  const { from, level } = priority;
  const groupedBy = useContext(InboxGroupedByContext);
  let tag: ReactNode = null;
  if (level !== null && groupedBy !== "priority") {
    const words = from === null ? undefined : inheritedPriorityWords(level, from);
    const named = words === undefined ? {} : { "aria-label": words, role: "img", title: words };
    if (compact) {
      tag = (
        <span
          className={`inline-flex items-center gap-1 text-xs font-semibold whitespace-nowrap ${textPrimaryOnSurface}`}
          data-inbox-priority={`P${level}`}
          {...named}
        >
          {level === 0 ? <UrgentSquare /> : <PriorityBars priority={level} />}
          {`P${level}`}
        </span>
      );
    } else {
      const tone = priorityBadge[level];
      tag = (
        <span
          className={`inline-flex h-5 shrink-0 items-center rounded-sm px-1 text-xs font-semibold whitespace-nowrap ${tone.bg} ${tone.text}`}
          data-inbox-priority={`P${level}`}
          {...named}
        >
          P{level}
        </span>
      );
    }
  }
  if (!compact) return tag;
  return (
    <span className="flex w-9 shrink-0 items-center" data-inbox-priority-column="">
      {tag}
    </span>
  );
}

/** A missing document and a draft both mean nobody has requested approval. */
export function gateLineWords(approval: ArtifactApproval | null, showScope = true): string {
  return approval === null || approval.state === "draft"
    ? APPROVAL_NOT_REQUESTED_LABEL
    : approvalLabel(approval, showScope);
}

export function gateLineState(state: ArtifactApproval["state"]): string {
  return state === "draft" ? "not_requested" : state;
}
