import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type ReactNode, type RefObject, useCallback, useRef, useState } from "react";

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
  withEndedOf,
} from "./activity";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

function planPillWords(plan: NonNullable<Activity["plan"]>): string {
  const current = currentEntry(plan);
  return current === undefined ? planWords(plan) : `${planWords(plan)} · ${current.content}`;
}

interface PillState<Frame> {
  readonly leaves: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly onOpenChangeComplete: (open: boolean) => void;
  readonly open: boolean;
  readonly shown: Frame | undefined;
}

function useHeldFrame<Frame>(
  frame: Frame | undefined,
  paneShown: boolean,
  keep: (open: Frame, next: Frame) => Frame = (_open, next) => next
): PillState<Frame> {
  const [list, setList] = useState<"closed" | "closing" | "open">("closed");
  const [seen, setSeen] = useState({ frame, held: frame });
  const holds = list !== "closed";
  let held = holds ? seen.held : frame;
  if (holds && frame !== undefined && frame !== seen.frame) {
    held = held === undefined ? frame : keep(held, frame);
  }
  if (frame !== seen.frame || held !== seen.held) setSeen({ frame, held });
  return {
    leaves: paneShown || frame === undefined,
    onOpenChange: useCallback((open) => setList(open ? "open" : "closing"), []),
    onOpenChangeComplete: useCallback((open) => {
      if (!open) setList((now) => (now === "closing" ? "closed" : now));
    }, []),
    open: list === "open",
    shown: holds || !paneShown ? held : undefined,
  };
}

function ActivityPill<Frame>({
  children,
  name,
  returnTo,
  state: { leaves, onOpenChange, onOpenChangeComplete, open },
  words,
}: {
  children: ReactNode;
  name: string;
  returnTo: RefObject<HTMLElement | null>;
  state: PillState<Frame>;
  words: string;
}): ReactNode {
  const popup = useRef<HTMLDivElement>(null);
  useCloseOnNavigation(
    open,
    useCallback(() => onOpenChange(false), [onOpenChange])
  );
  return (
    <Popover
      onOpenChange={onOpenChange}
      onOpenChangeComplete={onOpenChangeComplete}
      open={open}
      restoreFocusTo={() => (leaves ? returnTo.current : undefined)}
    >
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
  const place = useRef<HTMLDivElement>(null);
  const todo = useHeldFrame(hasPlan(plan) ? plan : undefined, paneShown);
  const helpers = useHeldFrame(
    hasSubagents(subagents) ? subagents : undefined,
    paneShown,
    withEndedOf
  );
  const drawn = todo.shown !== undefined || helpers.shown !== undefined;
  return (
    <div
      className={
        drawn ? `mt-2 flex min-w-0 flex-wrap items-center gap-2 ${HIDDEN_WITH_KEYBOARD}` : ""
      }
      data-testid={drawn ? "agent-activity-pills" : undefined}
      ref={place}
      tabIndex={-1}
    >
      {todo.shown === undefined ? null : (
        <ActivityPill name="To-do" returnTo={place} state={todo} words={planPillWords(todo.shown)}>
          <TodoList plan={todo.shown} />
        </ActivityPill>
      )}
      {helpers.shown === undefined ? null : (
        <ActivityPill
          name="Subagents"
          returnTo={place}
          state={helpers}
          words={subagentsWords(helpers.shown)}
        >
          <SubagentList finishedShown frame={helpers.shown} />
        </ActivityPill>
      )}
    </div>
  );
}
