import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { isKeyInFlight, isRefusal } from "../../../api/client";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { newSendKey } from "../../../lib/send-key";
import type { OfferRow } from "../../search/offer";
import type { FirstLine } from "../../search/useFirstLine";
import { forgetOpenAsk, openRunAsked, subscribeOpenAsk } from "../open-ask";
import type { EndAction } from "../run-states";
import {
  type KeptRun,
  PLAN_TICK_ATTRIBUTE,
  type RunModel,
  type RunPhase,
  type RunViewProps,
  resultWords,
  TurnView,
  undoneWords,
} from "./PlanCard";
import type { Choices, NotKept } from "./plan-review";
import { partsText, planCount, rowView } from "./plan-rows";
import {
  type ChangePlan,
  type RunContext,
  runEnded,
  runNotLatest,
  startChangeRun,
  stopChangeRun,
} from "./run-api";
import {
  forgetRun,
  keepChoices,
  keepDraft,
  keepRun,
  keptRun,
  keptRuns,
  type KeptRun as StoredRun,
  subscribeKeptRuns,
} from "./run-store";
import { errorWords, type Run, type RunLocal, STOPPED_BEFORE_CHANGES, useRun } from "./useRun";

export const DO_OPTION_ID = "search-option-do";
export const ASK_OPTION_ID = "search-option-ask";

export type RunLine = "ask" | "do";

export interface StepRow extends OfferRow {
  readonly line: RunLine;
  readonly words: string;
}

const SAY_WHAT_TO_CHANGE = "Follow up, or say what to change…";

const ANSWER_OR_SAY = "Answer, or say what to change…";

const WORDS_WAIT_WHILE_LANDING =
  "Dispatch is making the changes. Your words wait in the box until it is done.";

const WORDS_WAIT_WHILE_BUSY = "Dispatch is still answering. Your words wait in the box.";

export interface PlanBarInput {
  readonly asks: boolean;
  readonly canChange: boolean;
  readonly context: RunContext;
  readonly followsPage?: boolean;
  readonly inputRef: RefObject<HTMLTextAreaElement | null>;
  readonly keyOrTitle: boolean;
  readonly line: FirstLine;
  readonly login: string | undefined;
  readonly onReturn: (typed: string) => void;
  readonly typed: string;
  readonly words: string;
}

export interface PlanBar {
  readonly head: { readonly issue: string | undefined; readonly title: string } | undefined;
  readonly box:
    | {
        readonly label: string;
        readonly onChange: (value: string) => void;
        readonly placeholder: string;
        readonly value: string;
      }
    | undefined;
  readonly foot: StepRow | undefined;
  readonly handOff: (() => StoredRun | undefined) | undefined;
  readonly kept: KeptRun | undefined;
  readonly lead: StepRow | undefined;
  readonly marked: boolean;
  readonly onKeyDown: (event: KeyboardEvent<HTMLTextAreaElement>) => boolean;
  readonly stop: (() => void) | undefined;
  readonly view: RunViewProps | undefined;
}

interface Ticket {
  cancelled: boolean;
  ending?: Promise<string | undefined>;
  sent?: { readonly id: string | undefined };
  unstopped?: string;
  readonly continues: string | undefined;
  readonly key: string;
  readonly line: RunLine;
  readonly typed: string;
  readonly words: string;
}

interface Shown {
  readonly choices: Choices | undefined;
  readonly context: RunContext;
  readonly earlier: readonly string[];
  readonly error: string | undefined;
  readonly id: string | undefined;
  readonly opened: boolean;
  readonly lostEarlier: boolean;
  readonly lostPlan: boolean;
  readonly lostTurn?: string;
  readonly retryKey: string | undefined;
  readonly stopped: boolean;
  readonly ticket: Ticket;
  readonly turns: readonly string[];
}

