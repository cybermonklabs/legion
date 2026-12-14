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
import { laneLabel } from "../../features/project/board-model";
import { ReferenceLink } from "../../features/refs/ReferenceLink";
import { buildDispatchReference } from "../../features/refs/routes";
import { badgeLow, pageLabelChip, pagePaneBg, priorityBadge } from "../../theme/classes";
import { pageInkText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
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

/**
 * The priority editor for a surface that owns no write of its own - a list row, a board card,
 * an Inbox row - where this control is the only thing that writes that issue's priority.
 * `priority` is the issue's as the surface reads it (`issuePriority`).
 */
export function PriorityControl({
  disabled,
  issueKey,
  priority,
}: {
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
}): ReactNode {
  const write = useIssuePriority(issueKey, priority);
  return <PriorityEditor disabled={disabled} issueKey={issueKey} write={write} />;
}

/**
 * The single priority editor: shows the issue's priority as the `P0`–`P3` badge (a muted
 * "Priority" tag when unset), and the badge is the trigger of the shared list's single pick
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
 */
export function PriorityEditor({
  disabled = false,
  issueKey,
  variant = "badge",
  write,
}: {
  disabled?: boolean;
  issueKey: string;
  variant?: "badge" | "header";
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
        className={`${variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled || waitsForAnswer ? "opacity-50" : ""}`}
        data-list-part="priority"
        data-list-form={variant === "header" ? "header" : "control"}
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
            variant === "header"
              ? badgeSelectHeaderTrigger
              : page === null
                ? badgeSelectTrigger
                : badgeSelectPageTrigger
          }
          triggerDescribedBy={inheritedWords === null ? undefined : sourceId}
          value={value}
        >
          {variant === "header" ? (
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
          className={`ml-1 min-w-0 [overflow-wrap:anywhere] ${variant === "header" ? "text-sm leading-5" : "text-xs"}`}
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

/** The prototype's priority shape: three rising bars, as many filled as the priority is urgent
 *  - three for P0, none for P3 or none set. `P1` beside it says the same in words. */
function PriorityBars({ priority }: { priority: IssuePriority | null }): ReactNode {
  const filled = priority === null ? 0 : 3 - priority;
  return (
    <svg aria-hidden="true" className="size-3.5 shrink-0" viewBox="0 0 14 14">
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
export function PriorityTag({ priority }: { priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const tone = priorityBadge[level];
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  return (
    <span
      className={`${badgeSelectBadge} shrink-0 whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-priority={`P${level}`}
      data-list-part="priority"
      data-list-form="tag"
      {...(words === undefined ? {} : { "aria-label": words, role: "img", title: words })}
    >
      P{level}
    </span>
  );
}

/** A reference preview's read-only priority: its enclosing link owns every press. */
export function PriorityBadge({ priority }: { priority: PriorityView }): ReactNode {
  if (priority.level === null) return null;
  const tone = priorityBadge[priority.level];
  return (
    <span
      className="inline-flex flex-wrap items-baseline"
      data-list-part="priority"
      data-list-form="badge"
    >
      <span className={`${badgeSelectBadge} shrink-0 ${tone.bg} ${tone.text}`}>
        P{priority.level}
      </span>
      {priority.from === null ? null : (
        <span className={`ml-1 text-xs ${textMutedOnSurface}`}>{` · from ${priority.from}`}</span>
      )}
    </span>
  );
}

/**
 * A priority in the one form the issue page draws it (design v3, rule 6), wherever the
 * command bar shows one - a plan row's value now and its new value, a new issue's line, a table's
 * cell: the priority the issue works at (`issuePriority`), P0 to P3 as the page's tinted badge,
 * the badge the page's priority menu draws (`PriorityEditor`), and no priority in the page's
 * words, "No priority". An inherited priority names the issue it comes from after the badge, as
 * that menu does: "P0 · from ACME-1" (`PrioritySource`).
 */
export function PriorityValue({ priority }: { readonly priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  if (level === null) return laneLabel(null);
  const tone = priorityBadge[level];
  const badge = (
    <span className={`${badgeSelectBadge} ${tone.bg} ${tone.text}`}>{laneLabel(level)}</span>
  );
  if (from === null) return badge;
  return (
    <span className="inline-flex flex-wrap items-baseline">
      {badge}
      <PrioritySource className="ml-1 text-xs" from={from} />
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
