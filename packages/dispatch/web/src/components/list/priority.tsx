import { Tooltip } from "@legion/design/ui";
import { type HTMLAttributes, type ReactNode, useId, useState } from "react";

import type { IssuePriority } from "../../api/types";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectHeaderTrigger,
  badgeSelectHeaderWrapper,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTrigger,
  badgeSelectWrapper,
} from "../../features/issue/badge-select";
import { inheritedPriorityWords, type PriorityView } from "../../features/issue/issue-priority";
import { type IssuePriorityWrite, useIssuePriority } from "../../features/issue/useIssuePriority";
import { ReferenceLink } from "../../features/refs/ReferenceLink";
import { buildDispatchReference } from "../../features/refs/routes";
import { dsStrokePaper, pageLabelChip, pagePaneBg, priorityBadge } from "../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import {
  ChevronDownIcon,
  dsGhostTrigger,
  dsGhostTriggerFace,
  dsPageGhostTrigger,
} from "../design-controls";
import { type ListMarks, MultiSelect } from "../MultiSelect";
import { QueryError } from "../QueryError";
import { type PageWords, usePageWords } from "../tooltips";

/** The option that stands for no priority: a pick of it unsets the issue's priority. */
const UNSET = "";

/** The options in the order the list offers them: Unset, then P0 to P3 by their digits. */
const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
/** The priority list's trigger, which the Board's `p` and the issue page's `p`, `0`-`3` and
 *  Escape find it by: the shared list hands out no element of its own. */
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

/** P0's mark in the `design` control: the exclamation square (`square`), or the three bars the
 *  `header` variant draws (`bars`). The page that owns the control names it, so a card's head
 *  and the header of its page say P0 one way. */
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
  /** Whether the `design` control draws its chevron (`PriorityEditor`). */
  chevron?: boolean;
  /** Whether the `design` control stands in a head of one line below 768 px
   *  (`PriorityEditor`). */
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
 * The single priority editor: shows the issue's priority as the `P0`–`P3` badge ("No priority"
 * in the muted grey, on no fill, when unset), and the badge is the trigger of the shared list's single pick
 * (`MultiSelect`) of Unset and P0–P3, whose text box narrows them as the reader types. It is the
 * same list on desktop and iPhone. The trigger fills the wrapper's tap target, 44 px (32 px from
 * `md`), while the badge keeps its size, and the wrapper draws the keyboard focus ring. The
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
 *
 * `variant="design"` is the control in the design language: a ghost control of the one control
 * height (`dsGhostTrigger`), P1 to P3 as the bars and P0 as the owning page's mark
 * (`urgentMark`), then the level, or "No priority" in the muted grey, and the chevron.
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
  /** Whether the `design` control draws the chevron that says it opens a list: a settled ask's
   *  head draws none, since it asks nothing more there. */
  chevron?: boolean;
  /** Whether the `design` control hides its unset priority's words and its chevron below 768 px,
   *  in a head of one 36 px line that has no room for them. */
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  urgentMark?: PriorityUrgentMark;
  variant?: "badge" | "design" | "header";
  write: IssuePriorityWrite;
}): ReactNode {
  const page = usePageWords();
  const [open, setOpen] = useState(false);
  const { from, level: priority, own } = write.shown;
  const waitsForAnswer = write.pending && own === null;
  // The list picks the issue's own priority, so for an inherited one it marks Unset.
  const value = own === null ? UNSET : String(own);
  // Every level is grey (`priorityBadge`): how urgent a priority is reads by its word.
  const tone = priorityBadge[priority ?? 3];
  // Inside `NoTooltips` the badge is the new issue page's label chip, and the word Priority its
  // quiet words on the same ground, as the header variant says it in the quiet grey: each colour
  // there is one of that page's. The prototype's `.prio` draws how urgent a priority is by its
  // bars and its word, never by a colour, so P0 and P3 wear the same chip.
  // An unset priority outside it says "No priority" in the muted grey on no fill, so only a level
  // wears the grey tag and no row reads its absence as a value.
  const badgeTone =
    page === null
      ? priority === null
        ? textMutedOnSurface
        : `${tone.bg} ${tone.text}`
      : priority === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  // The header variant says the word Priority in the quiet grey while it has none (below).
  const label =
    priority === null
      ? variant === "badge" && page === null
        ? "No priority"
        : (page?.PROPERTY_LABELS.priority ?? "Priority")
      : `P${priority}`;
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
        data-list-part="priority"
        data-list-form={variant === "badge" ? "control" : variant}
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
              ? page === null
                ? dsGhostTrigger
                : dsPageGhostTrigger
              : variant === "header"
                ? badgeSelectHeaderTrigger
                : page === null
                  ? badgeSelectTrigger
                  : badgeSelectPageTrigger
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
              className={`inline-flex min-w-0 max-w-full items-center gap-[5px] text-sm leading-5 font-semibold [overflow-wrap:anywhere] ${
                priority === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              <PriorityBars priority={priority} />
              {label}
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

/** What the design variant's trigger draws: P0's mark as the owning page names it
 *  (`urgentMark`) and P1 to P3 the bars, the level or "No priority", and the chevron where the
 *  control still asks (`chevron`). A compact head leaves out the unset label and chevron when
 *  either the viewport or the head itself is narrow. */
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
  return (
    <span
      className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${priority === null ? pageMutedText : pageInkText}`}
    >
      {priority === 0 && urgentMark === "square" ? (
        <UrgentSquare />
      ) : (
        <PriorityBars priority={priority} />
      )}
      {priority === null ? (
        <span
          className={compact ? "max-md:hidden @max-[26rem]/askhead:hidden" : undefined}
          {...page?.pageChrome}
        >
          No priority
        </span>
      ) : (
        <span {...page?.authorText}>{label}</span>
      )}
      {chevron ? (
        <ChevronDownIcon
          className={compact ? "max-md:hidden @max-[26rem]/askhead:hidden" : undefined}
        />
      ) : null}
    </span>
  );
}

