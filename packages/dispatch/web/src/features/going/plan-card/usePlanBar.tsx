import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { isRefusal } from "../../../api/client";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { newSendKey } from "../../../lib/send-key";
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
  TurnView,
  undoneWords,
} from "./PlanCard";
import { carryReview, type Ticks } from "./plan-review";
import { partsText, planCount, type RowEdits, rowView } from "./plan-rows";
import {
  type ChangePlan,
  type PlanRow,
  type RunContext,
  runEnded,
  startChangeRun,
  stopChangeRun,
} from "./run-api";
import {
  forgetRun,
  keepDraft,
  keepReview,
  keepRun,
  keptReview,
  keptRuns,
  type KeptRun as StoredRun,
  subscribeKeptRuns,
} from "./run-store";
import { errorWords, type Run, type RunLocal, useRun } from "./useRun";

export const DO_OPTION_ID = "search-option-do";
export const ASK_OPTION_ID = "search-option-ask";

export type RunLine = "ask" | "do";

export interface StepRow extends OfferRow {
  readonly line: RunLine;
  readonly words: string;
}

const SAY_WHAT_TO_CHANGE = "Say what to change…";

const ANSWER_OR_SAY = "Answer, or say what to change…";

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
        readonly label: string;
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
  readonly stop: (() => void) | undefined;
  readonly view: ReactNode;
}

interface Ticket {
  cancelled: boolean;
  readonly continues: string | undefined;
  readonly key: string;
  readonly line: RunLine;
  readonly typed: string;
  readonly words: string;
}

interface Carry {
  readonly edits: RowEdits;
  readonly plan: ChangePlan;
  readonly ticks: Ticks;
}

interface Shown {
  readonly carried: string | undefined;
  readonly carry: Carry | undefined;
  readonly earlier: readonly string[];
  readonly error: string | undefined;
  readonly id: string | undefined;
  readonly opened: boolean;
  readonly retryKey: string | undefined;
  readonly ticket: Ticket;
}

interface Start {
  readonly carry?: Carry;
  readonly continues: string | undefined;
  readonly earlier: readonly string[];
  readonly key?: string;
  readonly line: RunLine;
  readonly typed: string;
  readonly words: string;
}

const ACTION_LABELS: Readonly<Record<NonNullable<EndAction>, string>> = {
  continue: "Continue",
  new: "Start over",
  retry: "Try again",
};

const NO_RUNS: readonly StoredRun[] = [];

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
      if (plan === undefined) return "";
      return local.undo === undefined
        ? resultWords(plan)
        : undoneWords(plan.rows ?? [], plan, local.undo);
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

function missedWords(missed: readonly PlanRow[], carry: Carry): string | undefined {
  const [row] = missed;
  if (row === undefined) return undefined;
  if (missed.length > 1) {
    return `The new plan has no rows for ${missed.length} rows you unticked or edited, so those choices were not kept.`;
  }
  const sentence = partsText(rowView(row, carry.plan, carry.edits).sentence);
  const what = carry.ticks[row.row] === false ? "untick" : "edit";
  return `The new plan has no row for “${sentence}”, so your ${what} was not kept.`;
}

function undoOpenOf(live: Run): boolean {
  return live.phase === "result" && live.run?.undoable === true && live.local.undo === undefined;
}

function restingModel(live: Run, login: string | undefined, toBox: () => void): RunModel {
  const { local, plan, run } = live;
  return {
    approve: live.approve,
    asker: login,
    busy: local.busy,
    carried: undefined,
    changed: live.changed,
    edit: live.edit,
    edits: local.edits,
    ended: live.ended,
    failure: undefined,
    hint: undefined,
    noteAction: undefined,
    lost: live.lost,
    note: local.note,
    phase: live.phase,
    plan,
    readable: live.readable,
    reject: live.reject,
    reply: local.reply,
    status: statusOf(live.phase, plan, local, undefined),
    steps: local.steps,
    ticks: local.ticks,
    toBox,
    toggle: live.toggle,
    undo: local.undo,
    undoRun: live.undoRun,
    undoable: run?.undoable === true,
    words: run?.words ?? "",
    worked: run?.used.working_ms,
  };
}

function EarlierTurn({
  id,
  login,
  toBox,
}: {
  readonly id: string;
  readonly login: string | undefined;
  readonly toBox: () => void;
}): ReactNode {
  const live = useRun(id, login);
  const undoOpen = undoOpenOf(live);
  useEffect(() => {
    if (live.gone || (live.ended && !undoOpen)) forgetRun(id);
  }, [id, live.ended, live.gone, undoOpen]);
  if (live.gone || live.run === undefined) return null;
  return <TurnView model={restingModel(live, login, toBox)} />;
}