interface Start {
  readonly carries?: boolean;
  readonly choices?: Choices;
  readonly context?: RunContext;
  readonly continues: string | undefined;
  readonly earlier: readonly string[];
  readonly after?: Promise<string | undefined>;
  readonly from?: Ticket;
  readonly key?: string;
  readonly lostEarlier?: boolean;
  readonly lostPlan?: boolean;
  readonly lostTurn?: string;
  readonly line: RunLine;
  readonly turns: readonly string[];
  readonly typed: string;
  readonly words: string;
}

function sentBy(ticket: Ticket): string | undefined {
  return ticket.sent === undefined ? ticket.continues : ticket.sent.id;
}

const ACTION_LABELS: Readonly<Record<NonNullable<EndAction>, string>> = {
  continue: "Continue",
  new: "Start over",
  retry: "Try again",
};

const NO_RUNS: readonly StoredRun[] = [];

const NO_ITEMS: readonly string[] = [];

const PLAN_MOVED = "The plan changed before your approval, and nothing was approved";

const PLAN_GONE_WITH_THE_STOP =
  "Stopped · nothing was changed. The plan you were reading is gone: Continue asks for it again.";

const EARLIER_NOT_CARRIED =
  "Not carried: the earlier turns of this conversation. Dispatch reads only what you say here.";

function turnNotCarried(turn: string): string {
  return `Not carried: “${turn}”. It was stopped before Dispatch had it.`;
}

function statusOf(
  phase: RunPhase,
  plan: ChangePlan | undefined,
  local: RunLocal,
  failure: string | undefined,
  notKept?: string,
  moved = false
): string {
  if (local.note !== undefined) return local.note;
  switch (phase) {
    case "working":
      return "Working";
    case "review":
      return [moved ? PLAN_MOVED : "", `Plan: ${planCount(plan?.rows ?? [])}`, notKept]
        .filter(Boolean)
        .join(". ");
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
      return local.reply ?? local.answer ?? "";
    case "failure":
      return failure ?? "";
  }
}

function choiceName({ on, row }: NotKept): string {
  const title = (row.after as Readonly<Record<string, unknown>> | null)?.title;
  return row.class === "create_plain"
    ? `the new issue “${typeof title === "string" ? title : ""}”`
    : `“${partsText(rowView(row, on, {}).sentence)
        .replaceAll("“", "‘")
        .replaceAll("”", "’")}”`;
}

function notKeptWords(notKept: readonly NotKept[]): string | undefined {
  if (notKept.length === 0) return undefined;
  const said = notKept.map((one) => {
    const name = choiceName(one);
    if (one.untick) return `you had unticked ${name}`;
    return one.row.class === "create_plain"
      ? `you had changed the title of ${name} to “${one.edit ?? ""}”`
      : `you had changed the words of ${name}`;
  });
  return `Not kept: ${said.join("; ")}.`;
}

function showNewest(view: HTMLElement): void {
  const turn = view.querySelector<HTMLElement>("[data-plan-turn]");
  if (turn === null) return;
  view.scrollTop += turn.getBoundingClientRect().top - view.getBoundingClientRect().top;
}

function newestInView(view: HTMLElement): boolean {
  const plan = view.querySelector<HTMLElement>("[data-plan-now]");
  if (plan === null) return false;
  const shown = view.getBoundingClientRect();
  const foot = plan.querySelector<HTMLElement>("[data-plan-foot]")?.getBoundingClientRect();
  const bottom = foot === undefined ? shown.bottom : Math.min(shown.bottom, foot.top);
  return [...plan.querySelectorAll<HTMLElement>("[data-plan-row]")].some((row) => {
    const at = row.getBoundingClientRect();
    const whole = at.bottom <= bottom || at.height > bottom - shown.top;
    return at.top >= shown.top && at.top < bottom + 1 && whole;
  });
}

function undoOpenOf(live: Run): boolean {
  return live.phase === "result" && live.run?.undoable === true && live.local.undo === undefined;
}

