import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import {
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { DisclosureToggle } from "../../components/DisclosureToggle";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import type { AgentStreamSubagentsFrame, CallChild } from "./conversation";
import { SubagentFacts, SubagentOpener } from "./parts/activity-rows";
import { LeftOut } from "./parts/left-out";
import { ranFor, useNow } from "./parts/subagent-state";
import { TodoList } from "./parts/todo-list";
import { pinnedPlan, pinnedSubagents, progressWords, subagentCounts } from "./plan-subagents";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

/** The pane's container query repeats this width: Tailwind reads a class only as written whole. */
export const ACTIVITY_PANE_FITS_PX = 768;

export function useDrawnAtLeast(ref: RefObject<HTMLElement | null>, px: number): boolean {
  const [wide, setWide] = useState(false);
  useLayoutEffect(() => {
    const node = ref.current;
    if (node === null) return;
    const read = () => setWide(node.getBoundingClientRect().width >= px);
    read();
    const sizes = new ResizeObserver(read);
    sizes.observe(node);
    return () => sizes.disconnect();
  }, [px, ref]);
  return wide;
}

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
  return (
    <li
      data-state={subagent.state}
      data-subagent-id={subagent.id}
      data-testid="agent-pinned-subagent"
    >
      <SubagentOpener child={subagent} onOpen={onOpen}>
        <div
          className={`flex min-w-0 flex-wrap items-center gap-x-2 text-sm ${textSecondaryOnCanvas}`}
        >
          <SubagentFacts child={subagent} />{" "}
          {ran === undefined ? null : (
            <>
              <span className={`shrink-0 text-xs tabular-nums ${textMutedOnCanvas}`}>
                {ran}
              </span>{" "}
            </>
          )}
          {tools === undefined ? null : (
            <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
              {tools} {tools === 1 ? "tool call" : "tool calls"}
            </span>
          )}
        </div>{" "}
        {subagent.activity === undefined ? null : (
          <TruncatedText
            className={`block w-full min-w-0 text-xs ${textMutedOnCanvas}`}
            title={subagent.activity}
          >
            {subagent.activity}
          </TruncatedText>
        )}
      </SubagentOpener>
    </li>
  );
}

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

export function activityCounts(
  plan: AgentStreamPlan | undefined,
  subagents: AgentStreamSubagentsFrame | undefined
): string {
  const counts: string[] = [];
  if (plan !== undefined && plan.entries.length > 0) counts.push(progressWords(plan));
  const pinned = subagents === undefined ? undefined : subagentCounts(subagents);
  if (pinned !== undefined && pinned.total > 0) counts.push(`${pinned.running} running`);
  return counts.join(" · ");
}

export function ActivityPaneToggle({
  handOff,
  onPress,
  open,
}: {
  handOff: (event: FocusEvent) => void;
  onPress: () => void;
  open: boolean;
}): ReactNode {
  const label = open ? "Close the activity pane" : "Open the activity pane";
  return (
    <Button
      {...ARM_ON_PRESS}
      aria-expanded={open}
      aria-label={label}
      data-testid="agent-activity-toggle"
      onClick={onPress}
      onFocus={handOff}
      title={label}
      variant="ghost"
    >
      {open ? "Close" : "Activity"}
    </Button>
  );
}

export function ActivityPane({
  handOff,
  onClose,
  onOpenSubagent,
  plan,
  subagents,
}: {
  handOff: (event: FocusEvent) => void;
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
    // The container query takes the pane away a render before `wide` does; for that frame the
    // pane would squeeze the transcript and carry the reader's place off.
    <aside
      aria-label="Activity"
      className={`flex min-h-0 w-xs shrink-0 flex-col border-l pl-4 @max-[768px]:hidden ${borderDefault} ${HIDDEN_WITH_KEYBOARD}`}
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
        <ActivityPaneToggle handOff={handOff} onPress={onClose} open />
      </div>
      <div
        className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto py-3"
        data-testid="agent-activity-body"
        ref={body}
      >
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
