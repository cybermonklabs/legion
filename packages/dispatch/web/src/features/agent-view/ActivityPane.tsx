import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
import { type ReactNode, type RefObject, useId, useLayoutEffect, useRef, useState } from "react";

import { DisclosureToggle } from "../../components/DisclosureToggle";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dismissButtonText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import type { AgentStreamSubagentsFrame, CallChild } from "./conversation";
import { LeftOut } from "./parts/left-out";
import { ranFor, SubagentState, useNow } from "./parts/subagent-state";
import { TodoList } from "./parts/todo-list";
import { pinnedPlan, pinnedSubagents, progressWords, subagentCounts } from "./plan-subagents";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

/** The live view's own width from which the activity pane stands beside the transcript: below
 *  it, as in a split view's narrowest pane, the 320 px pane leaves the transcript too little room,
 *  and the two lists show as pills above the message box. */
export const ACTIVITY_PANE_FITS_PX = 768;

/** The width `ref`'s element is drawn at, as it changes. */
export function useDrawnWidth(ref: RefObject<HTMLElement | null>): number {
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

/**
 * A subagent as the pins show it, as Happy Desktop's `DelegatedAgentActivity` does: its title, its
 * kind of agent, its state, how long it ran and how many tools it called, and what it does now as
 * a second line. A press opens its own page in the view's main column; one whose runtime records
 * no transcript of it says so.
 */
function PinnedSubagentRow({
  now,
  onOpen,
  subagent,
}: {
  now: number;
  onOpen: (child: CallChild) => void;
  subagent: AgentStreamSubagent;
}): ReactNode {
  const ran = ranFor(subagent, now);
  const tools = subagent.toolCount;
  const words = (
    <>
      <span className="flex w-full min-w-0 flex-wrap items-center gap-x-2">
        <TruncatedText
          className={`min-w-0 shrink font-medium ${textPrimaryOnCanvas}`}
          title={subagent.title}
        >
          {subagent.title}
        </TruncatedText>{" "}
        {subagent.agent === undefined ? null : (
          <>
            <span className={`max-w-1/3 shrink-0 truncate text-xs ${textMutedOnCanvas}`}>
              {subagent.agent}
            </span>{" "}
          </>
        )}
        <SubagentState state={subagent.state} />{" "}
        {ran === undefined ? null : (
          <>
            <span className={`shrink-0 text-xs tabular-nums ${textMutedOnCanvas}`}>{ran}</span>{" "}
          </>
        )}
        {tools === undefined ? null : (
          <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
            {tools} {tools === 1 ? "tool call" : "tool calls"}
          </span>
        )}
      </span>{" "}
      {subagent.activity === undefined ? null : (
        <TruncatedText
          className={`block w-full min-w-0 text-xs ${textMutedOnCanvas}`}
          title={subagent.activity}
        >
          {subagent.activity}
        </TruncatedText>
      )}
    </>
  );
  const row = `flex min-h-11 w-full min-w-0 flex-col items-start justify-center gap-1 py-1 text-left text-sm ${textSecondaryOnCanvas}`;
  return (
    <li
      data-state={subagent.state}
      data-subagent-id={subagent.id}
      data-testid="agent-pinned-subagent"
    >
      {subagent.transcript === undefined ? (
        <div className={row}>
          {words} <span className={`text-xs ${textMutedOnCanvas}`}>no transcript recorded</span>
        </div>
      ) : (
        <button className={row} onClick={() => onOpen(subagent)} type="button">
          {words}
        </button>
      )}
    </li>
  );
}

/**
 * The subagents the `subagents` frame holds: those still at work first, then those that stopped,
 * open under them in a pill's list, folded under "Finished N" in the pane, as Happy Desktop folds
 * them, and how many the frame left out. While one of them runs, the list's one clock moves its
 * time each second.
 */
export function PinnedSubagents({
  foldFinished,
  frame,
  onOpen,
}: {
  foldFinished: boolean;
  frame: Pick<AgentStreamSubagentsFrame, "omitted" | "runningOmitted" | "subagents">;
  onOpen: (child: CallChild) => void;
}): ReactNode {
  const [finishedOpen, setFinishedOpen] = useState(false);
  const finishedId = useId();
  const { finished, running } = pinnedSubagents(frame.subagents);
  const now = useNow(running.some((subagent) => subagent.startedAt !== undefined));
  const finishedRows = finished.map((subagent) => (
    <PinnedSubagentRow key={subagent.id} now={now} onOpen={onOpen} subagent={subagent} />
  ));
  return (
    <div className="flex flex-col" data-testid="agent-pinned-subagents">
      <ul className="flex flex-col">
        {running.map((subagent) => (
          <PinnedSubagentRow key={subagent.id} now={now} onOpen={onOpen} subagent={subagent} />
        ))}
        {foldFinished ? null : finishedRows}
      </ul>
      {foldFinished && finished.length > 0 ? (
        <>
          <DisclosureToggle
            controls={finishedId}
            expanded={finishedOpen}
            label={`Finished ${finished.length}`}
            onToggle={() => setFinishedOpen((open) => !open)}
            testId="agent-pinned-finished-toggle"
          />
          <ul className="flex flex-col" hidden={!finishedOpen} id={finishedId}>
            {finishedRows}
          </ul>
        </>
      ) : null}
      <LeftOut count={frame.omitted} item={["subagent", "subagents"]} />
    </div>
  );
}

/** The two counts the pane's header holds: how far the to-do list is and how many subagents
 *  run, each where there is one. */
export function activityCounts(
  plan: AgentStreamPlan | undefined,
  subagents: AgentStreamSubagentsFrame | undefined
): string {
  const counts: string[] = [];
  if (plan !== undefined && plan.entries.length > 0) counts.push(progressWords(plan));
  if (subagents !== undefined && subagentCounts(subagents).total > 0) {
    counts.push(`${subagentCounts(subagents).running} running`);
  }
  return counts.join(" · ");
}

/** The pane's own close control's mark: a panel with its side bar. */
function PaneIcon(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="h-4 w-4"
      fill="none"
      stroke="currentColor"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <rect height="11" rx="2" width="12" x="2" y="2.5" />
      <path d="M10 2.5v11" />
    </svg>
  );
}