export function usePlanBar(input: PlanBarInput): PlanBar {
  const viewRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState("");
  const draftNow = useRef(draft);
  draftNow.current = draft;
  const [waitShown, setWaitShown] = useState(false);
  const firstShown = useRef<string | undefined>(undefined);
  const restoredFor = useRef<string | undefined>(undefined);
  const [shown, setShown] = useState<Shown | undefined>(undefined);
  const stored = useSyncExternalStore(subscribeKeptRuns, keptRuns);
  const mine =
    input.login === undefined ? NO_RUNS : stored.filter((run) => run.login === input.login);
  const id = shown?.id;
  const live = useRun(id, input.login);
  const { approve, ended, failure, gone, local, phase, plan, reject, run, undoRun } = live;
  const undoOpen = undoOpenOf(live);
  const settled = run !== undefined && runEnded(run.state);
  const toBox = () => input.inputRef.current?.focus();

  useEffect(() => {
    if (id === undefined) return;
    if (gone || (settled && !undoOpen && phase !== "question")) forgetRun(id);
  }, [gone, id, phase, settled, undoOpen]);
  useEffect(() => {
    if (shown !== undefined && phase === "question") input.inputRef.current?.focus();
  }, [input.inputRef, phase, shown]);
  useEffect(() => {
    if (shown === undefined) return;
    const active = document.activeElement;
    if (active === null || active === document.body) input.inputRef.current?.focus();
  });
  useEffect(() => {
    if (id !== undefined) keepDraft(id, draft);
  }, [draft, id]);
  const planKey =
    id === undefined || plan === undefined ? undefined : `${id}:${plan.plan}:${plan.version}`;
  useEffect(() => {
    if (phase !== "review" || planKey === undefined || firstShown.current === planKey) return;
    firstShown.current = planKey;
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
    if (review !== undefined && review.plan === plan.plan) {
      live.patch(() =>
        review.version === plan.version
          ? { edits: review.edits, ticks: review.ticks }
          : { ticks: unticksOf(review.ticks) }
      );
      return;
    }
    const carry = shown?.carry;
    if (carry === undefined || plan.state !== "waiting") return;
    const carried = carryReview(carry.plan, carry.ticks, carry.edits, plan);
    live.patch(() => ({ edits: carried.edits, ticks: carried.ticks }));
    const said = missedWords(carried.missed, carry);
    setShown((current) => (current?.id === id ? { ...current, carried: said } : current));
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

  const start = ({ carry, continues, earlier, key = newSendKey(), line, typed, words }: Start) => {
    const ticket: Ticket = { cancelled: false, continues, key, line, typed, words };
    setShown({
      carried: undefined,
      carry,
      earlier,
      error: undefined,
      id: undefined,
      opened: false,
      retryKey: undefined,
      ticket,
    });
    startChangeRun({ context: input.context, continues, key, line, words }, input.login).then(
      (made) => {
        if (ticket.cancelled) {
          void stopChangeRun(made.id, input.login).catch(() => undefined);
          return;
        }
        if (input.login !== undefined) {
          keepRun({ draft: draftNow.current, id: made.id, login: input.login, typed });
        }
        setShown((current) => (current?.ticket === ticket ? { ...current, id: made.id } : current));
      },
      (error: unknown) => {
        if (ticket.cancelled) return;
        const said = errorWords(error, "Dispatch could not start the change.");
        const retryKey = isRefusal(error) ? undefined : key;
        setShown((current) =>
          current?.ticket === ticket ? { ...current, error: said, retryKey } : current
        );
      }
    );
  };

  const next = (
    request: Omit<Start, "earlier" | "typed">,
    onRefused: () => void = () => undefined
  ) => {
    if (shown === undefined) return;
    const ending = shown.id;
    const keep = undoOpen;
    const { earlier, ticket } = shown;
    void live.endBeforeNext().then((done: boolean) => {
      if (!done) {
        onRefused();
        return;
      }
      if (ending !== undefined && !keep) forgetRun(ending);
      start({
        ...request,
        earlier: keep && ending !== undefined ? [...earlier, ending] : earlier,
        typed: ticket.typed,
      });
    });
  };

  const followUp = (words: string) => {
    if (shown === undefined) return;
    if (phase === "landing" || local.busy !== undefined) {
      setWaitShown(true);
      return;
    }
    if (shown.id === undefined) {
      if (shown.error === undefined) return;
      setDraft("");
      start({
        continues: shown.ticket.continues,
        earlier: shown.earlier,
        line: "do",
        typed: shown.ticket.typed,
        words,
      });
      return;
    }
    const carry =
      phase === "review" && plan !== undefined
        ? { edits: local.edits, plan, ticks: local.ticks }
        : undefined;
    setDraft("");
    next({ carry, continues: gone ? undefined : shown.id, line: "do", words }, () =>
      setDraft((current) => (current === "" ? words : current))
    );
  };

  const leave = () => {
    if (shown === undefined) return;
    shown.ticket.cancelled = true;
    if (shown.id !== undefined) {
      forgetRun(shown.id);
      void stopChangeRun(shown.id, input.login).catch(() => undefined);
    }
    setShown(undefined);
    setDraft("");
    input.onReturn(shown.ticket.typed);
  };

  const open = (kept: StoredRun) => {
    setShown({
      carried: undefined,
      carry: undefined,
      earlier: [],
      error: undefined,
      id: kept.id,
      opened: true,
      retryKey: undefined,
      ticket: {
        cancelled: false,
        continues: undefined,
        key: newSendKey(),
        line: "do",
        typed: kept.typed,
        words: "",
      },
    });
    setDraft(kept.draft ?? "");
    toBox();
  };

  const words = input.words;
  const step = (line: RunLine): StepRow | undefined =>
    input.canChange && shown === undefined && words.length >= 2
      ? {
          id: line === "ask" ? ASK_OPTION_ID : DO_OPTION_ID,
          kind: "offer",
          label: `${line === "ask" ? "Ask" : "Do"}: ${words}`,
          line,
          select: () => {
            setDraft("");
            start({ continues: undefined, earlier: [], line, typed: input.typed, words });
          },
          words,
        }
      : undefined;
  const row = step("do");
  const chosen = nextStep(words, input.keyOrTitle);
  const doLeads = row !== undefined && chosen === "do";
  const ask = doLeads || !input.asks || input.keyOrTitle ? undefined : step("ask");
  const unread = shown?.opened === true && shown.id !== undefined && run === undefined;
  const working =
    shown !== undefined && !gone && !ended && (phase === "working" || phase === "landing");

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): boolean => {
    if (inputMethodKey(event)) return shown !== undefined;
    if (shown === undefined) return false;
    if (event.key === "Enter" && event.shiftKey) return true;
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.repeat) return true;
      const said = draft.trim();
      if (said !== "") followUp(said);
      else if (phase === "review") approve();
    } else if (event.key === "Escape" && phase === "working" && draft === "" && !unread) {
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
    return {
      box: undefined,
      foot: doLeads ? undefined : row,
      kept:
        mine.length === 0
          ? undefined
          : {
              lines: mine.map((kept) => ({
                id: kept.id,
                onOpen: () => open(kept),
                typed: kept.typed,
              })),
            },
      lead: doLeads ? row : ask,
      marked: doLeads || (ask !== undefined && chosen === "ask"),
      onKeyDown,
      stop: undefined,
      view: undefined,
    };
  }

  const startFailed = shown.error;
  const { ticket } = shown;
  const shownFailure =
    startFailed !== undefined
      ? {
          action: {
            label: ACTION_LABELS.retry,
            run: () =>
              start({
                carry: shown.carry,
                continues: ticket.continues,
                earlier: shown.earlier,
                key: shown.retryKey,
                line: ticket.line,
                typed: ticket.typed,
                words: ticket.words,
              }),
          },
          text: startFailed,
        }
      : gone
        ? { action: undefined, text: "Dispatch no longer has this change." }
        : failure === undefined
          ? undefined
          : {
              action:
                failure.action === undefined ||
                (phase === "result" && failure.action !== "continue")
                  ? undefined
                  : {
                      label: ACTION_LABELS[failure.action],
                      run: () =>
                        next({
                          continues: failure.action === "new" ? undefined : id,
                          line: ticket.line,
                          words: run?.words ?? ticket.words,
                        }),
                    },
              text: failure.text,
            };
  const shownPhase: RunPhase = startFailed !== undefined || gone ? "failure" : phase;
  const model: RunModel = {
    approve,
    asker: input.login,
    busy: local.busy,
    carried: shown.carried,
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
    noteAction:
      local.stuck === "new"
        ? {
            label: ACTION_LABELS.new,
            run: () =>
              next({ continues: undefined, line: ticket.line, words: run?.words ?? ticket.words }),
          }
        : local.stuck === "leave"
          ? { label: "Leave this run", run: leave }
          : undefined,
    lost: live.lost,
    note: local.note,
    phase: shownPhase,
    plan,
    readable: live.readable,
    reject,
    reply: local.reply,
    status: statusOf(shownPhase, plan, local, shownFailure?.text),
    steps: local.steps,
    ticks: local.ticks,
    toBox,
    toggle: live.toggle,
    undo: local.undo,
    undoRun,
    undoable: run?.undoable === true,
    words: ticket.words === "" ? (run?.words ?? "") : ticket.words,
    worked: run?.used.working_ms,
  };
  const earlier = shown.earlier.map((one) => (
    <EarlierTurn id={one} key={one} login={input.login} toBox={toBox} />
  ));
  return {
    box: {
      label: shownPhase === "question" ? "Answer, or say what to change" : "Say what to change",
      onChange: setDraft,
      placeholder: shownPhase === "question" ? ANSWER_OR_SAY : SAY_WHAT_TO_CHANGE,
      value: draft,
    },
    foot: undefined,
    kept: undefined,
    lead: undefined,
    marked: false,
    onKeyDown,
    stop:
      working && startFailed === undefined
        ? () => (id === undefined ? leave() : live.stop())
        : undefined,
    view: (
      <RunView
        earlier={earlier.length === 0 ? undefined : earlier}
        model={model}
        viewRef={viewRef}
      />
    ),
  };
}
