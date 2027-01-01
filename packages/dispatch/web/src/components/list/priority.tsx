import type { IssuePriority } from "@legion/contracts";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { PRIORITY_SCHEDULING } from "@legion/contracts/dispatch-tools-constants";
import { DeferredTooltip } from "@legion/design/ui/deferred-tooltip";
import { type HTMLAttributes, type ReactNode, useContext, useId } from "react";
import { createPortal } from "react-dom";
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
import { KeptWriteNotice } from "../../features/writes/KeptWriteNotice";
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
import { type ListMarks, type MenuControl, MultiSelect, useMenuOpen } from "../MultiSelect";
import { QueryError } from "../QueryError";
import { RefusalHost } from "../refusal-host";
import { type PageWords, usePageWords } from "../tooltips";

const UNSET = "";

const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

export type PriorityUrgentMark = "square" | "bars";

export type PrioritySourcePlace = "row" | "hover";

export function PriorityControl({
  chevron = true,
  compact = false,
  disabled,
  issueKey,
  priority,
  source,
  urgentMark,
  variant,
  ...menu
}: MenuControl & {
  chevron?: boolean;
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
  source?: PrioritySourcePlace;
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
      source={source}
      urgentMark={urgentMark}
      variant={variant}
      write={write}
      {...menu}
    />
  );
}

export function PriorityEditor({
  chevron = true,
  compact = false,
  disabled = false,
  issueKey,
  source = "row",
  urgentMark = "square",
  variant = "badge",
  write,
  ...menu
}: MenuControl & {
  chevron?: boolean;
  compact?: boolean;
  disabled?: boolean;
  issueKey: string;
  source?: PrioritySourcePlace;
  urgentMark?: PriorityUrgentMark;
  variant?: "badge" | "design" | "header";
  write: IssuePriorityWrite;
}): ReactNode {
  const page = usePageWords();
  const errorTarget = useContext(RefusalHost);
  const [open, setOpen] = useMenuOpen(menu, disabled);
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
        ? DISPATCH_NAMES.no_priority_level
        : DISPATCH_NAMES.priority_level
      : `P${priority}`;
  const mark = priority === null ? page?.pageChrome : page?.authorText;
  const sourceId = useId();
  const sourceWords =
    priority === null || from === null
      ? undefined
      : inheritedPriorityWords(priority, from, page?.CONTROL_LABELS.priority_from);
  const levelWords =
    priority === null
      ? null
      : [sourceWords, PRIORITY_SCHEDULING.trim()].filter((words) => words !== undefined).join(". ");
  const message = write.error ?? `Could not update the priority level of ${issueKey}.`;
  const refusal = !write.failed ? null : errorTarget === null || write.discard === undefined ? (
    <QueryError message={message} onRetry={write.retry} retrying={write.pending} />
  ) : (
    <KeptWriteNotice
      alert
      compact
      message={message}
      onDiscard={write.discard}
      onRetry={write.retry}
      retrying={write.pending}
    />
  );
  return (
    <>
      <span
        aria-busy={waitsForAnswer || undefined}
        className={`${variant === "design" ? "inline-flex min-w-0 max-w-full shrink-0 items-center" : variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled || waitsForAnswer ? "opacity-50" : ""}`}
        data-list-part="priority"
        data-list-form={variant === "badge" ? "control" : variant}
        data-priority-control={variant === "design" ? (priority ?? "none") : undefined}
        title={source === "hover" ? sourceWords : undefined}
        {...badgeReachHandlers()}
      >
        <MultiSelect
          ariaDisabled={disabled}
          chevron={false}
          emptyMessage="No priority level matches that."
          menuKeys
          label={`${DISPATCH_NAMES.priority_level} of ${issueKey}`}
          marks={PRIORITY_MARKS}
          mode="single"
          onOpenChange={setOpen}
          onPick={(picked) => {
            if (disabled || picked === value) return;
            write.submit(picked === UNSET ? null : (Number(picked) as IssuePriority));
          }}
          open={open}
          optionLabel={(option) => (option === UNSET ? "Unset" : `P${option}`)}
          optionShortcut={(option) => (option === UNSET ? undefined : option)}
          options={PRIORITY_OPTIONS}
          restoreFocusTo={menu.restoreFocusTo}
          searchLabel="Search priority levels"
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
          triggerDescribedBy={levelWords === null ? undefined : sourceId}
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
              className={`inline-flex min-w-0 max-w-full items-center gap-1 text-sm font-semibold [overflow-wrap:anywhere] ${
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
        {source === "hover" ? null : (
          <PrioritySource
            className={`ml-1 min-w-0 [overflow-wrap:anywhere] ${variant === "badge" ? "text-xs" : "text-sm"}`}
            from={from}
          />
        )}
        {levelWords === null ? null : (
          <span className="sr-only" id={sourceId}>
            {levelWords}
          </span>
        )}
      </span>
      {errorTarget === null || refusal === null ? refusal : createPortal(refusal, errorTarget)}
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
      className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold ${priority === null ? `text-left ${pageMutedText}` : `whitespace-nowrap ${pageInkText}`}`}
    >
      {priority === 0 && urgentMark === "square" ? (
        <UrgentSquare />
      ) : priority === null && compact ? (
        <span
          aria-label={DISPATCH_NAMES.no_priority_level}
          className="inline-flex shrink-0"
          role="img"
        >
          <PriorityBars priority={null} />
        </span>
      ) : (
        <PriorityBars priority={priority} />
      )}
      {priority === null ? (
        compact ? null : (
          <span {...page?.pageChrome}>{DISPATCH_NAMES.no_priority_level}</span>
        )
      ) : (
        <span {...page?.authorText}>{label}</span>
      )}
      {chevron ? (
        <ChevronDownIcon className={compact ? "-mr-1 max-md:hidden ask-tight:hidden" : undefined} />
      ) : null}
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
      data-priority-source=""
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
