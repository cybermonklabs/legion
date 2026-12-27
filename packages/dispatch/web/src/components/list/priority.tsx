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
import { badgeLow, pageLabelChip, pagePaneBg, priorityBadge } from "../../theme/classes";
import { pageInkText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { type ListMarks, MultiSelect } from "../MultiSelect";
import { QueryError } from "../QueryError";
import { type PageWords, usePageWords } from "../tooltips";

const UNSET = "";

const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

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
  const value = own === null ? UNSET : String(own);
  const tone = priority === null ? badgeLow : priorityBadge[priority];
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : priority === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const label = priority === null ? (page?.PROPERTY_LABELS.priority ?? "Priority") : `P${priority}`;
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
          // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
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

function PriorityBars({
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
    <svg
      aria-hidden="true"
      className={compactRow ? "size-4 shrink-0" : "size-3.5 shrink-0"}
      viewBox="0 0 14 14"
    >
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
      {name === undefined ? face : <Tooltip label={name}>{face}</Tooltip>}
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
  const tone = priorityBadge[level];
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  const opensTooltip = tooltip && words !== undefined;
  const tag = (
    <span
      className={`${badgeSelectBadge} shrink-0 whitespace-nowrap ${tone.bg} ${tone.text}`}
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
  const badge = (
    <span
      className={`${badgeSelectBadge} ${linkedSource ? "" : "shrink-0 "}${tone.bg} ${tone.text}`}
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
