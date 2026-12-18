import type { AgentStreamPlan, AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts";
import { type ReactNode, type RefObject, useId, useLayoutEffect, useRef, useState } from "react";

import { ChevronIcon } from "../../components/DisclosureToggle";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  disclosureButtonText,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { SUBAGENT_STATE_WORDS, subagentEnded } from "./parts/task-card";
import { SubagentTranscript } from "./parts/task-transcript";
import { PLAN_STATUS_WORDS, TodoList } from "./parts/todo-list";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

/** The live view's own width from which the pinned plan names its current entry, as Zed's bar
 *  does. Below it, as in a split view's narrowest pane, the entry's words are what a line cuts
 *  first, so the plan reads as a count, as Paseo's task pill does. */
export const PINNED_BAR_WIDE_PX = 768;

/** Whether `plan` stays pinned above the composer: while an entry is pending, in progress or
 *  blocked. Once every entry is completed or abandoned, or the list is empty, it stays only as
 *  the card in its turn. */
export function planStaysPinned(plan: AgentStreamPlan | undefined): plan is AgentStreamPlan {
  return (
    plan?.entries.some(
      (entry) =>
        entry.status === "pending" || entry.status === "in_progress" || entry.status === "blocked"
    ) === true
  );
}

/** The entry the plan works on now: the first in progress, else the first blocked, else the
 *  first pending. */
export function currentPlanEntry(plan: AgentStreamPlan): AgentStreamPlanEntry | undefined {
  return (
    plan.entries.find((entry) => entry.status === "in_progress") ??
    plan.entries.find((entry) => entry.status === "blocked") ??
    plan.entries.find((entry) => entry.status === "pending")
  );
}

/** The width the bar is drawn at, which is the live view's own: the bar spans the view. */
function useDrawnWidth(ref: RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const node = ref.current;
    if (node === null) return;
    const read = () => setWidth(node.getBoundingClientRect().width);
    read();
    const sizes = new ResizeObserver(read);
    sizes.observe(node);
    return () => sizes.disconnect();
  }, [ref]);
  return width;
}

const lineButton = `flex min-h-11 w-full min-w-0 items-center gap-2 text-left text-sm ${textPrimaryOnCanvas}`;

function PinnedPlan({ plan, wide }: { plan: AgentStreamPlan; wide: boolean }): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const current = currentPlanEntry(plan);
  const counted = plan.entries.filter((entry) => entry.status !== "abandoned");
  const done = counted.filter((entry) => entry.status === "completed").length;
  const currentWords =
    current === undefined
      ? undefined
      : current.status === "in_progress"
        ? current.content
        : `${current.content} (${PLAN_STATUS_WORDS[current.status]})`;
  const summary =
    wide && currentWords !== undefined
      ? `Current: ${currentWords} · ${counted.length - done} left`
      : `${done} of ${counted.length} done`;
  return (
    <div data-testid="agent-pinned-plan">
      <button
        aria-controls={open ? panelId : undefined}
        aria-expanded={open}
        className={lineButton}
        onClick={() => setOpen(!open)}
        type="button"
      >
        <span className={`shrink-0 text-xs font-semibold ${textSecondaryOnCanvas}`}>
          To-do list
        </span>
        <TruncatedText className="min-w-0 flex-1" title={summary}>
          {summary}
        </TruncatedText>
        <span className={`shrink-0 ${disclosureButtonText}`}>
          <ChevronIcon expanded={open} />
        </span>
      </button>
      {open ? (
        <div className="flex flex-col gap-2 pb-2" id={panelId}>
          {wide || currentWords === undefined ? null : (
            <p className={`text-sm ${textPrimaryOnCanvas}`}>Current: {currentWords}</p>
          )}
          <TodoList plan={plan} />
        </div>
      ) : null}
    </div>
  );
}

