import { PRIORITY_SCHEDULING } from "@legion/contracts/dispatch-tools-constants";
import { type ReactNode, useId, useState } from "react";

import type { IssuePriority } from "../../api/types";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, pageLabelChip, pagePaneBg, priorityBadge } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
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
} from "./badge-select";
import { inheritedPriorityWords, type PriorityView } from "./issue-priority";
import { PrioritySource } from "./PrioritySource";
import { type IssuePriorityWrite, useIssuePriority } from "./useIssuePriority";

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
  const levelWords =
    priority === null
      ? null
      : [
          from === null
            ? null
            : inheritedPriorityWords(priority, from, page?.CONTROL_LABELS.priority_from),
          PRIORITY_SCHEDULING.trim(),
        ]
          .filter((words) => words !== null)
          .join(". ");
  return (
    <>
      <span
        aria-busy={waitsForAnswer || undefined}
        className={`${variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled || waitsForAnswer ? "opacity-50" : ""}`}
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
          triggerDescribedBy={levelWords === null ? undefined : sourceId}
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
        {levelWords === null ? null : (
          <span className="sr-only" id={sourceId}>
            {levelWords}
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