/** The control that opens and closes the activity pane, in the pane's header and in the view's
 *  header while the pane is closed. */
export function ActivityPaneToggle({
  onPress,
  open,
}: {
  onPress: () => void;
  open: boolean;
}): ReactNode {
  const label = open ? "Close the activity pane" : "Open the activity pane";
  return (
    <button
      aria-expanded={open}
      aria-label={label}
      className={`flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg ${dismissButtonText}`}
      data-testid="agent-activity-toggle"
      onClick={onPress}
      title={label}
      type="button"
    >
      <PaneIcon />
    </button>
  );
}

/**
 * The activity pane, Happy Desktop's, at the right of the transcript: the session's to-do list,
 * in progress first and done last, and its subagents, running first and those that finished
 * folded under "Finished N", under a header that holds both counts and does not scroll. It shows
 * what the `plan` and `subagents` frames hold, which their publisher prunes when the session's
 * next turn starts; with both empty it says there is neither.
 */
export function ActivityPane({
  onClose,
  onOpenSubagent,
  plan,
  subagents,
}: {
  onClose: () => void;
  onOpenSubagent: (child: CallChild) => void;
  plan: AgentStreamPlan | undefined;
  subagents: AgentStreamSubagentsFrame | undefined;
}): ReactNode {
  const body = useRef<HTMLDivElement>(null);
  useNamedScrollers(body, { name: "Activity", selfOnly: true });
  const planShown = plan !== undefined && plan.entries.length > 0 ? plan : undefined;
  const subagentsShown =
    subagents !== undefined && subagentCounts(subagents).total > 0 ? subagents : undefined;
  return (
    <aside
      aria-label="Activity"
      className={`flex min-h-0 w-80 shrink-0 flex-col border-l pl-4 ${borderDefault} ${HIDDEN_WITH_KEYBOARD}`}
      data-testid="agent-activity-pane"
    >
      <div
        className={`flex shrink-0 items-center gap-2 border-b ${borderDefault}`}
        data-testid="agent-activity-header"
      >
        <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>Activity</h2>
        <span className={`min-w-0 flex-1 truncate text-xs ${textMutedOnCanvas}`}>
          {activityCounts(plan, subagents)}
        </span>
        <ActivityPaneToggle onPress={onClose} open />
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto py-3" ref={body}>
        {planShown === undefined ? null : (
          <section aria-label="To-do" data-testid="agent-activity-todo">
            <TodoList plan={pinnedPlan(planShown)} progress={false} title="To-do" />
          </section>
        )}
        {subagentsShown === undefined ? null : (
          <section
            aria-label="Subagents"
            className="flex flex-col gap-1"
            data-testid="agent-activity-subagents"
          >
            <h3 className={`text-sm font-medium ${textPrimaryOnCanvas}`}>Subagents</h3>
            <PinnedSubagents foldFinished frame={subagentsShown} onOpen={onOpenSubagent} />
          </section>
        )}
        {planShown === undefined && subagentsShown === undefined ? (
          <p className={`text-sm ${textMutedOnCanvas}`} data-testid="agent-activity-empty">
            No to-do list and no subagents.
          </p>
        ) : null}
      </div>
    </aside>
  );
}
