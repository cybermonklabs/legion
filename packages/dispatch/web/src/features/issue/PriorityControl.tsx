import { type ReactNode, useId } from "react";

import type { IssuePriority } from "../../api/types";
import {
  ChevronDownIcon,
  dsGhostSelectBox,
  dsOverlaySelect,
} from "../../components/design-controls";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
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
  badgeSelectBadge,
  badgeSelectHeaderWrapper,
  badgeSelectOverlay,
  badgeSelectPageBadge,
  badgeSelectPageWrapper,
  badgeSelectWrapper,
} from "./badge-select";
import { inheritedPriorityWords, type PriorityView } from "./issue-priority";
import { PrioritySource } from "./PrioritySource";
import { type IssuePriorityWrite, useIssuePriority } from "./useIssuePriority";

const priorityOptions: readonly { label: string; value: IssuePriority | null }[] = [
  { label: "Unset", value: null },
  { label: "P0", value: 0 },
  { label: "P1", value: 1 },
  { label: "P2", value: 2 },
  { label: "P3", value: 3 },
];

/**
 * The priority editor for a surface that owns no write of its own - a list row, a board card,
 * an Inbox row - where this control is the only thing that writes that issue's priority.
 * `priority` is the issue's as the surface reads it (`issuePriority`).
 */
export function PriorityControl({
  compact = false,
  disabled,
  issueKey,
  priority,
  variant,
}: {
  /** Whether an unset priority draws its bars alone below 768 px (`PriorityEditor`): the ask
   *  card's head is one line there. */
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
  variant?: "badge" | "design";
}): ReactNode {
  const write = useIssuePriority(issueKey, priority);
  return (
    <PriorityEditor
      compact={compact}
      disabled={disabled}
      issueKey={issueKey}
      variant={variant}
      write={write}
    />
  );
}

/**
 * The single priority editor: shows the issue's priority as the `P0`–`P3` badge (a muted
 * "Priority" tag when unset) and, on click, tap, Enter or Space, opens a native `<select>` to
 * pick P0–P3 or Unset — the same picker on desktop and iPhone. The select is laid invisibly over
 * the badge so the tap target stays 44 px (32 px from `md`) while the badge keeps its size, and
 * the wrapper draws the keyboard focus ring. `write` goes through `useIssuePriority`, so every
 * surface gets the same optimistic update, rollback and list refetch. The select stays enabled
 * while a save is in flight: a disabled control drops the focus it holds and leaves the tab
 * order, and a pick made meanwhile is queued behind the save rather than refused. A press on the
 * select stays on the select: a board card is a drag activator, and a held tap on the badge must
 * open the picker, not lift the card. The select is labelled `Priority of <KEY>`; the board's `p`
 * reaches it through the focused card.
 *
 * The host passes the write when it has other ways to set the same priority: the issue page
 * creates one for the page and shares it with the keyboard's `0`–`3` and the palette's Set
 * priority rows, so one refusal is reported once, here, by the control the reader is looking at.
 * The priority drawn is the write's (`IssueFieldWrite.shown`), so a pick from any of them shows
 * from its press.
 *
 * It draws the priority the issue works at, and where the issue inherits it, the issue it comes
 * from beside the badge: "P0 · from ACME-1" (`PrioritySource`), whose key is a link laid over the
 * select, so a press on it follows the link and a press anywhere else opens the picker. The
 * select picks the issue's own priority, so for an inherited one it reads Unset, and a pick of a
 * level makes that level the issue's own. The badge is hidden from a screen reader, so for an
 * inherited priority a hidden line describes the select ("P0, from ACME-1", `aria-describedby`)
 * and the reader hears the priority the issue works at, not only Unset. While a pick of none
 * waits for Dispatch's answer, the control keeps the priority it drew and reads busy
 * (`aria-busy`, and a quieter look), since only the answer says what the issue inherits then.
 *
 * `variant="header"` draws the new issue page header's shape (the prototype's `.prio`): three
 * bars filled by how urgent the priority is, beside `P1` in the ink, or the word Priority in the
 * quiet grey while it has none. The select over it is the same either way.
 */
