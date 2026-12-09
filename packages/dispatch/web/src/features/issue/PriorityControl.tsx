import { type ReactNode, useId, useState } from "react";

import type { IssuePriority } from "../../api/types";
import {
  ChevronDownIcon,
  dsGhostTrigger,
  dsGhostTriggerFace,
} from "../../components/design-controls";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { type PageWords, usePageWords } from "../../components/tooltips";
import {
  badgeLow,
  dsOrangeText,
  dsRedText,
  dsStrokePaper,
  pageLabelChip,
  pagePaneBg,
  priorityBadge,
} from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { usePrototypeChoice } from "../prototype/prototype-choices";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectHeaderWrapper,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTrigger,
  badgeSelectWrapper,
} from "./badge-select";
import { inheritedPriorityWords, type PriorityView } from "./issue-priority";
import { PrioritySource } from "./PrioritySource";
import { type IssuePriorityWrite, useIssuePriority } from "./useIssuePriority";

/** The option that stands for no priority: a pick of it unsets the issue's priority. */
const UNSET = "";

/** The options in the order the list offers them: Unset, then P0 to P3 by their digits. */
const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
/** The priority list's trigger, which the Board's `p` and the issue page's `p`, `0`-`3` and
 *  Escape find it by: the shared list hands out no element of its own. */
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

/** P0's mark in the `design` control: the exclamation square today's header draws (`square`),
 *  or the three bars the new issue page's header draws (`bars`, the `header` variant's). The page
 *  that owns the control names it, so a card's head and the header of its page say P0 one way. */
export type PriorityUrgentMark = "square" | "bars";

/**
 * The priority editor for a surface that owns no write of its own - a list row, a board card,
 * an Inbox row - where this control is the only thing that writes that issue's priority.
 * `priority` is the issue's as the surface reads it (`issuePriority`).
 */
export function PriorityControl({
  chevron = true,
  compact = false,
  disabled,
  issueKey,
  priority,
  urgentMark,
  variant,
}: {
  /** Whether the `design` control draws the chevron that says it opens a list
   *  (`PriorityEditor`): a settled ask card's head draws none. */
  chevron?: boolean;
  /** Whether an unset priority draws its bars alone below `layout-md` (`PriorityEditor`): the
   *  ask card's head is one line there. */
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
  /** P0's mark in the `design` control (`PriorityEditor`): the owning page's. */
  urgentMark?: PriorityUrgentMark;
  variant?: "badge" | "design";
}): ReactNode {
  const write = useIssuePriority(issueKey, priority);
  return (
    <PriorityEditor
      chevron={chevron}
      compact={compact}
      disabled={disabled}
      issueKey={issueKey}
      urgentMark={urgentMark}
      variant={variant}
      write={write}
    />
  );
}

/**
 * The single priority editor: shows the issue's priority as the `P0`–`P3` badge (a muted
 * "Priority" tag when unset), and the badge is the trigger of the shared list's single pick
 * (`MultiSelect`) of Unset and P0–P3, whose text box narrows them as the reader types. It is the
 * same list on desktop and iPhone. The trigger fills the wrapper's tap target, 44 px (32 px from
 * `layout-md`), while the badge keeps its size, and the wrapper draws the keyboard focus ring. The
 * trigger is named `Priority of <KEY>` and then the badge's words, and it carries the mark
 * `PRIORITY_TRIGGER_SELECTOR` finds: the board's `p` reaches it through the focused card, and the
 * issue page's keys reach it in the header.
 *
 * `write` goes through `useIssuePriority`, so every surface gets the same optimistic update,
 * rollback and list refetch. A pick of the priority the issue holds writes nothing, as a
 * `<select>` set to the value it holds fires nothing. The trigger takes a press while a save is
 * in flight, and a pick made meanwhile is queued behind the save rather than refused. While the
 * host's `disabled` holds, the trigger is `aria-disabled` and never `disabled`, so it keeps the
 * reader's focus: a press of it opens no list, and a pick from a list that stood open as the hold
 * began writes nothing. A press on the trigger, or in the list it opens, stays out of the row,
 * card or header under it (`badgeReachHandlers`): a board card is a drag activator, and a held
 * tap on the badge must open the list, not lift the card.
 *
 * The host passes the write when it has other ways to set the same priority: the issue page
 * creates one for the page and shares it with the keyboard's `0`–`3` and the palette's Set
 * priority rows, so one refusal is reported once, here, by the control the reader is looking at.
 * The priority drawn is the write's (`IssueFieldWrite.shown`), so a pick from any of them shows
 * from its press.
 *
 * It draws the priority the issue works at, and where the issue inherits it, the issue it comes
 * from beside the badge: "P0 · from ACME-1" (`PrioritySource`), whose key is a link to that
 * issue. The source stands after the trigger and outside it, since its link is a control of its
 * own, so a press on the key follows the link and a press on the badge opens the list. The list
 * picks the issue's own priority, so for an inherited one it marks Unset, and a pick of a level
 * makes that level the issue's own. The trigger shows the level the issue works at, and for an
 * inherited one a hidden line describes it ("P0, from ACME-1", `aria-describedby`), so a screen
 * reader hears where that level comes from as well. While a pick of none waits for Dispatch's
 * answer, the control keeps the priority it drew and reads busy (`aria-busy`, and a quieter
 * look), since only the answer says what the issue inherits then.
 *
 * `variant="header"` draws the new issue page header's shape (the prototype's `.prio`): three
 * bars filled by how urgent the priority is, beside `P1` in the ink, or the word Priority in the
 * quiet grey while it has none. The list under it is the same either way.
 */
