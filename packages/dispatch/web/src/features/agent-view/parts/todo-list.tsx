/*
 * The todo-list element, copied from assistant-ui's `todo-list.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/todo-list.tsx
 * It draws an `AgentStreamPlan`: its statuses are ACP's and Oh My Pi's (`AgentStreamPlanStatus`)
 * in place of the element's own, each said in words beside its mark rather than for a screen
 * reader alone, a blocked entry shows its blocker's words, entries of a phase are listed under
 * it, and the entries a publisher left out are counted. Its fold of long lists and its entrance
 * animation, which Dispatch does not draw, are dropped; its marks are inline SVG and its classes
 * Dispatch's theme tokens.
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import type {
  AgentStreamPlan,
  AgentStreamPlanEntry,
  AgentStreamPlanStatus,
} from "@legion/contracts";
import type { ReactNode } from "react";

import { inlineWarningText, textMutedOnCanvas } from "../../../theme/classes";
import { textPrimaryOnCanvas } from "../../../theme/shell-classes";
import { planProgress } from "../plan-subagents";

/** An entry's status as the list says it. */
export const PLAN_STATUS_WORDS: Readonly<Record<AgentStreamPlanStatus, string>> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "completed",
  in_progress: "in progress",
  pending: "pending",
};

const MARKS: Readonly<Record<AgentStreamPlanStatus, ReactNode>> = {
  abandoned: <path d="M5 8h6" />,
  blocked: <path d="M5.5 5.5l5 5M10.5 5.5l-5 5" />,
  completed: <path d="M5 8.5l2 2 4-4.5" />,
  in_progress: <path d="M8 4.5a3.5 3.5 0 0 1 0 7z" fill="currentColor" />,
  pending: null,
};

function StatusMark({ status }: { status: AgentStreamPlanStatus }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`h-5 w-4 shrink-0 ${status === "blocked" ? inlineWarningText : textMutedOnCanvas}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <rect height="11" rx="2.5" width="11" x="2.5" y="2.5" />
      {MARKS[status]}
    </svg>
  );
}

function TodoItem({ entry }: { entry: AgentStreamPlanEntry }): ReactNode {
  const closed = entry.status === "completed" || entry.status === "abandoned";
  return (
    <li className="flex items-start gap-2 text-sm" data-status={entry.status}>
      <StatusMark status={entry.status} />
      <div className="min-w-0 flex-1 break-words">
        <span className={closed ? `line-through ${textMutedOnCanvas}` : textPrimaryOnCanvas}>
          {entry.content}
        </span>{" "}
        <span
          className={`text-xs whitespace-nowrap ${entry.status === "blocked" ? inlineWarningText : textMutedOnCanvas}`}
        >
          {PLAN_STATUS_WORDS[entry.status]}
        </span>{" "}
        {entry.status === "blocked" && entry.blocker !== undefined ? (
          <p className={`text-xs ${textMutedOnCanvas}`}>{entry.blocker}</p>
        ) : null}
        {entry.status === "in_progress" &&
        entry.activeForm !== undefined &&
        entry.activeForm !== entry.content ? (
          <p className={`text-xs ${textMutedOnCanvas}`}>{entry.activeForm}</p>
        ) : null}
      </div>
    </li>
  );
}

type PhaseRun =
  | { readonly entry: AgentStreamPlanEntry }
  | { readonly phase: string; readonly entries: AgentStreamPlanEntry[] };

/** Runs of entries in the list's order: those of one phase together under it, and an entry with
 *  no phase on its own. */
function phaseRuns(entries: readonly AgentStreamPlanEntry[]): PhaseRun[] {
  const runs: PhaseRun[] = [];
  for (const entry of entries) {
    const last = runs.at(-1);
    if (entry.phase === undefined) runs.push({ entry });
    else if (last !== undefined && "phase" in last && last.phase === entry.phase) {
      last.entries.push(entry);
    } else runs.push({ entries: [entry], phase: entry.phase });
  }
  return runs;
}

/** A to-do list whole: under `title`, where it has one, how many of its counted entries are done
 *  (an abandoned one is not counted), and each entry with its status in words, under its phase
 *  where it has one. */
export function TodoList({ plan, title }: { plan: AgentStreamPlan; title?: string }): ReactNode {
  const { counted, done } = planProgress(plan);
  return (
    <div className="flex w-full flex-col gap-2" data-slot="todo-list" data-testid="agent-todo-list">
      <div className="flex items-start justify-between gap-3">
        {title === undefined ? null : (
          <span className={`text-sm font-medium ${textPrimaryOnCanvas}`}>{title}</span>
        )}
        <span className={`shrink-0 text-xs tabular-nums ${textMutedOnCanvas}`}>
          {done} of {counted} done
        </span>
      </div>
      <ul className="flex flex-col gap-1">
        {phaseRuns(plan.entries).map((run, index) =>
          // An entry is keyed by the id its runtime keeps for it (Claude Code's task id); Oh My
          // Pi and Codex keep none, and send the whole list each time, so their entries and runs
          // are keyed by their place in it.
          "entry" in run ? (
            <TodoItem entry={run.entry} key={run.entry.id ?? index} />
          ) : (
            <li className="flex flex-col gap-1" key={run.entries[0]?.id ?? index}>
              <span className={`text-xs font-medium ${textMutedOnCanvas}`}>{run.phase}</span>
              <ul className="flex flex-col gap-1">
                {run.entries.map((entry, at) => (
                  <TodoItem entry={entry} key={entry.id ?? at} />
                ))}
              </ul>
            </li>
          )
        )}
      </ul>
      {plan.omitted === undefined ? null : (
        <p className={`text-xs ${textMutedOnCanvas}`}>
          {plan.omitted} more {plan.omitted === 1 ? "entry" : "entries"} left out
        </p>
      )}
    </div>
  );
}
