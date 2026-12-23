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
import { type ReactNode, useRef, useState } from "react";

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

/** What a pill's popover holds beside the package's popup surface: one column, as wide as the
 *  activity pane. */
const POPOVER = "flex w-xs flex-col gap-2 font-normal";

/**
 * One pill and its list: from 768 px of the view's width (`wide`) a popover over the pill, which
 * closes on Escape, on a press outside it or on a second press of the pill; below it a sheet from
 * the bottom of the view, as Paseo opens one on a phone, which closes on its ×, on Escape or on a
 * press outside it. Neither closes by itself when a frame arrives.
 */
function ActivityPill({
  children,
  listName,
  onOpenChange,
  open,
  testId,
  wide,
  words,
}: {
  children: (close: () => void) => ReactNode;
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
            {children(() => onOpenChange(false))}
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
  children: (close: () => void) => ReactNode;
  listName: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  testId: string;
  words: string;
}): ReactNode {
  const closeButton = useRef<HTMLButtonElement>(null);
  const close = () => onOpenChange(false);
  return (
    <span className="flex min-w-0" data-testid={testId}>
      <Dialog modal={false} onOpenChange={onOpenChange} open={open}>
        <DialogTrigger>{words}</DialogTrigger>
        <DialogPopup
          aria-label={listName}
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
          <div className="min-h-0 overflow-y-auto">{children(close)}</div>
        </DialogPopup>
      </Dialog>
    </span>
  );
}

/** The list `open` keeps: the newest one that has entries, so a list a person opened keeps its
 *  rows when the publisher drops a done list at the next turn's start, until they close it. */
function useKeptPlan(
  plan: AgentStreamPlan | undefined,
  open: boolean
): AgentStreamPlan | undefined {
  const kept = useRef<AgentStreamPlan | undefined>(undefined);
  const has = plan !== undefined && plan.entries.length > 0;
  if (has || !open) kept.current = has ? plan : undefined;
  return kept.current;
}

/** The subagents `open` keeps: those the frame holds now, and those it held while the list was
 *  open and has since dropped, as the publisher drops ended ones at the next turn's start. */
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

/**
 * The session's to-do list and its subagents as Paseo's pills, pinned just above the message box
 * while the activity pane is closed or the view is too narrow for it: "1/4 done · Count the
 * files", the current entry being the first in progress, else the first pending, and only the
 * count below 768 px of the view's width (`wide`), where a narrow view cuts the entry first; and
 * "2 subagents · 1 running". Each shows only while it has something to show, or while its list
 * is open.
 */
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
          {() => <TodoList plan={pinnedPlan(shownPlan)} title="To-do" />}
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
          {(close) => (
            <PinnedSubagents
              foldFinished={false}
              frame={shownSubagents}
              onOpen={(child) => {
                close();
                onOpenSubagent(child);
              }}
            />
          )}
        </ActivityPill>
      )}
    </div>
  );
}
