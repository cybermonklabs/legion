import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
} from "react";

import { ApiError } from "../../../api/client";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { nextStep } from "../../search/next-step";
import type { OfferRow } from "../../search/offer";
import { useWrites } from "../../writes/write-store";
import { type EndAction, type EndWords, endWords, failureWords, reasonCode } from "../run-states";
import {
  PLAN_TICK_ATTRIBUTE,
  type RunBusy,
  type RunModel,
  type RunPhase,
  RunView,
  resultWords,
} from "./PlanCard";
import { approveHeld, changedRows, reviewOf, setTick, type Ticks } from "./plan-review";
import { planCount, type RowEdits } from "./plan-rows";
import {
  type ChangePlan,
  type ChangeRun,
  followChangeRun,
  planMovedOn,
  type RunContext,
  readChangeRun,
  reviewChangePlan,
  runEnded,
  startChangeRun,
  stopChangeRun,
  type UndoAnswer,
  undoChangeRun,
} from "./run-api";
import { forgetRun, keepRun, keptRun } from "./run-store";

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

interface Local {
  readonly busy: RunBusy | undefined;
  readonly changed: ReadonlySet<number>;
  readonly edits: RowEdits;
  readonly end: { readonly reason: string; readonly state: string } | undefined;
  readonly id: string | undefined;
  readonly note: string | undefined;
  readonly reply: string | undefined;
  readonly steps: readonly string[];
  readonly ticks: Ticks;
  readonly undo: UndoAnswer | undefined;
}

function freshLocal(id: string | undefined): Local {
  return {
    busy: undefined,
    changed: new Set(),
    edits: {},
    end: undefined,
    id,
    note: undefined,
    reply: undefined,
    steps: [],
    ticks: {},
    undo: undefined,
  };
}

const NEEDS_SIGN_IN = "RUN_NEEDS_PERSON_CREDENTIAL";

const BOUND_CODES: Readonly<Record<string, true>> = {
  CALL_BUDGET: true,
  MODEL_CONTENT_FILTER: true,
  OUTPUT_TOKEN_BUDGET: true,
  TIME_BUDGET: true,
};

const ACTION_LABELS: Readonly<Record<NonNullable<EndAction>, string>> = {
  continue: "Continue",
  new: "Start over",
  retry: "Try again",
};

function errorWords(error: unknown, whenSilent: string): string {
  if (!(error instanceof ApiError)) return whenSilent;
  if (error.code === NEEDS_SIGN_IN) return "Changes need your own sign-in in this browser.";
  const message = error.message.trim();
  if (message === "") return whenSilent;
  const sentence = `${message.charAt(0).toUpperCase()}${message.slice(1)}`;
  return /[.!?]$/u.test(sentence) ? sentence : `${sentence}.`;
}

interface Phase {
  readonly ended: boolean;
  readonly failure: EndWords | undefined;
  readonly phase: RunPhase;
}

function phaseOf(run: ChangeRun | undefined, local: Local): Phase {
  if (run === undefined) return { ended: false, failure: undefined, phase: "working" };
  const ended = runEnded(run.state) || local.end !== undefined;
  const plan = run.plan;
  if (!ended) {
    const phase =
      plan?.state === "waiting" ? "review" : plan?.state === "approved" ? "landing" : "working";
    return { ended, failure: undefined, phase };
  }
  const state = runEnded(run.state) ? run.state : (local.end?.state ?? run.state);
  const reason = run.stop_reason ?? local.end?.reason ?? "";
  const code = reasonCode(reason);
  if (plan?.state === "rejected" || (state === "stopped" && code === "PLAN_REJECTED")) {
    return { ended, failure: undefined, phase: "rejected" };
  }
  if (plan !== undefined && (plan.state === "done" || plan.state === "approved")) {
    return { ended, failure: undefined, phase: "result" };
  }
  if (state === "done") return { ended, failure: undefined, phase: "question" };
  const failure =
    state === "failed"
      ? failureWords(reason)
      : endWords(
          BOUND_CODES[code] === true ? "stopped_bound" : "stopped_person",
          reason,
          run.level,
          ""
        );
  return { ended, failure, phase: "failure" };
}

