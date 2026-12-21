import type { AgentStreamPlan, AgentStreamSubagent } from "@legion/contracts";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { PanelTrigger } from "../../components/PanelTrigger";
import { TruncatedText } from "../../components/TruncatedText";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import {
  borderDefault,
  card,
  dismissButtonText,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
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

/** A pill's look: a label's round shape on the canvas, with no band behind the row. */
const PILL = `inline-flex h-7 max-w-full min-w-0 items-center rounded-full border px-3 text-xs font-medium ${borderDefault} ${surfaceBg} ${textSecondaryOnCanvas}`;

/** The frame of a pill's list, a popover over the pill. */
const POPOVER = `flex max-h-(--container-xs) w-80 max-w-full flex-col gap-2 overflow-y-auto rounded-lg border p-3 text-sm font-normal shadow-lg ${card}`;

/**
 * One pill and its list: from 768 px of the view's width (`wide`) a popover over the pill, which
 * closes on Escape, on a press outside it or on a second press of the pill; below it a sheet from
 * the bottom of the view, as Paseo opens one on a phone, which closes on its ×, on Escape or on a
 * press outside it. Neither closes by itself when a frame arrives.
 */
function ActivityPill({
  list,
  listName,
  onOpenChange,
  open,
  testId,
  wide,
  words,
}: {
  list: (close: () => void) => ReactNode;
  listName: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  testId: string;
  wide: boolean;
  words: string;
}): ReactNode {
  const face = <TruncatedText title={words}>{words}</TruncatedText>;
  if (wide) {
    return (
      <span className="flex min-w-0" data-testid={testId}>
        <PanelTrigger
          appearance={{ className: PILL, kind: "class" }}
          label={face}
          onOpenChange={onOpenChange}
          open={open}
          over
          panelClassName={POPOVER}
          panelLabel={listName}
        >
          {list}
        </PanelTrigger>
      </span>
    );
  }
  return (
    <SheetPill
      face={face}
      list={list}
      listName={listName}
      onOpenChange={onOpenChange}
      open={open}
      testId={testId}
    />
  );
}

function SheetPill({
  face,
  list,
  listName,
  onOpenChange,
  open,
  testId,
}: {
  face: ReactNode;
  list: (close: () => void) => ReactNode;
  listName: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  testId: string;
}): ReactNode {
  const trigger = useRef<HTMLButtonElement>(null);
  const sheet = useRef<HTMLDivElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const sheetId = useId();
  usePanelDismiss({ onOpenChange, open, panelRef: sheet, triggerRef: trigger });
  useEffect(() => {
    if (open) closeButton.current?.focus();
  }, [open]);
  const close = () => {
    onOpenChange(false);
    trigger.current?.focus();
  };
  return (
    <span className="flex min-w-0" data-testid={testId}>
      <button
        aria-controls={open ? sheetId : undefined}
        aria-expanded={open}
        aria-haspopup="dialog"
        className={PILL}
        onClick={() => onOpenChange(!open)}
        ref={trigger}
        type="button"
      >
        {face}
      </button>
      {open ? (
        <div
          aria-label={listName}
          className={`absolute inset-x-0 bottom-0 z-(--layer-popup) flex max-h-3/4 flex-col gap-2 rounded-lg border p-3 shadow-lg ${card}`}
          data-testid="agent-activity-sheet"
          id={sheetId}
          ref={sheet}
          role="dialog"
        >
          <div className="flex shrink-0 items-center gap-2">
            <h2 className={`min-w-0 flex-1 text-sm font-semibold ${textPrimaryOnCanvas}`}>
              {listName}
            </h2>
            <button
              aria-label={`Close ${listName}`}
              className={`flex min-h-11 min-w-11 items-center justify-center rounded-lg ${dismissButtonText}`}
              onClick={close}
              ref={closeButton}
              type="button"
            >
              <span aria-hidden="true">×</span>
            </button>
          </div>
          <div className="min-h-0 overflow-y-auto">{list(close)}</div>
        </div>
      ) : null}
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
          list={() => <TodoList plan={pinnedPlan(shownPlan)} title="To-do" />}
          listName="To-do"
          onOpenChange={setPlanOpen}
          open={planOpen}
          testId="agent-todo-pill"
          wide={wide}
          words={planWords}
        />
      )}
      {shownSubagents === undefined ? null : (
        <ActivityPill
          list={(close) => (
            <PinnedSubagents
              foldFinished={false}
              frame={shownSubagents}
              onOpen={(child) => {
                close();
                onOpenSubagent(child);
              }}
            />
          )}
          listName="Subagents"
          onOpenChange={setSubagentsOpen}
          open={subagentsOpen}
          testId="agent-subagents-pill"
          wide={wide}
          words={subagentsWords(subagentCounts(shownSubagents))}
        />
      )}
    </div>
  );
}
