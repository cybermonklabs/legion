import type {
  AgentStreamPlanEntry,
  AgentStreamPlanFrame,
  AgentStreamPlanStatus,
  AgentStreamSubagent,
  AgentStreamSubagentState,
  AgentStreamSubagentsFrame,
} from "@legion/contracts";
import { Status, type StatusValue } from "@legion/design/forms";
import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useContext, useEffect, useId, useState } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { occurrenceKeys } from "../../lib/occurrence-keys";
import { inlineWarningText, surfaceMutedHoverBg, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { openEntriesFirst, ranWords, splitSubagents } from "./activity";
import { SubagentOpener, sendsTranscripts } from "./subagent-opener";

export interface StateLook {
  readonly mark: StatusValue;
  readonly tone?: string;
  readonly word: string;
}

export const PLAN_LOOKS: Readonly<Record<AgentStreamPlanStatus, StateLook>> = {
  abandoned: { mark: { domain: "check", state: "retracted" }, word: "Dropped" },
  blocked: {
    mark: { domain: "approval", state: "pending" },
    tone: inlineWarningText,
    word: "Blocked",
  },
  completed: { mark: { domain: "issue", state: "done" }, word: "Done" },
  in_progress: { mark: { domain: "issue", state: "in_progress" }, word: "In progress" },
  pending: { mark: { domain: "issue", state: "todo" }, word: "Pending" },
};

export const SUBAGENT_LOOKS: Readonly<Record<AgentStreamSubagentState, StateLook>> = {
  completed: { mark: { domain: "issue", state: "done" }, word: "done" },
  failed: { mark: { domain: "check", state: "failed" }, tone: dangerText, word: "failed" },
  pending: { mark: { domain: "issue", state: "todo" }, word: "pending" },
  running: { mark: { domain: "agent", state: "running" }, word: "running" },
  incomplete: { mark: { domain: "check", state: "retracted" }, word: "incomplete" },
};

export function StateMark({ mark }: { mark: StatusValue }): ReactNode {
  return (
    <span aria-hidden="true" className="flex h-5 shrink-0 items-center">
      <Status value={mark} />
    </span>
  );
}

function LeftOut({ count, item }: { count: number | undefined; item: string }): ReactNode {
  return count === undefined || count === 0 ? null : (
    <p className={`text-xs ${textMutedOnCanvas}`}>
      {count} more {count === 1 ? item : `${item}s`} not shown
    </p>
  );
}

function TodoRow({ entry }: { entry: AgentStreamPlanEntry }): ReactNode {
  const look = PLAN_LOOKS[entry.status];
  const closed = entry.status === "completed" || entry.status === "abandoned";
  const words = closed
    ? `line-through ${textMutedOnCanvas}`
    : `${entry.status === "in_progress" ? "font-semibold" : ""} ${textPrimaryOnCanvas}`;
  return (
    <li className="flex items-start gap-2" data-status={entry.status} data-testid="agent-todo">
      <StateMark mark={look.mark} />
      <div className="min-w-0 flex-1 text-sm break-words">
        <span className={words}>{entry.content}</span>
        {entry.blocker === undefined ? null : (
          <p className={`text-xs ${textMutedOnCanvas}`}>{entry.blocker}</p>
        )}
      </div>
      <span className={`flex h-5 shrink-0 items-center text-xs ${look.tone ?? textMutedOnCanvas}`}>
        {look.word}
      </span>
    </li>
  );
}

interface PhaseRun {
  readonly entries: AgentStreamPlanEntry[];
  readonly phase: string | undefined;
}

function phaseRuns(entries: readonly AgentStreamPlanEntry[]): readonly PhaseRun[] {
  const runs: PhaseRun[] = [];
  for (const entry of entries) {
    const last = runs.at(-1);
    if (last !== undefined && last.phase === entry.phase) last.entries.push(entry);
    else runs.push({ entries: [entry], phase: entry.phase });
  }
  return runs;
}

function TodoRows({ entries }: { entries: readonly AgentStreamPlanEntry[] }): ReactNode {
  const keys = occurrenceKeys(entries, (entry) => entry.content);
  return (
    <ul className="flex flex-col gap-2">
      {entries.map((entry, index) => (
        <TodoRow entry={entry} key={keys[index]} />
      ))}
    </ul>
  );
}

export function TodoList({ plan }: { plan: AgentStreamPlanFrame }): ReactNode {
  const headings = useId();
  const runs = phaseRuns(openEntriesFirst(plan.entries));
  const keys = occurrenceKeys(runs, (run) => run.phase ?? "");
  return (
    <div className="flex flex-col gap-2" data-testid="agent-todo-list">
      {runs.map(({ entries, phase }, index) =>
        phase === undefined ? (
          <TodoRows entries={entries} key={keys[index]} />
        ) : (
          // biome-ignore lint/a11y/useSemanticElements: a phase holds to-dos, not form fields, and a fieldset's legend would leave the column whose gap spaces it.
          <div
            aria-labelledby={`${headings}-${index}`}
            className="flex flex-col gap-2"
            key={keys[index]}
            role="group"
          >
            <p
              className={`text-xs font-medium ${textMutedOnCanvas}`}
              data-testid="agent-todo-phase"
              id={`${headings}-${index}`}
            >
              {phase}
            </p>
            <TodoRows entries={entries} />
          </div>
        )
      )}
      <LeftOut count={plan.omitted} item="to-do" />
    </div>
  );
}

const CLOCK_MS = 1_000;

export function useNow(ticking: boolean): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const clock = window.setInterval(() => setNow(Date.now()), CLOCK_MS);
    return () => window.clearInterval(clock);
  }, [ticking]);
  return now;
}