function statusOf(
  phase: RunPhase,
  plan: ChangePlan | undefined,
  local: Local,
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
  const queryClient = useQueryClient();
  const writes = useWrites();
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
  const [held, setLocal] = useState<Local>(() => freshLocal(id));
  let local = held;
  if (held.id !== id) {
    local = freshLocal(id);
    setLocal(local);
  }
  const patch = (forId: string, change: (current: Local) => Partial<Local>) =>
    setLocal((current) => (current.id === forId ? { ...current, ...change(current) } : current));

  const read = useQuery({
    enabled: id !== undefined,
    gcTime: 0,
    queryFn: ({ signal }) => readChangeRun(id ?? "", signal),
    queryKey: ["going-run", id ?? ""],
    retry: false,
  });
  const run = id === undefined ? undefined : read.data;

  useEffect(() => {
    if (id === undefined) return;
    const controller = new AbortController();
    const key = ["going-run", id];
    const reread = () => void queryClient.invalidateQueries({ exact: true, queryKey: key });
    const update = (change: (current: Local) => Partial<Local>) =>
      setLocal((current) => (current.id === id ? { ...current, ...change(current) } : current));
    void followChangeRun(
      id,
      (event) => {
        if (event.kind === "call")
          update((current) => ({ steps: [...current.steps, event.label] }));
        else if (event.kind === "reply") update(() => ({ reply: event.text }));
        else if (event.kind === "end")
          update(() => ({ end: { reason: event.reason, state: event.state } }));
        if (event.kind !== "call" && event.kind !== "reply") reread();
      },
      controller.signal,
      async () => {
        const answer = await queryClient
          .fetchQuery({ queryFn: () => readChangeRun(id), queryKey: key, staleTime: 0 })
          .catch(() => undefined);
        return answer === undefined || runEnded(answer.state);
      }
    ).catch(() => undefined);
    return () => controller.abort();
  }, [id, queryClient]);

  const { ended, failure, phase } = phaseOf(run, local);
  const readFailed = id !== undefined && read.isError;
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

  const plan = run?.plan;
  const rows = plan?.rows ?? [];
  const reread = () => {
    if (id !== undefined)
      void queryClient.invalidateQueries({ exact: true, queryKey: ["going-run", id] });
  };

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

  const failedWith = (forId: string, whenSilent: string) => (error: unknown) => {
    patch(forId, () => ({
      busy: undefined,
      note: planMovedOn(error) ? undefined : errorWords(error, whenSilent),
    }));
    reread();
  };

  const approve = () => {
    if (id === undefined || plan?.state !== "waiting" || local.busy !== undefined) return;
    if (approveHeld(rows, local.ticks, local.edits) !== undefined) return;
    const shownPlan = plan;
    patch(id, () => ({ busy: "approve", note: undefined }));
    reviewChangePlan(writes, id, reviewOf(plan, local.ticks, local.edits)).then(
      (next) => {
        const again = next?.state === "waiting";
        patch(id, () => ({
          busy: undefined,
          changed: again ? changedRows(shownPlan, next) : new Set(),
        }));
        if (again) {
          queryClient.setQueryData<ChangeRun>(["going-run", id], (old) =>
            old === undefined ? old : { ...old, plan: next }
          );
        }
        reread();
      },
      failedWith(id, "The approval did not reach Dispatch.")
    );
  };

  const reject = () => {
    if (id === undefined || plan?.state !== "waiting" || local.busy !== undefined) return;
    patch(id, () => ({ busy: "reject", note: undefined }));
    reviewChangePlan(writes, id, {
      decision: "reject",
      plan: plan.plan,
      version: plan.version,
    }).then(
      () => {
        patch(id, () => ({ busy: undefined }));
        reread();
      },
      failedWith(id, "The rejection did not reach Dispatch.")
    );
  };

  const undoRun = () => {
    if (id === undefined || local.busy !== undefined) return;
    patch(id, () => ({ busy: "undo", note: undefined }));
    undoChangeRun(writes, id).then(
      (answer) => {
        patch(id, () => ({ busy: undefined, undo: answer ?? { lines: [], run: id } }));
        reread();
      },
      failedWith(id, "The undo did not reach Dispatch.")
    );
  };

  const followUp = (words: string) => {
    if (shown === undefined || local.busy !== undefined || phase === "landing") return;
    const { typed } = shown.ticket;
    if (id === undefined) {
      if (shown.error !== undefined) start(words, shown.ticket.continues, typed, "do");
      return;
    }
    const ending =
      phase === "review" && plan !== undefined
        ? reviewChangePlan(writes, id, {
            decision: "reject",
            plan: plan.plan,
            version: plan.version,
          })
        : ended || readFailed
          ? Promise.resolve()
          : stopChangeRun(id, input.login);
    patch(id, () => ({ busy: "follow", note: undefined }));
    ending.then(
      () => {
        forgetRun(id);
        start(words, readFailed ? undefined : id, typed, "do");
      },
      failedWith(id, "Dispatch could not end the change before the next one.")
    );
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
    edit: (at, words) => {
      if (id !== undefined) patch(id, (current) => ({ edits: { ...current.edits, [at]: words } }));
    },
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
    toggle: (at, tick) => {
      if (id !== undefined)
        patch(id, (current) => ({ ticks: setTick(rows, current.ticks, at, tick) }));
    },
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
