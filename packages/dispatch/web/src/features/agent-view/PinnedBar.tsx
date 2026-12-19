import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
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
import { LeftOut } from "./parts/left-out";
import { PLAN_STATUS_WORDS } from "./parts/status-words";
import { SubagentTranscript } from "./parts/task-transcript";
import { TodoList } from "./parts/todo-list";
import {
  currentPlanEntry,
  planProgress,
  planStaysPinned,
  runningLeftOut,
  runningSubagents,
  SUBAGENT_STATE_WORDS,
} from "./plan-subagents";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

/** The live view's own width from which the pinned plan names its current entry, as Zed's bar
 *  does. Below it, as in a split view's narrowest pane, the entry's words are what a line cuts
 *  first, so the plan reads as a count, as Paseo's task pill does. */
export const PINNED_BAR_WIDE_PX = 768;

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
  const { counted, done } = planProgress(plan);
  const currentWords =
    current === undefined
      ? undefined
      : current.status === "in_progress"
        ? current.content
        : `${current.content} (${PLAN_STATUS_WORDS[current.status]})`;
  const summary =
    wide && currentWords !== undefined
      ? `Current: ${currentWords} · ${counted - done} left`
      : `${done} of ${counted} done`;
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
  leftOut,
  loading,
  onSelect,
  running,
}: {
  leftOut: number;
  loading: string | undefined;
  onSelect: (subagent: AgentStreamSubagent) => void;
  running: readonly AgentStreamSubagent[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const [only] = running;
  if (running.length === 1 && only !== undefined && leftOut === 0) {
    return (
      <div data-testid="agent-pinned-subagents">
        <SubagentEntry loading={loading === only.id} onSelect={onSelect} subagent={only} />
      </div>
    );
  }
  // Those the list left out run too, though it names none of them.
  const count = running.length + leftOut;
  return (
    <div data-testid="agent-pinned-subagents">
      <button
        aria-controls={open ? listId : undefined}
        aria-expanded={open}
        className={lineButton}
        onClick={() => setOpen(!open)}
        type="button"
      >
        <TruncatedText className="min-w-0 flex-1">
          {count} {count === 1 ? "subagent" : "subagents"} running
        </TruncatedText>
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
          <LeftOut as="li" className="py-2" count={leftOut} item={["subagent", "subagents"]} />
        </ul>
      ) : null}
    </div>
  );
}

/**
 * The bar above the composer: the session's current plan while it has an entry open, and the
 * subagents still running, as Paseo's rail holds a task and a subagent together, with how many
 * running ones the session's list left out (`runningLeftOut`), which keep the subagents in the bar
 * after every child the list holds has ended. Its form follows the live view's own width
 * (`PINNED_BAR_WIDE_PX`), not the screen's, since a split view's pane can be as narrow as a phone.
 * Selecting a subagent hands it to `onSelect`, which scrolls to its task card or loads the earlier
 * turns that hold its call (`loading` names the subagent that waits on that), and `transcriptOf`
 * names one whose call no turn of the history holds, whose own rows the bar then draws. A finished
 * subagent leaves the bar and stays as its card.
 */
export function PinnedBar({
  loading,
  onCloseTranscript,
  onSelect,
  plan,
  sessionId,
  subagents,
  subagentsOmitted,
  subagentsRunningOmitted,
  transcriptOf,
}: {
  loading: string | undefined;
  onCloseTranscript: () => void;
  onSelect: (subagent: AgentStreamSubagent) => void;
  plan: AgentStreamPlan | undefined;
  sessionId: string;
  subagents: readonly AgentStreamSubagent[] | undefined;
  /** The children the session's `subagents` frame left out. */
  subagentsOmitted?: number | undefined;
  /** Of those, the ones with no recorded end, where the frame counts them. */
  subagentsRunningOmitted?: number | undefined;
  transcriptOf: string | undefined;
}): ReactNode {
  const bar = useRef<HTMLDivElement>(null);
  const wide = useDrawnWidth(bar) >= PINNED_BAR_WIDE_PX;
  const running = runningSubagents(subagents);
  const leftOut = runningLeftOut(subagents ?? [], subagentsOmitted, subagentsRunningOmitted);
  const opened =
    transcriptOf === undefined
      ? undefined
      : subagents?.find((subagent) => subagent.id === transcriptOf);
  const shown = planStaysPinned(plan) || running.length + leftOut > 0 || opened !== undefined;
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
      {running.length + leftOut === 0 ? null : (
        <PinnedSubagents
          leftOut={leftOut}
          loading={loading}
          onSelect={onSelect}
          running={running}
        />
      )}
      {opened === undefined ? null : (
        <div className="flex flex-col gap-1 pb-2" data-subagent-id={opened.id}>
          <div className="flex items-center gap-2">
            <p className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`}>
              No turn this session can send holds the call that started {opened.title}.
            </p>
            <button
              className={`h-7 shrink-0 text-xs ${textSecondaryOnCanvas}`}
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
