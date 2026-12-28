import { DeferredTooltip } from "@legion/design/ui/deferred-tooltip";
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
import { ChevronDownIcon, dsGhostTrigger, dsGhostTriggerFace } from "../design-controls";
import { type ListMarks, MultiSelect } from "../MultiSelect";
import { QueryError } from "../QueryError";
import { type PageWords, usePageWords } from "../tooltips";

const UNSET = "";

const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

export type PriorityUrgentMark = "square" | "bars";

export function PriorityControl({
  chevron = true,
  compact = false,
  disabled,
  issueKey,
  priority,
  urgentMark,
  variant,
}: {
  chevron?: boolean;
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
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

export function PriorityEditor({
  chevron = true,
  compact = false,
  disabled = false,
  issueKey,
  urgentMark = "square",
  variant = "badge",
  write,
}: {
  chevron?: boolean;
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
  const value = own === null ? UNSET : String(own);
  const tone = priorityBadge[priority ?? 3];
  const badgeTone =
    page === null
      ? priority === null
        ? textMutedOnSurface
        : `${tone.bg} ${tone.text}`
      : priority === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const label =
    priority === null
      ? variant === "badge" && page === null
        ? "No priority"
        : (page?.PROPERTY_LABELS.priority ?? "Priority")
      : `P${priority}`;
  const mark = priority === null ? page?.pageChrome : page?.authorText;
  const sourceId = useId();
  const inheritedWords =
    from === null || priority === null
      ? null
      : inheritedPriorityWords(priority, from, page?.CONTROL_LABELS.priority_from);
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
              ? dsGhostTrigger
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
              // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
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
          className={`ml-1 min-w-0 [overflow-wrap:anywhere] ${variant === "badge" ? "text-xs" : "text-sm"}`}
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
        <span className={compact ? "max-md:hidden" : undefined} {...page?.pageChrome}>
          No priority
        </span>
      ) : (
        <span {...page?.authorText}>{label}</span>
      )}
      {chevron ? <ChevronDownIcon className={compact ? "max-md:hidden" : undefined} /> : null}
    </span>
  );
}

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

export function PriorityBars({
  compactRow = false,
  priority,
}: {
  compactRow?: boolean;
  priority: IssuePriority | null;
}): ReactNode {
  const filled = priority === null ? 0 : 3 - priority;
  const active = compactRow ? "fill-current" : "fill-page-ink";
  const inactive = compactRow ? "fill-border-strong" : "fill-page-hair";
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
      {[
        { height: 5, x: 1, y: 8 },
        { height: 8, x: 5.5, y: 5 },
        { height: 11, x: 10, y: 2 },
      ].map((bar, index) => (
        <rect
          className={index < filled ? active : inactive}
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

function PrioritySource({
  className = "",
  from,
}: {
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

function CompactPriorityTag({ from, level }: { from: string | null; level: IssuePriority }) {
  const name = from === null ? undefined : `P${level} · from ${from}`;
  const face = (
    <span
      aria-label={name}
      className="inline-flex min-w-0 items-center gap-1 text-text-muted"
      data-design-focus={name === undefined ? undefined : ""}
      data-list-part="priority"
      data-list-form="compact"
      role={name === undefined ? undefined : "img"}
      tabIndex={name === undefined ? undefined : 0}
    >
      <PriorityBars compactRow priority={level} />
      <span className="shrink-0 whitespace-nowrap">P{level}</span>
    </span>
  );
  return (
    <span className="inline-flex min-w-0 max-w-full items-center gap-1 text-xs tabular-nums">
      {name === undefined ? face : <DeferredTooltip label={name}>{face}</DeferredTooltip>}
    </span>
  );
}

export function PriorityTag({
  compactRow = false,
  priority,
  tooltip = false,
}: {
  compactRow?: boolean;
  priority: PriorityView;
  tooltip?: boolean;
}): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  if (compactRow) return <CompactPriorityTag from={from} level={level} />;
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  const opensTooltip = tooltip && words !== undefined;
  const tag = (
    <span
      className={`inline-flex h-5 shrink-0 items-center rounded-md px-1 text-xs font-semibold whitespace-nowrap ${priorityBadge[level].bg} ${priorityBadge[level].text}`}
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
  return opensTooltip ? <DeferredTooltip label={words}>{tag}</DeferredTooltip> : tag;
}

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
    : "inline-flex h-5 shrink-0 items-center rounded-md px-1 text-xs font-semibold whitespace-nowrap";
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