export function restingModel(
  live: Run,
  login: string | undefined,
  toBox: () => void,
  turns: readonly string[]
): RunModel {
  const { local, plan, run } = live;
  return {
    approve: live.approve,
    asker: login,
    busy: local.busy,
    carried: undefined,
    changed: live.changed,
    corrections: turns.slice(1),
    edit: live.edit,
    edits: live.edits,
    ended: live.ended,
    failure: undefined,
    hint: undefined,
    items: run?.issues ?? NO_ITEMS,
    noteAction: undefined,
    lost: live.lost,
    note: local.note,
    phase: live.phase,
    plan,
    readable: live.readable,
    reject: live.reject,
    answer: local.answer,
    replaced: local.replaced,
    reply: local.reply,
    spoken: local.undo === undefined ? "" : statusOf(live.phase, plan, local, undefined),
    status: statusOf(live.phase, plan, local, undefined),
    steps: local.steps,
    streamed: local.streamed,
    ticks: live.ticks,
    toBox,
    toggle: live.toggle,
    undo: local.undo,
    undoRun: live.undoRun,
    undoable: run?.undoable === true,
    words: turns[0] ?? run?.words ?? "",
    worked: run?.used.working_ms,
  };
}

function EarlierTurn({
  id,
  login,
  onUndo,
  toBox,
}: {
  readonly id: string;
  readonly login: string | undefined;
  readonly onUndo: () => void;
  readonly toBox: () => void;
}): ReactNode {
  const live = useRun(id, login);
  const undoOpen = undoOpenOf(live);
  const pressed = useRef(false);
  const undone = live.local.undo !== undefined;
  useEffect(() => {
    if (live.gone || (live.ended && !undoOpen)) forgetRun(id);
  }, [id, live.ended, live.gone, undoOpen]);
  useEffect(() => {
    if (!undone || !pressed.current) return;
    pressed.current = false;
    document.querySelector<HTMLElement>(`[data-plan-earlier="${id}"]`)?.focus();
  }, [id, undone]);
  if (live.gone || live.run === undefined) return null;
  const undoRun = () => {
    pressed.current = true;
    onUndo();
    live.undoRun();
  };
  const turns = keptRun(id)?.turns ?? [];
  return <TurnView model={{ ...restingModel(live, login, toBox, turns), undoRun }} turn={id} />;
}

