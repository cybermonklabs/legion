import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
} from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { nextStep } from "../../search/next-step";
import type { OfferRow } from "../../search/offer";
import type { EndAction } from "../run-states";
import {
  PLAN_TICK_ATTRIBUTE,
  type RunModel,
  type RunPhase,
  RunView,
  resultWords,
} from "./PlanCard";
import { planCount } from "./plan-rows";
import { type ChangePlan, type RunContext, startChangeRun, stopChangeRun } from "./run-api";
import { forgetRun, keepRun, keptRun } from "./run-store";
import { errorWords, type RunLocal, useRun } from "./useRun";

export const DO_OPTION_ID = "search-option-do";
export const ASK_OPTION_ID = "search-option-ask";

export type RunLine = "ask" | "do";

export interface StepRow extends OfferRow {
  readonly line: RunLine;
  readonly words: string;
}

const SAY_WHAT_TO_CHANGE = "Say what to change…";

const ANSWER_OR_SAY = "Answer, or say what to change…";

const UNSEEN_PLAN_MS = 600;

export interface PlanBarInput {
  readonly asks: boolean;
  readonly canChange: boolean;
  readonly context: RunContext;
  readonly inputRef: RefObject<HTMLTextAreaElement | null>;
  readonly keyOrTitle: boolean;
  readonly login: string | undefined;
  readonly onReturn: (typed: string) => void;
  readonly typed: string;
  readonly words: string;
}

