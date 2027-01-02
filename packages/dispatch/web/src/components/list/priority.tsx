import type { IssuePriority } from "@legion/contracts";
import { PRIORITY_SCHEDULING } from "@legion/contracts/dispatch-tools-constants";
import { PriorityBars, PriorityMark } from "@legion/design/forms";
import { Icon } from "@legion/design/ui";
import { DeferredTooltip } from "@legion/design/ui/deferred-tooltip";
import { type HTMLAttributes, type ReactNode, useId } from "react";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectHeaderWrapper,
  badgeSelectPageBadge,
  badgeSelectPageWrapper,
  badgeSelectWrapper,
} from "../../features/issue/badge-select";
import { inheritedPriorityWords, type PriorityView } from "../../features/issue/issue-priority";
import { type IssuePriorityWrite, useIssuePriority } from "../../features/issue/useIssuePriority";
import { ReferenceLink } from "../../features/refs/ReferenceLink";
import { buildDispatchReference } from "../../features/refs/routes";
import { pageLabelChip, pagePaneBg, priorityBadge } from "../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { type ListMarks, type MenuControl, MultiSelect, useMenuOpen } from "../MultiSelect";
import { QueryError } from "../QueryError";
import { type PageWords, usePageWords } from "../tooltips";

const UNSET = "";

const PRIORITY_OPTIONS: readonly string[] = [UNSET, "0", "1", "2", "3"];

const PRIORITY_TRIGGER_ATTRIBUTE = "data-issue-priority";
const PRIORITY_MARKS: ListMarks = { trigger: { [PRIORITY_TRIGGER_ATTRIBUTE]: "" } };
export const PRIORITY_TRIGGER_SELECTOR = `[${PRIORITY_TRIGGER_ATTRIBUTE}]`;

type PrioritySourcePlace = "row" | "hover";

export function PriorityControl({
  disabled,
  issueKey,
  priority,
  source,
  ...menu
}: MenuControl & {
  disabled?: boolean;
  issueKey: string;
  priority: PriorityView;
  source?: PrioritySourcePlace;
}): ReactNode {
  const write = useIssuePriority(issueKey, priority);
  return (
    <PriorityEditor
      disabled={disabled}
      issueKey={issueKey}
      source={source}
      write={write}
      {...menu}
    />
  );
}

export function usePriorityPick(
  issueKey: string,
  write: IssuePriorityWrite,
  disabled: boolean,
  menu: MenuControl = {}
) {
  const page = usePageWords();
  const [open, setOpen] = useMenuOpen(menu, disabled);
  const describedBy = useId();
  const { from, level, own } = write.shown;
  const waits = write.pending && own === null;
  const value = own === null ? UNSET : String(own);
  const sourceWords =
    level === null || from === null
      ? undefined
      : inheritedPriorityWords(level, from, page?.CONTROL_LABELS.priority_from);
  const words =
    level === null
      ? undefined
      : [sourceWords, PRIORITY_SCHEDULING.trim()].filter((part) => part !== undefined).join(". ");
  return {
    description: words === undefined ? undefined : { id: describedBy, words },
    dimmed: waits && !disabled,
    list: {
      ariaDisabled: disabled,
      emptyMessage: "No priority matches that.",
      label: `Priority of ${issueKey}`,
      marks: PRIORITY_MARKS,
      menuKeys: true,
      mode: "single",
      onOpenChange: setOpen,
      onPick: (picked: string) => {
        if (disabled || picked === value) return;
        write.submit(picked === UNSET ? null : (Number(picked) as IssuePriority));
      },
      open,
      optionLabel: (option: string) => (option === UNSET ? "Unset" : `P${option}`),
      optionShortcut: (option: string) => (option === UNSET ? undefined : option),
      options: PRIORITY_OPTIONS,
      restoreFocusTo: menu.restoreFocusTo,
      searchLabel: "Search priorities",
      triggerDescribedBy: words === undefined ? undefined : describedBy,
      value,
    },
    refusal: write.failed
      ? (write.error ?? `Could not update the priority of ${issueKey}.`)
      : undefined,
    sourceWords,
    waits,
  } as const;
}

export function PriorityEditor({
  disabled = false,
  issueKey,
  source = "row",
  variant = "badge",
  write,
  ...menu
}: MenuControl & {
  disabled?: boolean;
  issueKey: string;
  source?: PrioritySourcePlace;
  variant?: "badge" | "design" | "header";
  write: IssuePriorityWrite;
}): ReactNode {
  const page = usePageWords();
  const { description, dimmed, list, refusal, sourceWords, waits } = usePriorityPick(
    issueKey,
    write,
    disabled,
    menu
  );
  const { from, level: priority } = write.shown;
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
  return (
    <>
      <span
        aria-busy={waits || undefined}
        className={`${variant === "design" ? "inline-flex min-w-0 shrink-0 items-center" : variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${dimmed ? "opacity-60" : ""}`}
        data-list-part="priority"
        data-list-form={variant === "badge" ? "control" : variant}
        data-priority-control={variant === "design" ? (priority ?? "none") : undefined}
        title={source === "hover" ? sourceWords : undefined}
        {...badgeReachHandlers()}
      >
        <MultiSelect {...list} triggerLook={variant === "design" ? "head" : "bare"}>
          {variant === "design" ? (
            <DesignPriorityFace label={label} page={page} priority={priority} />
          ) : variant === "header" ? (
            <span
              className={`inline-flex min-w-0 max-w-full items-center gap-1 text-sm font-semibold [overflow-wrap:anywhere] ${
                priority === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              <PriorityBars level={priority} palette="page" />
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
        {description === undefined ? null : (
          <span className="sr-only" id={description.id}>
            {description.words}
          </span>
        )}
      </span>
      {refusal === undefined ? null : (
        <QueryError message={refusal} onRetry={write.retry} retrying={write.pending} />
      )}
    </>
  );
}

function DesignPriorityFace({
  label,
  page,
  priority,
}: {
  label: string;
  page: PageWords | null;
  priority: IssuePriority | null;
}): ReactNode {
  return (
    <span
      className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${priority === null ? pageMutedText : pageInkText}`}
    >
      <PriorityMark level={priority} />
      {priority === null ? (
        <span {...page?.pageChrome}>No priority</span>
      ) : (
        <span {...page?.authorText}>{label}</span>
      )}
      <Icon name="chevron-down" />
    </span>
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