export function PriorityEditor({
  compact = false,
  disabled = false,
  issueKey,
  variant = "badge",
  write,
}: {
  /** Whether an unset priority draws its bars alone below 768 px: the ask card's head holds one
   *  36 px line there, and the word would take a second (c-fixes row 1 at 390 px). */
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  /** `design`: the ask card's and the header's control in the design language
   *  (dispatch://INFRA-6758): a ghost control of the one control height, P0's mark the
   *  exclamation square and P1 to P3 the bars, "No priority" when none, in the colour the
   *  reader chose for the prototype (`prototype-choices.ts`). */
  variant?: "badge" | "header" | "design";
  write: IssuePriorityWrite;
}): ReactNode {
  const page = usePageWords();
  const [colour] = usePrototypeChoice("colour");
  const { from, level: priority, own } = write.shown;
  const waitsForAnswer = write.pending && own === null;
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
  // The select's value is the issue's own priority, so an inherited one needs words of its own.
  // An own priority or none draws no hidden line, and its select keeps no description.
  const sourceId = useId();
  const inheritedWords =
    from === null || priority === null
      ? null
      : inheritedPriorityWords(priority, from, page?.CONTROL_LABELS.priority_from);
  // Inside `NoTooltips` the priority is a value, so it keeps `max-w-full` and breaks anywhere,
  // and its wrapper narrows to the line rather than keep its width. The header variant is the
  // new page's shape alone, so it wraps on every surface. The source sits between the badge and
  // the select, so "P0 · from ACME-1" reads whole, and above the select, so its link takes the
  // press on it while the words around it let a press through to the select.
  return (
    <>
      <span
        aria-busy={waitsForAnswer || undefined}
        className={`${variant === "design" ? dsGhostSelectBox : variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled || waitsForAnswer ? "opacity-50" : ""}`}
        data-priority-control={variant === "design" ? (priority ?? "none") : undefined}
      >
        {variant === "design" ? (
          <span
            aria-hidden="true"
            className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${
              priority === null
                ? pageMutedText
                : colour === "coloured" && priority === 0
                  ? dsRedText
                  : colour === "coloured" && priority === 1
                    ? dsOrangeText
                    : pageInkText
            }`}
          >
            {priority === 0 ? <UrgentSquare /> : <PriorityBars priority={priority} />}
            {/* In a head of one 36 px line an unset priority is its bars alone below 768 px:
                "No priority" takes room that line has not got (`compact`; c-fixes row 1 at
                390 px, `inbox-phone.e2e.ts`). A priority that is set is two characters and
                stays. Inside `NoTooltips` "No priority" is the page's own word and a priority
                that is set is the issue's value, so each carries its own mark (R21). */}
            {priority === null ? (
              <span className={compact ? "max-md:hidden" : undefined} {...page?.pageChrome}>
                No priority
              </span>
            ) : (
              <span {...page?.authorText}>{label}</span>
            )}
            <ChevronDownIcon className="max-md:hidden" />
          </span>
        ) : variant === "header" ? (
          <span
            aria-hidden="true"
            className={`inline-flex min-w-0 max-w-full items-center gap-1 text-sm leading-5 font-semibold [overflow-wrap:anywhere] ${
              priority === null ? pageQuietText : pageInkText
            }`}
            {...mark}
          >
            <PriorityBars priority={priority} />
            {/* The header says "No priority" where the issue has none (the design's 11.1
                row 4), not the field's name. */}
            {priority === null ? "No priority" : label}
          </span>
        ) : (
          <span
            aria-hidden="true"
            className={`${page === null ? badgeSelectBadge : badgeSelectPageBadge} ${badgeTone}`}
            {...mark}
          >
            {label}
          </span>
        )}
        <PrioritySource
          className={`pointer-events-none relative z-10 ml-1 min-w-0 [overflow-wrap:anywhere] [&_a]:pointer-events-auto ${variant === "badge" ? "text-xs" : "text-sm leading-5"}`}
          from={from}
        />
        <select
          aria-describedby={inheritedWords === null ? undefined : sourceId}
          aria-label={`Priority of ${issueKey}`}
          className={variant === "design" ? dsOverlaySelect : badgeSelectOverlay}
          disabled={disabled}
          onMouseDown={(event) => event.stopPropagation()}
          onPointerDown={(event) => event.stopPropagation()}
          onTouchStart={(event) => event.stopPropagation()}
          onChange={(event) => {
            const { value } = event.target;
            write.submit(value === "" ? null : (Number(value) as IssuePriority));
          }}
          value={own ?? ""}
        >
          {priorityOptions.map((option) => (
            <option key={option.label} value={option.value ?? ""}>
              {option.label}
            </option>
          ))}
        </select>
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

/** P0's mark in the design language (its Part 5, critic round 1, fault 18): Linear's
 *  exclamation square, in the colour of the words beside it. */
function UrgentSquare(): ReactNode {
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
function PriorityBars({ priority }: { priority: IssuePriority | null }): ReactNode {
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