function SubagentRow({
  now,
  sends,
  subagent,
}: {
  now: number;
  sends: boolean;
  subagent: AgentStreamSubagent;
}): ReactNode {
  const opener = useContext(SubagentOpener);
  const open = sends ? opener : null;
  const { activity, agent, state, title, toolCount, transcriptCursor } = subagent;
  const look = SUBAGENT_LOOKS[state];
  const facts = [
    ranWords(subagent, now),
    toolCount === undefined
      ? undefined
      : `${toolCount} ${toolCount === 1 ? "tool call" : "tool calls"}`,
    agent,
  ].filter((fact) => fact !== undefined);
  const body = (
    <>
      <StateMark mark={look.mark} />
      <div className="flex min-w-0 flex-1 flex-col">
        <TruncatedText className={`text-sm ${textPrimaryOnCanvas}`} title={title}>
          {title}
        </TruncatedText>
        <span className={`text-xs ${textMutedOnCanvas}`}>
          <span className={look.tone}>{look.word}</span>
          {facts.map((fact) => ` · ${fact}`)}
        </span>
        {activity === undefined ? null : (
          <TruncatedText className={`font-mono text-xs ${textSecondaryOnCanvas}`} title={activity}>
            {activity}
          </TruncatedText>
        )}
        {open !== null && transcriptCursor === undefined ? (
          <span className={`text-xs ${textMutedOnCanvas}`}>No transcript is recorded</span>
        ) : null}
      </div>
    </>
  );
  return (
    <li className="flex items-start gap-2" data-state={state} data-testid="agent-subagent">
      {open === null || transcriptCursor === undefined ? (
        body
      ) : (
        // biome-ignore lint/plugin/native-control: the design's buttons take only a string child, so none can draw this subagent's mark and two lines as one control
        <button
          className={`-m-1 flex min-w-0 flex-1 items-start gap-2 rounded-md p-1 text-left focus-visible:outline-none focus-visible:ring-2 ${focusVisibleRing} ${surfaceMutedHoverBg}`}
          onClick={(event) => open(subagent, event.currentTarget)}
          type="button"
        >
          {body}
        </button>
      )}
    </li>
  );
}

export function SubagentList({
  finishedShown = false,
  frame,
}: {
  finishedShown?: boolean;
  frame: AgentStreamSubagentsFrame;
}): ReactNode {
  const [finishedOpen, setFinishedOpen] = useState(finishedShown);
  const finishedId = useId();
  const { finished, unfinished } = splitSubagents(frame.subagents);
  const sends = sendsTranscripts(frame);
  const now = useNow(unfinished.some(({ startedAt }) => startedAt !== undefined));
  return (
    <div className="flex flex-col gap-2" data-testid="agent-subagent-list">
      {unfinished.length === 0 ? null : (
        <ul className="flex flex-col gap-2">
          {unfinished.map((subagent) => (
            <SubagentRow key={subagent.id} now={now} sends={sends} subagent={subagent} />
          ))}
        </ul>
      )}
      {finished.length === 0 ? null : (
        <div>
          <DisclosureButton
            aria-controls={finishedId}
            data-testid="agent-subagents-finished"
            onClick={() => setFinishedOpen((open) => !open)}
            open={finishedOpen}
          >
            {`Finished ${finished.length}`}
          </DisclosureButton>
          <ul className="flex flex-col gap-2" hidden={!finishedOpen} id={finishedId}>
            {finished.map((subagent) => (
              <SubagentRow key={subagent.id} now={now} sends={sends} subagent={subagent} />
            ))}
          </ul>
        </div>
      )}
      <LeftOut count={frame.omitted} item="subagent" />
    </div>
  );
}