function SubagentEntry({
  loading,
  onSelect,
  subagent,
}: {
  loading: boolean;
  onSelect: (subagent: AgentStreamSubagent) => void;
  subagent: AgentStreamSubagent;
}): ReactNode {
  return (
    <button
      aria-busy={loading || undefined}
      className={lineButton}
      data-subagent-id={subagent.id}
      onClick={() => onSelect(subagent)}
      type="button"
    >
      {/* The spaces keep the entry's words apart in its text, which a flex row's gaps do not. */}
      <TruncatedText className="min-w-0 shrink" title={subagent.title}>
        {subagent.title}
      </TruncatedText>{" "}
      <span
        className={`shrink-0 text-xs ${subagent.state === "failed" ? dangerText : textMutedOnCanvas}`}
      >
        {SUBAGENT_STATE_WORDS[subagent.state]}
      </span>{" "}
      {loading ? (
        <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>Loading earlier turns…</span>
      ) : subagent.activity === undefined ? null : (
        <TruncatedText className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`}>
          {subagent.activity}
        </TruncatedText>
      )}
    </button>
  );
}

function PinnedSubagents({
  loading,
  onSelect,
  running,
}: {
  loading: string | undefined;
  onSelect: (subagent: AgentStreamSubagent) => void;
  running: readonly AgentStreamSubagent[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const [only] = running;
  if (running.length === 1 && only !== undefined) {
    return (
      <div data-testid="agent-pinned-subagents">
        <SubagentEntry loading={loading === only.id} onSelect={onSelect} subagent={only} />
      </div>
    );
  }
  return (
    <div data-testid="agent-pinned-subagents">
      <button
        aria-controls={open ? listId : undefined}
        aria-expanded={open}
        className={lineButton}
        onClick={() => setOpen(!open)}
        type="button"
      >
        <TruncatedText className="min-w-0 flex-1">{running.length} subagents running</TruncatedText>
        <span className={`shrink-0 ${disclosureButtonText}`}>
          <ChevronIcon expanded={open} />
        </span>
      </button>
      {open ? (
        <ul className="flex flex-col pb-2" id={listId}>
          {running.map((subagent) => (
            <li key={subagent.id}>
              <SubagentEntry
                loading={loading === subagent.id}
                onSelect={onSelect}
                subagent={subagent}
              />
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}

/**
 * The bar above the composer: the session's current plan while it has an entry open, and the
 * subagents still running, as Paseo's rail holds a task and a subagent together. Its form follows
 * the live view's own width (`PINNED_BAR_WIDE_PX`), not the screen's, since a split view's pane
 * can be as narrow as a phone. Selecting a subagent hands it to `onSelect`, which scrolls to its
 * task card or loads the earlier turns that hold its call (`loading` names the subagent that
 * waits on that), and `transcriptOf` names one whose call no turn of the history holds, whose own
 * rows the bar then draws. A finished subagent leaves the bar and stays as its card.
 */
export function PinnedBar({
  loading,
  onCloseTranscript,
  onSelect,
  plan,
  sessionId,
  subagents,
  transcriptOf,
}: {
  loading: string | undefined;
  onCloseTranscript: () => void;
  onSelect: (subagent: AgentStreamSubagent) => void;
  plan: AgentStreamPlan | undefined;
  sessionId: string;
  subagents: readonly AgentStreamSubagent[] | undefined;
  transcriptOf: string | undefined;
}): ReactNode {
  const bar = useRef<HTMLDivElement>(null);
  const wide = useDrawnWidth(bar) >= PINNED_BAR_WIDE_PX;
  const running = subagents?.filter((subagent) => !subagentEnded(subagent.state)) ?? [];
  const opened =
    transcriptOf === undefined
      ? undefined
      : subagents?.find((subagent) => subagent.id === transcriptOf);
  const shown = planStaysPinned(plan) || running.length > 0 || opened !== undefined;
  return (
    <div
      className={
        shown
          ? `${HIDDEN_WITH_KEYBOARD} mt-2 flex flex-col rounded-lg border px-3 ${surfaceBg} ${borderDefault}`
          : undefined
      }
      data-testid="agent-pinned-bar"
      ref={bar}
    >
      {planStaysPinned(plan) ? <PinnedPlan plan={plan} wide={wide} /> : null}
      {running.length === 0 ? null : (
        <PinnedSubagents loading={loading} onSelect={onSelect} running={running} />
      )}
      {opened === undefined ? null : (
        <div className="flex flex-col gap-1 pb-2" data-subagent-id={opened.id}>
          <div className="flex items-center gap-2">
            <p className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`}>
              No turn this session can send holds the call that started {opened.title}.
            </p>
            <button
              className={`min-h-8 shrink-0 text-xs ${textSecondaryOnCanvas}`}
              onClick={onCloseTranscript}
              type="button"
            >
              Close
            </button>
          </div>
          {opened.transcript === undefined ? (
            <p className={`text-xs ${textMutedOnCanvas}`}>
              Its session records no transcript of it.
            </p>
          ) : (
            <SubagentTranscript
              cursor={opened.transcript}
              label={`Transcript of ${opened.title}`}
              sessionId={sessionId}
            />
          )}
        </div>
      )}
    </div>
  );
}
