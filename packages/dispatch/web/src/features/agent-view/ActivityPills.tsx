import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
import {
  Button,
  Dialog,
  DialogPopup,
  DialogTrigger,
  Popover,
  PopoverPopup,
  PopoverTrigger,
} from "@legion/design/ui";
import { createContext, type ReactNode, type RefObject, useContext, useRef, useState } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { PinnedSubagents } from "./ActivityPane";
import type { AgentStreamSubagentsFrame, CallChild } from "./conversation";
import { TodoList } from "./parts/todo-list";
import {
  currentPlanEntry,
  pinnedPlan,
  progressWords,
  subagentCounts,
  subagentsWords,
} from "./plan-subagents";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

const POPOVER = "flex w-xs flex-col gap-2 font-normal";

/** The live view's root, which the pills' sheet stands in: it covers the foot of its own view and
 *  no column or pane beside it. */
export const PillSheetContainer = createContext<RefObject<HTMLElement | null> | undefined>(
  undefined
);

function ActivityPill({
  children,
  listName,
  onOpenChange,
  open,
  testId,
  wide,
  words,
}: {
  children: ReactNode;
  listName: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  testId: string;
  wide: boolean;
  words: string;
}): ReactNode {
  if (wide) {
    return (
      <span className="flex min-w-0" data-testid={testId}>
        <Popover onOpenChange={onOpenChange} open={open}>
          <PopoverTrigger className="max-w-full">
            <TruncatedText title={words}>{words}</TruncatedText>
          </PopoverTrigger>
          <PopoverPopup align="start" aria-label={listName} className={POPOVER} side="top">
            {children}
          </PopoverPopup>
        </Popover>
      </span>
    );
  }
  return (
    <SheetPill
      listName={listName}
      onOpenChange={onOpenChange}
      open={open}
      testId={testId}
      words={words}
    >
      {children}
    </SheetPill>
  );
}

function SheetPill({
  children,
  listName,
  onOpenChange,
  open,
  testId,
  words,
}: {
  children: ReactNode;
  listName: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  testId: string;
  words: string;
}): ReactNode {
  const closeButton = useRef<HTMLButtonElement>(null);
  const container = useContext(PillSheetContainer);
  const close = () => onOpenChange(false);
  return (
    <span className="flex min-w-0" data-testid={testId}>
      <Dialog modal={false} onOpenChange={onOpenChange} open={open}>
        <DialogTrigger>{words}</DialogTrigger>
        <DialogPopup
          aria-label={listName}
          container={container}
          className="flex flex-col gap-2"
          data-testid="agent-activity-sheet"
          initialFocus={closeButton}
          placement="bottom"
        >
          <div className="flex shrink-0 items-center gap-2">
            <h2 className={`min-w-0 flex-1 text-sm font-semibold ${textPrimaryOnCanvas}`}>
              {listName}
            </h2>
            <Button
              aria-label={`Close ${listName}`}
              onClick={close}
              ref={closeButton}
              variant="ghost"
            >
              ×
            </Button>
          </div>
          <div className="min-h-0 overflow-y-auto">{children}</div>
        </DialogPopup>
      </Dialog>
    </span>
  );
}

function useKeptPlan(
  plan: AgentStreamPlan | undefined,
  open: boolean
): AgentStreamPlan | undefined {
  const kept = useRef<AgentStreamPlan | undefined>(undefined);
  const has = plan !== undefined && plan.entries.length > 0;
  if (has || !open) kept.current = has ? plan : undefined;
  return kept.current;
}

function useKeptSubagents(
  frame: AgentStreamSubagentsFrame | undefined,
  open: boolean
): Pick<AgentStreamSubagentsFrame, "omitted" | "runningOmitted" | "subagents"> | undefined {
  const kept = useRef<readonly AgentStreamSubagent[]>([]);
  const now = frame?.subagents ?? [];
  if (open) {
    const held = new Set(now.map((subagent) => subagent.id));
    kept.current = [...now, ...kept.current.filter((subagent) => !held.has(subagent.id))];
  } else {
    kept.current = now;
  }
  const counts = { ...frame, subagents: kept.current };
  return subagentCounts(counts).total > 0 ? counts : undefined;
}

export function ActivityPills({
  onOpenSubagent,
  plan,
  subagents,
  wide,
}: {
  onOpenSubagent: (child: CallChild) => void;
  plan: AgentStreamPlan | undefined;
  subagents: AgentStreamSubagentsFrame | undefined;
  wide: boolean;
}): ReactNode {
  const [planOpen, setPlanOpen] = useState(false);
  const [subagentsOpen, setSubagentsOpen] = useState(false);
  const shownPlan = useKeptPlan(plan, planOpen);
  const shownSubagents = useKeptSubagents(subagents, subagentsOpen);
  if (shownPlan === undefined && shownSubagents === undefined) return null;
  const current = shownPlan === undefined ? undefined : currentPlanEntry(shownPlan);
  const planWords =
    shownPlan === undefined
      ? ""
      : wide && current !== undefined
        ? `${progressWords(shownPlan)} · ${current.content}`
        : progressWords(shownPlan);
  return (
    <div
      className={`mt-2 flex min-w-0 flex-wrap items-center gap-2 ${HIDDEN_WITH_KEYBOARD}`}
      data-testid="agent-activity-pills"
    >
      {shownPlan === undefined ? null : (
        <ActivityPill
          listName="To-do"
          onOpenChange={setPlanOpen}
          open={planOpen}
          testId="agent-todo-pill"
          wide={wide}
          words={planWords}
        >
          <TodoList plan={pinnedPlan(shownPlan)} title="To-do" />
        </ActivityPill>
      )}
      {shownSubagents === undefined ? null : (
        <ActivityPill
          listName="Subagents"
          onOpenChange={setSubagentsOpen}
          open={subagentsOpen}
          testId="agent-subagents-pill"
          wide={wide}
          words={subagentsWords(subagentCounts(shownSubagents))}
        >
          <PinnedSubagents
            foldFinished={false}
            frame={shownSubagents}
            onOpen={(child) => {
              setSubagentsOpen(false);
              onOpenSubagent(child);
            }}
          />
        </ActivityPill>
      )}
    </div>
  );
}