export function PriorityEditor({
  chevron = true,
  compact = false,
  disabled = false,
  issueKey,
  urgentMark = "square",
  variant = "badge",
  write,
}: {
  /** Whether the `design` control draws its chevron: a settled ask card's head draws none, since
   *  the card asks nothing more there. */
  chevron?: boolean;
  /** Whether an unset priority draws its bars alone below `layout-md` (the width of the frame
   *  the card stands in on the new issue page, the window's elsewhere): the ask card's head
   *  holds one 36 px line there, and the word would take a second (c-fixes row 1 at 390 px). */
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  /** P0's mark in the `design` control, which the page that owns the control names: the square
   *  of today's header by default, the bars of the new page's header where that page says so. */
  urgentMark?: PriorityUrgentMark;
  /** `design`: the ask card's and today's header's control in the design language
   *  (dispatch://INFRA-6758): a ghost control of the one control height, P1 to P3 the bars and
   *  P0 the owning page's mark (`urgentMark`), "No priority" when none, in the colour the reader
   *  chose for the prototype (`prototype-choices.ts`). */
  variant?: "badge" | "header" | "design";
  write: IssuePriorityWrite;
}): ReactNode {
  const page = usePageWords();
  const [open, setOpen] = useState(false);
  const { from, level: priority, own } = write.shown;
  const waitsForAnswer = write.pending && own === null;
  // The list picks the issue's own priority, so for an inherited one it marks Unset.
  const value = own === null ? UNSET : String(own);
  const tone = priority === null ? badgeLow : priorityBadge[priority];
  // Inside `NoTooltips` the badge is the new issue page's label chip, and the word Priority its
  // quiet words on the same ground, as the header variant says it in the quiet grey: each colour
  // there is one of that page's. The prototype's `.prio` draws how urgent a priority is by its
  // bars and its word, never by a colour, so P0 and P3 wear the same chip.
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : priority === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const label = priority === null ? (page?.PROPERTY_LABELS.priority ?? "Priority") : `P${priority}`;
  const mark = priority === null ? page?.pageChrome : page?.authorText;
  // The list's value is the issue's own priority, so an inherited one needs words of its own.
  // An own priority or none draws no hidden line, and its trigger keeps no description.
  const sourceId = useId();
  const inheritedWords =
    from === null || priority === null
      ? null
      : inheritedPriorityWords(priority, from, page?.CONTROL_LABELS.priority_from);
  // Inside `NoTooltips` the priority is a value, so it keeps `max-w-full` and breaks anywhere,
  // and its wrapper and the trigger in it narrow to the line rather than keep their width. The
  // header variant is the new page's shape alone, so it wraps on every surface. The source sits
  // after the trigger, so "P0 · from ACME-1" reads whole, and outside it, so its link takes the
  // press on it: a button holds no control of its own.
  return (
    <>
      <span
        aria-busy={waitsForAnswer || undefined}
        className={`${variant === "design" ? "inline-flex min-w-0 shrink-0" : variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled || waitsForAnswer ? "opacity-50" : ""}`}
        data-priority-control={variant === "design" ? (priority ?? "none") : undefined}
        {...badgeReachHandlers()}
      >
        <MultiSelect
          ariaDisabled={disabled}
          chevron={false}
          emptyMessage="No priority matches that."
          label={`Priority of ${issueKey}`}
          marks={PRIORITY_MARKS}
          mode="single"
          onOpenChange={(next) => setOpen(next && !disabled)}
          onPick={(picked) => {
            if (disabled || picked === value) return;
            write.submit(picked === UNSET ? null : (Number(picked) as IssuePriority));
          }}
          open={open}
          optionLabel={(option) => (option === UNSET ? "Unset" : `P${option}`)}
          options={PRIORITY_OPTIONS}
          searchLabel="Search priorities"
          triggerClassName={
            variant === "design"
              ? dsGhostTrigger
              : variant === "header" || page !== null
                ? badgeSelectPageTrigger
                : badgeSelectTrigger
          }
          triggerDescribedBy={inheritedWords === null ? undefined : sourceId}
          triggerTextClassName={variant === "design" ? dsGhostTriggerFace : undefined}
          value={value}
        >
          {variant === "design" ? (
            <DesignPriorityFace
              chevron={chevron}
              compact={compact}
              label={label}
              page={page}
              priority={priority}
              urgentMark={urgentMark}
            />
          ) : variant === "header" ? (
            <span
              className={`inline-flex min-w-0 max-w-full items-center gap-1 text-sm leading-5 font-semibold [overflow-wrap:anywhere] ${
                priority === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              <PriorityBars priority={priority} />
              {/* The header says "No priority" where the issue has none (the design's 11.1
                  row 4), not the field's name. */}
              {priority === null ? "No priority" : label}
              {/* The chevron the status beside it draws: this is a list the reader opens, and
                  on an open issue it said so by nothing at all (the design's Part 2, 11.1
                  row 4 and Part 5, 22.6 fault 7; the triage's item 56). A closed issue's
                  priority is a value to read, as its status is, and draws none. */}
              {disabled ? null : <ChevronDownIcon />}
            </span>
          ) : (
            <span
              className={`${page === null ? badgeSelectBadge : badgeSelectPageBadge} ${badgeTone}`}
              {...mark}
            >
              {label}
            </span>
          )}
        </MultiSelect>
        <PrioritySource
          className={`ml-1 min-w-0 [overflow-wrap:anywhere] ${variant === "badge" ? "text-xs" : "text-sm leading-5"}`}
          from={from}
        />
        {inheritedWords === null ? null : (
          <span className="sr-only" id={sourceId}>
            {inheritedWords}
          </span>
        )}
      </span>
      {write.failed ? (
        <QueryError
          message={write.stopped ?? `Could not update the priority of ${issueKey}.`}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
    </>
  );
}

/** The design variant's ink for `priority`: the muted grey while it has none, and P0 in the red
 *  and P1 in the orange where the reader chose the prototype's colours (`prototype-choices.ts`),
 *  else the ink. */
function designInk(priority: IssuePriority | null, colour: string): string {
  if (priority === null) return pageMutedText;
  if (colour !== "coloured") return pageInkText;
  if (priority === 0) return dsRedText;
  if (priority === 1) return dsOrangeText;
  return pageInkText;
}

/** What the design variant's trigger draws: P0's mark as the owning page names it
 *  (`urgentMark`) and P1 to P3 the bars, the priority or "No priority", and the chevron where the
 *  control still asks (`chevron`). It reads the colour the reader chose for the prototype itself,
 *  so only a control of the design variant follows that choice. */
function DesignPriorityFace({
  chevron,
  compact,
  label,
  page,
  priority,
  urgentMark,
}: {
  chevron: boolean;
  compact: boolean;
  label: string;
  page: PageWords | null;
  priority: IssuePriority | null;
  urgentMark: PriorityUrgentMark;
}): ReactNode {
  const [colour] = usePrototypeChoice("colour");
  return (
    <span
      className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${designInk(priority, colour)}`}
    >
      {priority === 0 && urgentMark === "square" ? (
        <UrgentSquare />
      ) : (
        <PriorityBars priority={priority} />
      )}
      {/* In a head of one 36 px line an unset priority is its bars alone below `layout-md`:
          "No priority" takes room that line has not got (`compact`; c-fixes row 1 at
          390 px, `inbox-phone.e2e.ts`). A priority that is set is two characters and
          stays. Inside `NoTooltips` "No priority" is the page's own word and a priority
          that is set is the issue's value, so each carries its own mark (R21). */}
      {priority === null ? (
        <span className={compact ? "hidden layout-md:inline" : undefined} {...page?.pageChrome}>
          No priority
        </span>
      ) : (
        <span {...page?.authorText}>{label}</span>
      )}
      {/* The chevron says the control opens a list. Below `layout-md` the card's head is
          one 36 px line, which this chevron took past its room: the head stood on two
          rows and the strip's issue lost its width (row 69). So the card keeps it from
          `layout-md` up, and the header's own priority draws it at every width, which is
          where the round read it missing (the design's Part 5, 22.8 fault 7, left open
          for the card at 390 px; the triage's item 56). A settled card draws none
          (`chevron`). */}
      {chevron ? <ChevronDownIcon className="hidden layout-md:block" /> : null}
    </span>
  );
}

/** P0's mark in the design language (its Part 5, critic round 1, fault 18): Linear's
 *  exclamation square, in the colour of the words beside it. */
export function UrgentSquare(): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      <rect fill="currentColor" height="12" rx="3" width="12" x="1" y="1" />
      <path
        className={dsStrokePaper}
        d="M7 4v3.6M7 9.9v.1"
        strokeLinecap="round"
        strokeWidth="1.8"
      />
    </svg>
  );
}

/** The prototype's priority shape: three rising bars, as many filled as the priority is urgent
 *  - three for P0, none for P3 or none set. `P1` beside it says the same in words. */
export function PriorityBars({ priority }: { priority: IssuePriority | null }): ReactNode {
  const filled = priority === null ? 0 : 3 - priority;
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      {[
        { height: 5, x: 1, y: 8 },
        { height: 8, x: 5.5, y: 5 },
        { height: 11, x: 10, y: 2 },
      ].map((bar, index) => (
        <rect
          className={index < filled ? "fill-page-ink" : "fill-page-hair"}
          height={bar.height}
          key={bar.x}
          rx="1"
          width="3"
          x={bar.x}
          y={bar.y}
        />
      ))}
    </svg>
  );
}