/** P0's mark in the design language: the exclamation square, in the colour of the words beside
 *  it. */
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

/**
 * Where an inherited priority comes from, drawn after the level: " · from ACME-1", the key a link
 * to that issue with the preview every reference shows, so "P0 · from ACME-1" reads whole. It
 * draws nothing where the priority is the issue's own or there is none (`PriorityView.from`).
 * Inside `NoTooltips` the words are the page's (`CONTROL_LABELS.priority_from`) in its quiet
 * grey, and the key is the author's text in the page's ink, as the components line draws the
 * issue its set is inherited from.
 */
function PrioritySource({
  className = "",
  from,
}: {
  /** Classes of the line beside the level, for a host that lays it out. */
  className?: string;
  from: string | null;
}): ReactNode {
  const page = usePageWords();
  if (from === null) return null;
  const reference = buildDispatchReference({ key: from, kind: "issue" });
  return (
    <span
      className={`${className} ${page === null ? textMutedOnSurface : pageQuietText}`}
      {...page?.pageChrome}
    >
      {" · "}
      {page?.CONTROL_LABELS.priority_from ?? "from"}{" "}
      {page === null ? (
        <ReferenceLink reference={reference} />
      ) : (
        <span {...page.authorText}>
          <ReferenceLink
            className={`dispatch-inline-link underline ${pageInkText} [overflow-wrap:anywhere]`}
            reference={reference}
          />
        </span>
      )}
    </span>
  );
}

/** The owning issue's priority, with inherited provenance in its name and tooltip. */
export function PriorityTag({
  priority,
  tooltip = false,
}: {
  priority: PriorityView;
  tooltip?: boolean;
}): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  const opensTooltip = tooltip && words !== undefined;
  const tag = (
    <span
      className={`inline-flex shrink-0 items-center rounded-sm px-1 text-xs leading-5 font-semibold whitespace-nowrap ${priorityBadge[level].bg} ${priorityBadge[level].text}`}
      data-design-focus={opensTooltip ? "" : undefined}
      data-inbox-priority={`P${level}`}
      data-list-part="priority"
      data-list-form="tag"
      {...(words === undefined ? {} : { "aria-label": words, role: "img", title: words })}
      tabIndex={opensTooltip ? 0 : undefined}
    >
      P{level}
    </span>
  );
  return opensTooltip ? <Tooltip label={words}>{tag}</Tooltip> : tag;
}

/** A read-only priority badge. A host that is not itself a link can link to the source issue. */
export function PriorityBadge({
  linkedSource = false,
  priority,
}: {
  linkedSource?: boolean;
  priority: PriorityView;
}): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const tone = priorityBadge[level];
  const singleBadge = linkedSource && from === null;
  const face = linkedSource
    ? badgeSelectBadge
    : "inline-flex shrink-0 items-center rounded-sm px-1 text-xs leading-5 font-semibold whitespace-nowrap";
  const badge = (
    <span
      className={`${face} ${tone.bg} ${tone.text}`}
      data-list-part={singleBadge ? "priority" : undefined}
      data-list-form={singleBadge ? "badge" : undefined}
    >
      P{level}
    </span>
  );
  if (singleBadge) return badge;
  return (
    <span
      className="inline-flex flex-wrap items-baseline"
      data-list-part="priority"
      data-list-form="badge"
    >
      {badge}
      {from === null ? null : linkedSource ? (
        <PrioritySource className="ml-1 text-xs" from={from} />
      ) : (
        <span className={`ml-1 text-xs ${textMutedOnSurface}`}>{` · from ${from}`}</span>
      )}
    </span>
  );
}

/** The Details row's plain priority level and its linked provenance. */
export function PriorityDetails({
  priority,
  words,
}: {
  priority: PriorityView;
  words: Pick<PageWords, "authorText">;
}): ReactNode {
  if (priority.level === null) return null;
  return (
    <>
      <span
        className="font-semibold"
        data-list-part="priority"
        data-list-form="details"
        {...words.authorText}
      >
        P{priority.level}
      </span>
      <PrioritySource from={priority.from} />
    </>
  );
}

/** One priority level as plain words, keeping the host's attributes. */
export function PriorityWord({
  level,
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & { level: number }): ReactNode {
  return (
    <span {...attributes} data-list-part="priority" data-list-form="word">
      P{level}
    </span>
  );
}
