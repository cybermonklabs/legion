/*
 * The task-card element, copied from assistant-ui's `task-card.tsx` and the `TaskCard` of its
 * `task-card.aui.tsx` at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/task-card.tsx
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/task-card.aui.tsx
 * It draws one `AgentStreamSubagent`, read from its runtime's lifecycle records rather than from
 * a nested tool call: its title, its agent, its state in words, how long it ran, what it does
 * now while it runs, its last calls (the summary Happy shows of a child) and its own to-do list;
 * its final words fold behind the shared fold control, and its own rows, where its runtime
 * records them, open behind another (`AgentReads.Transcript`), read a page at a time in place of
 * the element's nested messages. A task a call asked for while no child of it is known draws with
 * no state of its own and no child's id. The element's actions, its approval branch
 * (`capabilities.answerToolCall`), its group of cards and its state icons, which Dispatch does
 * not draw, are dropped; its classes are Dispatch's theme tokens.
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

import { type AgentStreamSubagent, agentStreamSubagentEnded } from "@legion/contracts";
import { type ReactNode, useContext, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { SUBAGENT_STATE_WORDS } from "../plan-subagents";
import { AgentReadsContext } from "./agent-reads";
import { formatDuration } from "./duration";
import { KindIcon } from "./kind-icon";
import { TOOL_STATUS_WORDS } from "./status-words";
import { TodoList } from "./todo-list";

/** What a card draws: a known child, or a task a call asked for, which no child id names and no
 *  state of a child's describes. */
export type TaskCardSubject = Pick<AgentStreamSubagent, "title"> &
  Partial<Omit<AgentStreamSubagent, "title">>;

export function TaskCard({ subagent }: { subagent: TaskCardSubject }): ReactNode {
  const { activity, agent, endedAt, outcome, plan, recentCalls, startedAt, state, title } =
    subagent;
  const [open, setOpen] = useState(false);
  const outcomeId = useId();
  const reads = useContext(AgentReadsContext);
  const [rowsShown, setRowsShown] = useState(false);
  const rowsId = useId();
  const ended = state !== undefined && agentStreamSubagentEnded(state);
  const ran = startedAt !== undefined && endedAt !== undefined ? endedAt - startedAt : undefined;
  return (
    <div
      className={`flex w-full min-w-0 flex-col gap-1 rounded-md border px-3 py-2 ${card} ${borderDefault}`}
      data-slot="task-card"
      data-state={state}
      data-subagent-id={subagent.id}
      data-testid="agent-task-card"
    >
      <div className={`flex items-center gap-2 text-sm ${textPrimaryOnCanvas}`}>
        <span className="min-w-0 flex-1 truncate" title={title}>
          {title}
        </span>{" "}
        {agent === undefined ? null : (
          <>
            <span className={`max-w-1/3 shrink-0 truncate text-xs ${textMutedOnCanvas}`}>
              {agent}
            </span>{" "}
          </>
        )}
        {state === undefined ? null : (
          <span
            className={`shrink-0 text-xs ${state === "failed" ? dangerText : textMutedOnCanvas}`}
          >
            {SUBAGENT_STATE_WORDS[state]}
          </span>
        )}
        {ran === undefined ? null : (
          <>
            {" "}
            <span className={`shrink-0 text-xs tabular-nums ${textMutedOnCanvas}`}>
              {formatDuration(ran)}
            </span>
          </>
        )}
      </div>{" "}
      {ended || activity === undefined ? null : (
        <>
          <p className={`truncate text-xs ${textMutedOnCanvas}`}>{activity}</p>{" "}
        </>
      )}
      {recentCalls === undefined || recentCalls.length === 0 ? null : (
        <ul className="flex flex-col gap-1">
          {recentCalls.map((call, index) => (
            <li
              className={`flex items-center gap-2 text-xs ${textMutedOnCanvas}`}
              // biome-ignore lint/suspicious/noArrayIndexKey: a child's last calls carry no call id (`AgentStreamSubagentCall`), and may repeat one another's title.
              key={index}
            >
              <KindIcon kind={call.kind} />
              <TruncatedText className="min-w-0 flex-1">
                {call.title ?? call.toolName}
              </TruncatedText>
              {call.status === undefined ? null : (
                <>
                  {" "}
                  <span className="shrink-0">{TOOL_STATUS_WORDS[call.status]}</span>
                </>
              )}{" "}
            </li>
          ))}
        </ul>
      )}
      {plan === undefined || plan.entries.length === 0 ? null : (
        <TodoList plan={plan} title="Its to-do list" />
      )}
      {outcome === undefined ? null : (
        <>
          <DisclosureToggle
            controls={open ? outcomeId : undefined}
            expanded={open}
            label={open ? "Hide its final words" : "Show its final words"}
            onToggle={() => setOpen((shown) => !shown)}
            textClassName={textSecondaryOnSurface}
          />
          {open ? (
            <p className="text-xs break-words whitespace-pre-wrap" id={outcomeId}>
              {outcome}
            </p>
          ) : null}
        </>
      )}
      {reads === null || subagent.transcript === undefined ? null : (
        <>
          <DisclosureToggle
            controls={rowsShown ? rowsId : undefined}
            expanded={rowsShown}
            label={rowsShown ? "Hide its transcript" : "Show its transcript"}
            onToggle={() => setRowsShown((shown) => !shown)}
            testId="agent-task-transcript-toggle"
            textClassName={textSecondaryOnSurface}
          />
          {rowsShown ? (
            <div id={rowsId}>
              <reads.Transcript
                cursor={subagent.transcript}
                label={`Transcript of ${title}`}
                sessionId={reads.sessionId}
                subagents={reads.subagents}
              />
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}