export interface PlanBar {
  readonly box:
    | {
        readonly onChange: (value: string) => void;
        readonly placeholder: string;
        readonly value: string;
      }
    | undefined;
  readonly foot: StepRow | undefined;
  readonly lead: StepRow | undefined;
  readonly marked: boolean;
  readonly onKeyDown: (event: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  readonly view: ReactNode;
}

interface Ticket {
  cancelled: boolean;
  readonly continues: string | undefined;
  readonly line: RunLine;
  readonly typed: string;
  readonly words: string;
}

interface Shown {
  readonly error: string | undefined;
  readonly id: string | undefined;
  readonly ticket: Ticket;
}

const ACTION_LABELS: Readonly<Record<NonNullable<EndAction>, string>> = {
  continue: "Continue",
  new: "Start over",
  retry: "Try again",
};

function statusOf(
  phase: RunPhase,
  plan: ChangePlan | undefined,
  local: RunLocal,
  failure: string | undefined
): string {
  if (local.note !== undefined) return local.note;
  switch (phase) {
    case "working":
      return "Working";
    case "review":
      return `Plan: ${planCount(plan?.rows ?? [])}`;
    case "landing":
      return "Making the changes";
    case "result":
      return local.undo !== undefined ? "Undone" : plan === undefined ? "" : resultWords(plan);
    case "rejected":
      return "Nothing changed";
    case "question":
      return local.reply ?? "";
    case "failure":
      return failure ?? "";
  }
}

export function usePlanBar(input: PlanBarInput): PlanBar {
  const viewRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState("");
  const firstShown = useRef<{ readonly at: number; readonly key: string } | undefined>(undefined);
  const [shown, setShown] = useState<Shown | undefined>(() => {
    const kept = keptRun(input.context.path);
    return kept === undefined
      ? undefined
      : {
          error: undefined,
          id: kept.id,
          ticket: {
            cancelled: false,
            continues: undefined,
            line: "do",
            typed: kept.typed,
            words: "",
          },
        };
  });
  const id = shown?.id;
  const live = useRun(id, input.login);
  const { approve, ended, failure, local, phase, plan, readFailed, reject, run, undoRun } = live;

  useEffect(() => {
    if (id !== undefined && (ended || readFailed)) forgetRun(id);
  }, [ended, id, readFailed]);
  useEffect(() => {
    if (phase === "question") input.inputRef.current?.focus();
  }, [input.inputRef, phase]);
  const planKey =
    id === undefined || run?.plan === undefined ? undefined : `${id}:${run.plan.plan}`;
  useEffect(() => {
    if (phase !== "review" || planKey === undefined || firstShown.current?.key === planKey) return;
    firstShown.current = { at: Date.now(), key: planKey };
    if (viewRef.current !== null) viewRef.current.scrollTop = 0;
  }, [phase, planKey]);

  const start = (words: string, continues: string | undefined, typed: string, line: RunLine) => {
    const ticket: Ticket = { cancelled: false, continues, line, typed, words };
    setShown({ error: undefined, id: undefined, ticket });
    setDraft("");
    startChangeRun({ context: input.context, continues, line, words }, input.login).then(
      (made) => {
        if (ticket.cancelled) {
          void stopChangeRun(made.id, input.login).catch(() => undefined);
          return;
        }
        keepRun({ id: made.id, path: input.context.path, typed });
        setShown((current) => (current?.ticket === ticket ? { ...current, id: made.id } : current));
      },
      (error: unknown) => {
        if (ticket.cancelled) return;
        const said = errorWords(error, "Dispatch could not start the change.");
        setShown((current) => (current?.ticket === ticket ? { ...current, error: said } : current));
      }
    );
  };

  const followUp = (words: string) => {
    if (shown === undefined || local.busy !== undefined || phase === "landing") return;
    const { typed } = shown.ticket;
    if (id === undefined) {
      if (shown.error !== undefined) start(words, shown.ticket.continues, typed, "do");
      return;
    }
    void live.endBeforeNext().then((done: boolean) => {
      if (!done) return;
      forgetRun(id);
      start(words, readFailed ? undefined : id, typed, "do");
    });
  };

  const stopAndReturn = () => {
    if (shown === undefined) return;
    shown.ticket.cancelled = true;
    if (id !== undefined) {
      forgetRun(id);
      void stopChangeRun(id, input.login).catch(() => undefined);
    }
    setShown(undefined);
    input.onReturn(shown.ticket.typed);
  };

  const words = input.words;
  const step = (line: RunLine): StepRow | undefined =>
    input.canChange && shown === undefined && words.length >= 2
      ? {
          id: line === "ask" ? ASK_OPTION_ID : DO_OPTION_ID,
          kind: "offer",
          label: `${line === "ask" ? "Ask" : "Do"}: ${words}`,
          line,
          select: () => start(words, undefined, input.typed, line),
          words,
        }
      : undefined;
  const row = step("do");
  const chosen = nextStep(words, input.keyOrTitle);
  const doLeads = row !== undefined && chosen === "do";
  const ask = doLeads || !input.asks || input.keyOrTitle ? undefined : step("ask");

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): boolean => {
    if (inputMethodKey(event)) return shown !== undefined;
    if (shown === undefined) {
      if (event.key !== "Enter" || !(event.metaKey || event.ctrlKey) || row === undefined)
        return false;
      event.preventDefault();
      if (!event.repeat) row.select();
      return true;
    }
    if (event.key === "Enter" && event.shiftKey) return true;
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.repeat) return true;
      const said = draft.trim();
      if (said !== "") followUp(said);
      else if (phase === "review" && planKey !== undefined) {
        const seen = firstShown.current;
        if (seen?.key === planKey && Date.now() - seen.at >= UNSEEN_PLAN_MS) approve();
      }
    } else if (event.key === "Escape" && phase === "working") {
      event.preventDefault();
      event.stopPropagation();
      stopAndReturn();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && draft === "") {
      const ticks =
        viewRef.current?.querySelectorAll<HTMLElement>(`[${PLAN_TICK_ATTRIBUTE}]`) ?? [];
      const target = event.key === "ArrowDown" ? ticks[0] : ticks[ticks.length - 1];
      if (target !== undefined) {
        event.preventDefault();
        target.focus();
      }
    }
    return true;
  };

  if (shown === undefined) {
    return {
      box: undefined,
      foot: doLeads ? undefined : row,
      lead: doLeads ? row : ask,
      marked: doLeads || (ask !== undefined && chosen === "ask"),
      onKeyDown,
      view: undefined,
    };
  }

  const startFailed = shown.error;
  const shownFailure =
    startFailed !== undefined
      ? {
          action: {
            label: ACTION_LABELS.retry,
            run: () =>
              start(
                shown.ticket.words,
                shown.ticket.continues,
                shown.ticket.typed,
                shown.ticket.line
              ),
          },
          text: startFailed,
        }
      : readFailed
        ? { action: undefined, text: "Dispatch could not read this change." }
        : failure === undefined
          ? undefined
          : {
              action:
                failure.action === undefined
                  ? undefined
                  : {
                      label: ACTION_LABELS[failure.action],
                      run: () =>
                        start(
                          run?.words ?? shown.ticket.words,
                          failure.action === "new" ? undefined : id,
                          shown.ticket.typed,
                          shown.ticket.line
                        ),
                    },
              text: failure.text,
            };
  const shownPhase: RunPhase = shownFailure === undefined ? phase : "failure";
  const model: RunModel = {
    approve,
    asker: input.login,
    busy: local.busy,
    changed: local.changed,
    edit: live.edit,
    edits: local.edits,
    ended,
    failure: shownFailure,
    note: local.note,
    phase: shownPhase,
    plan,
    reject,
    reply: local.reply,
    status: statusOf(shownPhase, plan, local, shownFailure?.text),
    steps: local.steps,
    ticks: local.ticks,
    toBox: () => input.inputRef.current?.focus(),
    toggle: live.toggle,
    undo: local.undo,
    undoRun,
    undoable: run?.undoable === true,
    words: shown.ticket.words === "" ? (run?.words ?? "") : shown.ticket.words,
    worked: run?.used.working_ms,
  };
  return {
    box: {
      onChange: setDraft,
      placeholder: shownPhase === "question" ? ANSWER_OR_SAY : SAY_WHAT_TO_CHANGE,
      value: draft,
    },
    foot: undefined,
    lead: undefined,
    marked: false,
    onKeyDown,
    view: <RunView model={model} viewRef={viewRef} />,
  };
}
