import type { IssueProgress, ProgressCount } from "@legion/contracts";
import type { ReactNode } from "react";
import { pillClassName } from "../../components/Pill";
import { progressBarFill, surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";

function countWords(count: ProgressCount, noun: "tasks" | "children"): string {
  const share = `${count.done}/${count.total}`;
  if (noun === "tasks") return `checklist ${share}`;
  return `${share} ${count.total === 1 ? "child" : "children"}`;
}

function countTitle(count: ProgressCount, noun: "tasks" | "children"): string {
  const one = count.total === 1;
  const what =
    noun === "tasks"
      ? `checklist item${one ? "" : "s"} in the spec (- [ ] and - [x], nested lists included) ${one ? "is" : "are"} checked`
      : `child issue${one ? "" : "s"} ${one ? "is" : "are"} done`;
  return `${count.done} of ${count.total} ${what}.`;
}

export function ProgressChips({
  progress,
  bar = false,
}: {
  progress?: IssueProgress;
  bar?: boolean;
}): ReactNode {
  if (progress === undefined) {
    return null;
  }
  const counts: { noun: "tasks" | "children"; count: ProgressCount }[] = [];
  if (progress.tasks !== null) counts.push({ noun: "tasks", count: progress.tasks });
  if (progress.children !== null) counts.push({ noun: "children", count: progress.children });
  if (counts.length === 0) {
    return null;
  }
  return (
    <>
      {counts.map(({ noun, count }) =>
        bar ? (
          <span
            className={`inline-flex shrink-0 items-center gap-2 text-xs ${textSecondaryOnSurface}`}
            data-testid={`issue-progress-${noun}`}
            key={noun}
            title={countTitle(count, noun)}
          >
            <span
              aria-hidden="true"
              className={`h-1.5 w-16 overflow-hidden rounded-full ${surfaceMutedStrongBg}`}
            >
              <span
                className={`block h-full rounded-full ${progressBarFill}`}
                style={{ width: `${count.total === 0 ? 0 : (100 * count.done) / count.total}%` }}
              />
            </span>
            <span className="whitespace-nowrap">{countWords(count, noun)}</span>
          </span>
        ) : (
          <span
            className={pillClassName("label")}
            data-testid={`issue-progress-${noun}`}
            key={noun}
            title={countTitle(count, noun)}
          >
            {countWords(count, noun)}
          </span>
        )
      )}
    </>
  );
}
