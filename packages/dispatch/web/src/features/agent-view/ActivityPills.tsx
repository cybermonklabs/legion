import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type ReactNode, useCallback, useRef, useState } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { useCloseOnNavigation } from "../shell/useDialog";
import { SubagentList, TodoList } from "./ActivityLists";
import {
  type Activity,
  currentEntry,
  hasPlan,
  hasSubagents,
  planWords,
  subagentsWords,
} from "./activity";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

function planPillWords(plan: NonNullable<Activity["plan"]>): string {
  const current = currentEntry(plan);
  return current === undefined ? planWords(plan) : `${planWords(plan)} · ${current.content}`;
}

function useHeldFrame<Frame>(frame: Frame | undefined, paneShown: boolean) {
  const [open, onOpenChange] = useState(false);
  const [last, setLast] = useState(frame);
  if (frame !== undefined && frame !== last) setLast(frame);
  const closed = paneShown ? undefined : frame;
  return { onOpenChange, open, shown: open ? (frame ?? last) : closed };
}

function ActivityPill({
  children,
  name,
  onOpenChange,
  open,
  words,
}: {
  children: ReactNode;
  name: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  words: string;
}): ReactNode {
  const popup = useRef<HTMLDivElement>(null);
  useCloseOnNavigation(
    open,
    useCallback(() => onOpenChange(false), [onOpenChange])
  );
  return (
    <Popover onOpenChange={onOpenChange} open={open}>
      <PopoverTrigger className="max-w-full min-w-0">
        <TruncatedText title={words}>{words}</TruncatedText>
      </PopoverTrigger>
      <PopoverPopup
        align="start"
        aria-label={name}
        className="w-80 p-3 font-normal"
        initialFocus={popup}
        ref={popup}
        side="top"
      >
        {children}
      </PopoverPopup>
    </Popover>
  );
}

export function ActivityPills({
  paneShown,
  plan,
  subagents,
}: Activity & { paneShown: boolean }): ReactNode {
  const todo = useHeldFrame(hasPlan(plan) ? plan : undefined, paneShown);
  const helpers = useHeldFrame(hasSubagents(subagents) ? subagents : undefined, paneShown);
  if (todo.shown === undefined && helpers.shown === undefined) return null;
  return (
    <div
      className={`mt-2 flex min-w-0 flex-wrap items-center gap-2 ${HIDDEN_WITH_KEYBOARD}`}
      data-testid="agent-activity-pills"
    >
      {todo.shown === undefined ? null : (
        <ActivityPill
          name="To-do"
          onOpenChange={todo.onOpenChange}
          open={todo.open}
          words={planPillWords(todo.shown)}
        >
          <TodoList plan={todo.shown} />
        </ActivityPill>
      )}
      {helpers.shown === undefined ? null : (
        <ActivityPill
          name="Subagents"
          onOpenChange={helpers.onOpenChange}
          open={helpers.open}
          words={subagentsWords(helpers.shown)}
        >
          <SubagentList finishedShown frame={helpers.shown} />
        </ActivityPill>
      )}
    </div>
  );
}