export function usePlanBar(input: PlanBarInput): PlanBar {
  const viewRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState("");
  const draftNow = useRef(draft);
  draftNow.current = draft;
  const [waitShown, setWaitShown] = useState(false);
  const firstShown = useRef<string | undefined>(undefined);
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
    if (viewRef.current !== null) showNewest(viewRef.current);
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
  const waits = waitShown && (phase === "landing" || local.busy !== undefined);
  if (waitShown && !waits) setWaitShown(false);

  const carryable = (): Choices | undefined => {
    if (shown?.id === undefined) return shown?.choices;
    return plan !== undefined && plan.state !== "waiting" ? undefined : live.choices;
  };

  const start = ({
    after,
    carries = false,
    choices,
    context = input.context,
    continues,
    earlier,
    from,
    key = newSendKey(),
    line,
    lostEarlier = false,
    lostPlan = false,
    lostTurn,
    turns,
    typed,
    words,
  }: Start) => {
    const ticket: Ticket = { cancelled: false, continues, key, line, typed, words };
    const named = () => (from === undefined ? continues : sentBy(from));
    const nothingCarried = (held: string | undefined) =>
      held === undefined && turns.length > 1 && words !== turns.join("\n");
    setShown({
      choices,
      context,
      earlier,
      error: undefined,
      id: undefined,
      lostEarlier: lostEarlier || (after === undefined && nothingCarried(named())),
      lostPlan,
      lostTurn,
      opened: false,
      retryKey: undefined,
      stopped: false,
      ticket,
      turns,
    });
    const send = (id: string | undefined) => {
      const go = () => startChangeRun({ context, continues: id, key, line, words }, input.login);
      if (id === undefined || from?.unstopped !== id) return go();
      ticket.unstopped = id;
      return stopChangeRun(id, input.login).then(() => {
        ticket.unstopped = undefined;
        return go();
      });
    };
    const direct = () => {
      const id = named();
      ticket.sent = { id };
      return send(id);
    };
    const asked =
      after === undefined
        ? direct()
        : after.then((stopped) => {
            const base = named();
            const held = base === undefined && !carries ? undefined : (stopped ?? base);
            ticket.sent = { id: held };
            const lost = carries && stopped === undefined && from !== undefined ? from.words : "";
            if (nothingCarried(held)) {
              setShown((current) =>
                current?.ticket === ticket ? { ...current, lostEarlier: true } : current
              );
            } else if (lost !== "" && turns.includes(lost)) {
              setShown((current) =>
                current?.ticket === ticket
                  ? { ...current, lostTurn: lost, turns: turns.filter((turn) => turn !== lost) }
                  : current
              );
            }
            return send(held);
          });
    ticket.ending = asked.then(
      async (made) => {
        if (!ticket.cancelled) return undefined;
        await stopChangeRun(made.id, input.login).catch(() => {
          ticket.unstopped = made.id;
        });
        return made.id;
      },
      () => undefined
    );
    void ticket.ending;
    asked.then(
      (made) => {
        if (ticket.cancelled) return;
        if (choices !== undefined) keepChoices(made.id, choices);
        if (input.login !== undefined) {
          keepRun({
            context,
            draft: draftNow.current,
            id: made.id,
            login: input.login,
            turns,
            typed,
          });
        }
        setShown((current) => (current?.ticket === ticket ? { ...current, id: made.id } : current));
      },
      (error: unknown) => {
        if (ticket.cancelled) return;
        if (runNotLatest(error) && ticket.sent?.id !== undefined) {
          start({
            choices,
            context,
            continues: undefined,
            earlier,
            line,
            lostEarlier: turns.length > 1 || earlier.length > 0,
            lostPlan,
            turns: [words],
            typed,
            words,
          });
          return;
        }
        const said = errorWords(error, "Dispatch could not start the change.");
        const retryKey = isRefusal(error) && !isKeyInFlight(error) ? undefined : key;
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
    const was = phase;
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
        lostPlan: was === "review",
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
      if (shown.error === undefined && !shown.stopped) return;
      setDraft("");
      start({
        after: shown.stopped ? shown.ticket.ending : undefined,
        carries: shown.stopped,
        choices: shown.choices,
        context: shown.context,
        continues: shown.ticket.continues,
        earlier: shown.earlier,
        from: shown.ticket,
        line: "do",
        lostEarlier: shown.lostEarlier,
        lostTurn: shown.lostTurn,
        turns: shown.stopped ? [...shown.turns, words] : [...shown.turns.slice(0, -1), words],
        typed: shown.ticket.typed,
        words,
      });
      return;
    }
    setDraft("");
    const turns = undoOpen ? [words] : [...shown.turns, words];
    next(
      {
        choices: carryable(),
        context: input.followsPage === true ? input.context : shown.context,
        continues: gone ? undefined : shown.id,
        line: "do",
        turns,
        words,
      },
      () => setDraft((current) => (current === "" ? words : current))
    );
  };

  const leave = (keep = false) => {
    if (shown === undefined) return;
    shown.ticket.cancelled = true;
    if (shown.id !== undefined) {
      if (!keep) forgetRun(shown.id);
      void stopChangeRun(shown.id, input.login).catch(() => undefined);
    }
    setShown(undefined);
    setDraft("");
    input.onReturn(shown.ticket.typed);
  };

  const stopBeforeItStarts = () => {
    if (shown === undefined) return;
    const { ticket } = shown;
    ticket.cancelled = true;
    setShown((current) => (current?.ticket === ticket ? { ...current, stopped: true } : current));
  };

  const open = (kept: StoredRun) => {
    setShown({
      choices: undefined,
      context: kept.context ?? input.context,
      earlier: [],
      error: undefined,
      id: kept.id,
      lostEarlier: false,
      lostPlan: false,
      opened: true,
      retryKey: undefined,
      stopped: false,
      ticket: {
        cancelled: false,
        continues: undefined,
        key: newSendKey(),
        line: "do",
        typed: kept.typed,
        words: "",
      },
      turns: kept.turns ?? [],
    });
    setDraft(kept.draft ?? "");
    toBox();
  };

  const askedOpen = useSyncExternalStore(subscribeOpenAsk, openRunAsked);
  const toOpen = askedOpen === undefined ? undefined : mine.find((kept) => kept.id === askedOpen);
  const openWanted = useRef<StoredRun | undefined>(undefined);
  openWanted.current = toOpen !== undefined && toOpen.id !== id ? toOpen : undefined;
  useEffect(() => {
    const wanted = openWanted.current;
    if (wanted === undefined) return;
    forgetOpenAsk();
    open(wanted);
  }, [askedOpen]);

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
            start({
              continues: undefined,
              earlier: [],
              line,
              turns: [words],
              typed: input.typed,
              words,
            });
          },
          step: { verb: line === "ask" ? "Ask" : "Do", words },
          words,
        }
      : undefined;
  const row = step("do");
  const chosen = input.line;
  const doLeads = row !== undefined && chosen === "do";
  const ask = doLeads || !input.asks || input.keyOrTitle ? undefined : step("ask");
  const onTop = doLeads ? row : (ask ?? (chosen === "ask" ? undefined : row));
  const unread = shown?.opened === true && shown.id !== undefined && run === undefined;
  const working =
    shown !== undefined &&
    !gone &&
    !ended &&
    !shown.stopped &&
    (phase === "working" || phase === "landing");

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): boolean => {
    if (inputMethodKey(event)) return shown !== undefined;
    if (shown === undefined) return false;
    if (event.key === "Enter" && event.shiftKey) return true;
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.repeat) return true;
      const said = draft.trim();
      const view = viewRef.current;
      if (said !== "") followUp(said);
      else if (phase === "review" && view !== null && !newestInView(view)) showNewest(view);
      else if (phase === "review") approve();
    } else if (
      event.key === "Escape" &&
      (phase === "working" || phase === "landing") &&
      draft === "" &&
      !unread
    ) {
      event.preventDefault();
      event.stopPropagation();
      leave(phase === "landing");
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
      foot: undefined,
      handOff: undefined,
      head: undefined,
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
      lead: onTop,
      marked: doLeads || (ask !== undefined && chosen === "ask"),
      onKeyDown,
      stop: undefined,
      view: undefined,
    };
  }

  const startFailed = shown.error;
  const { ticket, turns } = shown;
  const asked = ticket.words === "" ? (run?.words ?? "") : ticket.words;
  const everyTurn = turns.length > 1 ? turns.join("\n") : (run?.words ?? ticket.words);
  const shownFailure = shown.stopped
    ? {
        action: {
          label: ACTION_LABELS.continue,
          run: () =>
            start({
              after: ticket.ending,
              choices: shown.choices,
              context: shown.context,
              continues: ticket.continues,
              earlier: shown.earlier,
              from: ticket,
              line: ticket.line,
              lostEarlier: shown.lostEarlier,
              lostPlan: false,
              lostTurn: shown.lostTurn,
              turns,
              typed: ticket.typed,
              words: ticket.words,
            }),
        },
        own: true,
        text: shown.lostPlan ? PLAN_GONE_WITH_THE_STOP : STOPPED_BEFORE_CHANGES,
      }
    : startFailed !== undefined
      ? {
          own: false,
          action: {
            label: ACTION_LABELS.retry,
            run: () =>
              start({
                choices: shown.choices,
                context: shown.context,
                continues: ticket.continues,
                earlier: shown.earlier,
                from: ticket,
                key: shown.retryKey,
                line: ticket.line,
                lostEarlier: shown.lostEarlier,
                lostTurn: shown.lostTurn,
                turns,
                typed: ticket.typed,
                words: ticket.words,
              }),
          },
          text: startFailed,
        }
      : gone
        ? { action: undefined, own: false, text: "Dispatch no longer has this change." }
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
                          choices: carryable(),
                          context: shown.context,
                          continues: failure.action === "new" ? undefined : id,
                          line: ticket.line,
                          turns,
                          words:
                            failure.action === "new" ? everyTurn : (run?.words ?? ticket.words),
                        }),
                    },
              own: live.own,
              text:
                shown.lostPlan && failure.text === STOPPED_BEFORE_CHANGES
                  ? PLAN_GONE_WITH_THE_STOP
                  : failure.text,
            };
  const shownPhase: RunPhase =
    shown.stopped || startFailed !== undefined || gone ? "failure" : phase;
  const notKept = notKeptWords(live.notKept);
  const lostWords = shown.lostEarlier
    ? EARLIER_NOT_CARRIED
    : shown.lostTurn === undefined
      ? undefined
      : turnNotCarried(shown.lostTurn);
  const carried =
    lostWords === undefined
      ? notKept
      : [lostWords, notKept].filter((one) => one !== undefined).join(" ");
  const model: RunModel = {
    approve,
    asker: input.login,
    busy: local.busy,
    carried,
    changed: live.changed,
    corrections: turns.slice(1),
    edit: live.edit,
    edits: live.edits,
    ended,
    failure: shownFailure,
    hint: waits
      ? phase === "landing"
        ? WORDS_WAIT_WHILE_LANDING
        : WORDS_WAIT_WHILE_BUSY
      : undefined,
    items: run?.issues ?? NO_ITEMS,
    noteAction:
      local.stuck === "new"
        ? {
            label: ACTION_LABELS.new,
            run: () =>
              next({
                choices: carryable(),
                context: shown.context,
                continues: undefined,
                line: ticket.line,
                turns,
                words: everyTurn,
              }),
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
    answer: local.answer,
    replaced: local.replaced,
    reply: local.reply,
    status: statusOf(shownPhase, plan, local, shownFailure?.text, notKept, live.changed.size > 0),
    steps: local.steps,
    streamed: local.streamed,
    ticks: live.ticks,
    toBox,
    toggle: live.toggle,
    undo: local.undo,
    undoRun,
    undoable: run?.undoable === true,
    words: turns[0] ?? asked,
    worked: run?.used.working_ms,
  };
  const earlier = shown.earlier.map((one) => (
    <EarlierTurn id={one} key={one} login={input.login} onUndo={live.holdRead} toBox={toBox} />
  ));
  return {
    head: { issue: shown.context.issue === "" ? undefined : shown.context.issue, title: asked },
    box: {
      label: shownPhase === "question" ? "Answer, or say what to change" : "Say what to change",
      onChange: setDraft,
      placeholder: shownPhase === "question" ? ANSWER_OR_SAY : SAY_WHAT_TO_CHANGE,
      value: draft,
    },
    foot: undefined,
    handOff:
      shown.id === undefined || input.login === undefined
        ? undefined
        : () => {
            const id = shown.id as string;
            const login = input.login as string;
            const given: StoredRun = keptRun(id) ?? {
              context: shown.context,
              id,
              login,
              turns,
              typed: ticket.typed,
            };
            setShown(undefined);
            setDraft("");
            return { ...given, draft, turns };
          },
    kept: undefined,
    lead: undefined,
    marked: false,
    onKeyDown,
    stop:
      working && startFailed === undefined
        ? () => (id === undefined ? stopBeforeItStarts() : live.stop())
        : undefined,
    view: { children: earlier.length === 0 ? undefined : earlier, model, viewRef },
  };
}
