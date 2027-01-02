import type { ProgressCount } from "@legion/contracts";
import type { IssueProgressV2 } from "@legion/contracts/dispatch-api-v2";
import type { ReactNode } from "react";
import { pillClassName } from "../../components/Pill";
import { progressBarFill, surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";

type ProgressNoun = "tasks" | "children" | "claim-steps";

function countNoun(total: number, noun: ProgressNoun): string {
  if (noun === "claim-steps") return total === 1 ? "claim step" : "claim steps";
  if (total === 1) return noun === "tasks" ? "task" : "child";
  return noun;
}

function countTitle(count: ProgressCount, noun: ProgressNoun): string {
  if (noun === "claim-steps") {
    return `${count.done} of ${count.total} ${countNoun(count.total, noun)} ${count.total === 1 ? "is" : "are"} done.`;
  }
  const one = count.total === 1;
  const what =
    noun === "tasks"
      ? `task-list item${one ? "" : "s"} in the spec (- [ ] and - [x], nested lists included) ${one ? "is" : "are"} checked`
      : `child issue${one ? "" : "s"} ${one ? "is" : "are"} done`;
  return `${count.done} of ${count.total} ${what}.`;
}

export function ProgressChips({
  progress,
  bar = false,
}: {
  progress?: IssueProgressV2;
  bar?: boolean;
}): ReactNode {
  if (progress === undefined) {
    return null;
  }
  const counts: { noun: ProgressNoun; count: ProgressCount }[] = [];
  if (progress.tasks !== null) counts.push({ noun: "tasks", count: progress.tasks });
  if (progress.children !== null) counts.push({ noun: "children", count: progress.children });
  if (progress.claim_steps != null)
    counts.push({ noun: "claim-steps", count: progress.claim_steps });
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
            <span className="whitespace-nowrap">{`${count.done}/${count.total} ${countNoun(count.total, noun)}`}</span>
          </span>
        ) : (
          <span
            className={pillClassName("label")}
            data-testid={`issue-progress-${noun}`}
            key={noun}
            title={countTitle(count, noun)}
          >
            {`${count.done}/${count.total} ${countNoun(count.total, noun)}`}
          </span>
        )
      )}
    </>
  );
}
