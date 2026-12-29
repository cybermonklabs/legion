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
  type KeptRun,
  PLAN_TICK_ATTRIBUTE,
  type RunModel,
  type RunPhase,
  RunView,
  resultWords,
} from "./PlanCard";
import type { Ticks } from "./plan-review";
import { planCount } from "./plan-rows";
import {
  type ChangePlan,
  type RunContext,
  runEnded,
  startChangeRun,
  stopChangeRun,
} from "./run-api";
import { forgetRun, keepReview, keepRun, keptReview, keptRun } from "./run-store";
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

const WORDS_WAIT_WHILE_LANDING =
  "Dispatch is making the changes. Your words wait in the box until it is done.";

const WORDS_WAIT_WHILE_BUSY = "Dispatch is still answering. Your words wait in the box.";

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
  readonly kept: KeptRun | undefined;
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

const KEPT_LEADS: Readonly<Record<Exclude<RunPhase, "result">, string>> = {
  failure: "Stopped",
  landing: "Making the changes",
  question: "A question for you",
  rejected: "Nothing changed",
  review: "Your plan waits",
  working: "Working on",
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

function unticksOf(ticks: Ticks): Ticks {
  return Object.fromEntries(Object.entries(ticks).filter(([, tick]) => !tick));
}

export function usePlanBar(input: PlanBarInput): PlanBar {
  const viewRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState("");
  const [waitShown, setWaitShown] = useState(false);
  const firstShown = useRef<{ readonly at: number; readonly key: string } | undefined>(undefined);
  const restoredFor = useRef<string | undefined>(undefined);
  const [shown, setShown] = useState<Shown | undefined>(undefined);
  const path = input.context.path;
  const kept = shown === undefined ? keptRun(path, input.login) : undefined;
  const id = shown?.id ?? kept?.id;
  const live = useRun(id, input.login);
  const { approve, ended, failure, gone, local, phase, plan, reject, run, undoRun } = live;
  const undoOpen = phase === "result" && run?.undoable === true && local.undo === undefined;
  const settled = run !== undefined && runEnded(run.state);

  useEffect(() => {
    if (id === undefined) return;
    if (gone || (shown !== undefined && settled && !undoOpen)) forgetRun(id);
  }, [gone, id, settled, shown, undoOpen]);
  useEffect(() => {
    if (shown !== undefined && phase === "question") input.inputRef.current?.focus();
  }, [input.inputRef, phase, shown]);
  const planKey =
    id === undefined || plan === undefined ? undefined : `${id}:${plan.plan}:${plan.version}`;
  useEffect(() => {
    if (phase !== "review" || planKey === undefined || firstShown.current?.key === planKey) return;
    firstShown.current = { at: Date.now(), key: planKey };
    if (viewRef.current !== null) viewRef.current.scrollTop = 0;
  }, [phase, planKey]);
  const lastPhase = useRef(phase);
  useEffect(() => {
    const was = lastPhase.current;
    lastPhase.current = phase;
    if (was !== "review" || phase === "review") return;
    const active = document.activeElement;
    if (active === null || active === document.body || viewRef.current?.contains(active)) {
      input.inputRef.current?.focus();
    }
  }, [input.inputRef, phase]);
  useEffect(() => {
    if (id === undefined || plan === undefined || !live.fresh || restoredFor.current === id) {
      return;
    }
    restoredFor.current = id;
    const review = keptReview(id);
    if (review === undefined || review.plan !== plan.plan) return;
    live.patch(() =>
      review.version === plan.version
        ? { edits: review.edits, ticks: review.ticks }
        : { ticks: unticksOf(review.ticks) }
    );
  });
  useEffect(() => {
    if (id === undefined || plan === undefined || restoredFor.current !== id) return;
    keepReview(id, {
      edits: local.edits,
      plan: plan.plan,
      ticks: local.ticks,
      version: plan.version,
    });
  }, [id, local.edits, local.ticks, plan]);
  const waits = waitShown && (phase === "landing" || local.busy !== undefined);
  if (waitShown && !waits) setWaitShown(false);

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
        if (input.login !== undefined) {
          keepRun({ id: made.id, login: input.login, path, typed });
        }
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
    if (shown === undefined) return;
    if (phase === "landing" || local.busy !== undefined) {
      setWaitShown(true);
      return;
    }
    const { typed } = shown.ticket;
    if (shown.id === undefined) {
      if (shown.error !== undefined) start(words, shown.ticket.continues, typed, "do");
      return;
    }
    const ending = shown.id;
    void live.endBeforeNext().then((done: boolean) => {
      if (!done) return;
      forgetRun(ending);
      start(words, gone ? undefined : ending, typed, "do");
    });
  };

  const leave = () => {
    if (shown === undefined) return;
    shown.ticket.cancelled = true;
    if (shown.id !== undefined) {
      forgetRun(shown.id);
      void stopChangeRun(shown.id, input.login).catch(() => undefined);
    }
    setShown(undefined);
    input.onReturn(shown.ticket.typed);
  };

  const open = () => {
    if (kept === undefined) return;
    setShown({
      error: undefined,
      id: kept.id,
      ticket: { cancelled: false, continues: undefined, line: "do", typed: kept.typed, words: "" },
    });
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
    if (shown === undefined) return false;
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
      leave();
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
    const keptWords = run?.words ?? kept?.typed ?? "";
    const lead =
      run === undefined
        ? "Your request"
        : phase === "result"
          ? plan === undefined
            ? "Done"
            : resultWords(plan)
          : KEPT_LEADS[phase];
    return {
      box: undefined,
      foot: doLeads ? undefined : row,
      kept:
        kept === undefined || gone
          ? undefined
          : { lost: live.lost, onOpen: open, status: `${lead}: “${keptWords}”` },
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
      : gone
        ? { action: undefined, text: "Dispatch no longer has this change." }
        : failure === undefined
          ? undefined
          : {
              action:
                failure.action === undefined || phase === "result"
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
  const shownPhase: RunPhase = startFailed !== undefined || gone ? "failure" : phase;
  const model: RunModel = {
    approve,
    asker: input.login,
    busy: local.busy,
    changed: live.changed,
    edit: live.edit,
    edits: local.edits,
    ended,
    failure: shownFailure,
    hint: waits
      ? phase === "landing"
        ? WORDS_WAIT_WHILE_LANDING
        : WORDS_WAIT_WHILE_BUSY
      : undefined,
    leave: local.stuck ? leave : undefined,
    lost: live.lost,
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
    kept: undefined,
    lead: undefined,
    marked: false,
    onKeyDown,
    view: <RunView model={model} viewRef={viewRef} />,
  };
}
