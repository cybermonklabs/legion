import { onlineManager, type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState, useSyncExternalStore } from "react";

import { ApiError, isKeyInFlight, isRefusal } from "../../../api/client";
import { goingCapabilityQuery, inboxKey, myInboxKey } from "../../../api/queries";
import { askSignInAgain } from "../../../api/query-client";
import { RUN_READS } from "../../../api/run-refresh";
import type { GoingBlockData } from "../../../api/types";
import { endedWithoutVerdict } from "../../writes/keyed-write";
import { useWrites } from "../../writes/useWrites";
import {
  type EndWords,
  endWords,
  errorWords,
  failureWords,
  reasonCode,
  signInEnded,
} from "../run-states";
import type { ValueEdits } from "./call-values";
import {
  approveHeld,
  type Choices,
  changedRows,
  choicePlan,
  choicesFit,
  choicesOn,
  type NotKept,
  reviewOf,
  setTick,
  type Ticks,
} from "./plan-review";
import type { RowEdits } from "./plan-rows";
import { resultWords } from "./result-words";
import {
  type ChangePlan,
  type ChangeRun,
  followChangeRun,
  planMovedOn,
  reviewChangePlan,
  runEnded,
  runGone,
  signInLost,
  type UndoAnswer,
  type UndoLine,
  unanswered,
  undoChangeRun,
} from "./run-api";
import { CONVERSATION_READS, runQuery } from "./run-reads";
import {
  choicesKeptAcrossReloads,
  keepChoices,
  keepChoicesAcrossReloads,
  keptChoices,
  stopChangeRun,
  subscribeKeptRuns,
} from "./run-store";
import { type RunStep, stepKind } from "./step-words";

export type RunPhase =
  | "working"
  | "review"
  | "landing"
  | "result"
  | "rejected"
  | "question"
  | "failure";

export type RunBusy = "approve" | "reject" | "undo" | "follow" | "stop";

export interface RunningStep {
  readonly label: string;
  readonly pair: string | undefined;
  readonly since: number;
}

function withoutStep(
  running: readonly RunningStep[],
  ended: { readonly label: string; readonly pair: string | undefined }
): readonly RunningStep[] {
  const at = running.findIndex((step) =>
    ended.pair === undefined ? step.label === ended.label : step.pair === ended.pair
  );
  return at === -1 ? running : running.filter((_, index) => index !== at);
}

export interface RunLocal {
  readonly answer: string | undefined;
  readonly approved: ChangePlan | undefined;
  readonly blocks: readonly GoingBlockData[];
  readonly busy: RunBusy | undefined;
  readonly id: string | undefined;
  readonly note: string | undefined;
  readonly reconnecting: boolean;
  readonly reply: string | undefined;
  readonly running: readonly RunningStep[];
  readonly steps: readonly RunStep[];
  readonly streamed: boolean;
  readonly streamedRead: string | undefined;
  readonly stuck: StuckWay | undefined;
  readonly undo: UndoAnswer | undefined;
  readonly undoUnderWay: { readonly at: number; readonly kept: number } | undefined;
  readonly writing: string | undefined;
}

const ENDED_PRESS = "dispatch.going.signInEnded.";

function endedPress(id: string | undefined): string | undefined {
  if (id === undefined) return undefined;
  try {
    return sessionStorage.getItem(`${ENDED_PRESS}${id}`) ?? undefined;
  } catch {
    return undefined;
  }
}

function keepEndedPress(id: string, words: string | undefined): void {
  try {
    if (words === undefined) sessionStorage.removeItem(`${ENDED_PRESS}${id}`);
    else sessionStorage.setItem(`${ENDED_PRESS}${id}`, words);
  } catch {
    return;
  }
}

function freshLocal(id: string | undefined): RunLocal {
  return {
    answer: undefined,
    approved: undefined,
    blocks: [],
    busy: undefined,
    id,
    note: endedPress(id),
    reconnecting: false,
    reply: undefined,
    running: [],
    steps: [],
    streamed: false,
    streamedRead: undefined,
    stuck: undefined,
    undo: undefined,
    undoUnderWay: undefined,
    writing: undefined,
  };
}

function rereadConversations(queryClient: QueryClient): void {
  void queryClient.invalidateQueries({ queryKey: [CONVERSATION_READS] });
}

export const PLAN_READ_MS = 600;

const EARLY_SHOWN_MS = 4_000;

const UNDO_UNDER_WAY =
  "Another undo of this run is already under way. Its result shows here when it ends.";

const UNDO_UNDER_WAY_LATE =
  "Another undo of this run is already under way. Press Undo again in a moment to see what it changed.";

const UNDO_UNDER_WAY_READ_MS = 1_000;

const UNDO_UNDER_WAY_MS = 20_000;

export const LANDING_READ_MS = 1000;

export const BOUND_CODES: Readonly<Record<string, true>> = {
  AGENT_LOST: true,
  CALL_BUDGET: true,
  MODEL_CALL_TIME: true,
  MODEL_CONTENT_FILTER: true,
  OUTPUT_TOKEN_BUDGET: true,
  TIME_BUDGET: true,
};

const NOTHING_CHANGED: ReadonlySet<number> = new Set();

const NO_TICKS: Ticks = {};

const NO_EDITS: RowEdits = {};

const NO_VALUES: ValueEdits = {};

const NOTHING_LOST: readonly NotKept[] = [];

const LOST_WORDS = "Lost the connection to Dispatch. Trying again…";

export const RECONNECTING_WORDS = "Reconnecting…";

const RECONNECT_SAID_MS = 2000;

const BUSY_STATUSES: ReadonlySet<number> = new Set([429, 503]);

function readFailedWords(error: unknown): string {
  if (error instanceof ApiError && BUSY_STATUSES.has(error.status)) {
    return "Dispatch is busy. Trying again…";
  }
  return isRefusal(error) ? "Dispatch refused to show this change. Trying again…" : LOST_WORDS;
}

export type StuckWay = "leave" | "new";

interface Refusal {
  readonly ended: string;
  readonly endedUnknown: string;
  readonly ownWords: boolean;
  readonly signIn: { readonly way: StuckWay; readonly words: string } | undefined;
  readonly silent: string;
  readonly unanswered: string;
}

const APPROVAL: Refusal = {
  ended:
    "Your approval was not saved because your sign-in had ended. Nothing was changed. Approve again.",
  endedUnknown:
    "Your sign-in ended before Dispatch answered your approval. It is not known whether anything was changed. Sign in again to see.",
  ownWords: true,
  signIn: {
    way: "new",
    words:
      "This plan can no longer be approved with your present sign-in. Start over to plan it again.",
  },
  silent: "The approval did not reach Dispatch.",
  unanswered:
    "Dispatch did not answer the approval. Approve again: Dispatch makes each change only once.",
};

const REJECTION: Refusal = {
  ended:
    "Your discard was not saved because your sign-in had ended. Nothing was changed. Discard again.",
  endedUnknown:
    "Your sign-in ended before Dispatch answered your discard. It is not known whether anything was changed. Sign in again to see.",
  ownWords: false,
  signIn: {
    way: "leave",
    words:
      "This plan can no longer be discarded with your present sign-in. Leave this run and nothing changes.",
  },
  silent: "The discard did not reach Dispatch.",
  unanswered: "Dispatch did not answer the discard. Discard again.",
};

const UNDO: Refusal = {
  ended: "Your undo was not saved because your sign-in had ended. Nothing was undone. Undo again.",
  endedUnknown:
    "Your sign-in ended before Dispatch answered your undo. It is not known whether anything was undone. Sign in again to see.",
  ownWords: false,
  signIn: undefined,
  silent: "The undo did not reach Dispatch.",
  unanswered: "Dispatch did not answer the undo.",
};

function refusalWords(error: unknown, refusal: Refusal): string {
  return unanswered(error) ? refusal.unanswered : errorWords(error, refusal.silent);
}

export interface Phase {
  readonly ended: boolean;
  readonly failure: EndWords | undefined;
  readonly own: boolean;
  readonly phase: RunPhase;
}

const PERSON_STOP = "STOPPED";

export const STOPPED_BEFORE_CHANGES = "Stopped · nothing was changed";

export const STOPPED = "Stopped";

export const GONE_ONE = "Dispatch can no longer show this.";

export const GONE_SEVERAL = "Dispatch can no longer show these earlier requests.";

const HIDDEN_PLAN: EndWords = {
  action: "new",
  continueInDeep: false,
  noModel: false,
  text: "Dispatch can no longer show this plan: an item in it was deleted, or you can no longer see it.",
};

export function phaseOf(run: ChangeRun | undefined): Phase {
  if (run === undefined) return { ended: false, failure: undefined, own: false, phase: "working" };
  const ended = runEnded(run.state);
  const plan = run.plan;
  if (!ended) {
    if (run.state === "waiting" && plan === undefined) {
      return { ended, failure: HIDDEN_PLAN, own: false, phase: "failure" };
    }
    const phase =
      plan?.state === "waiting" ? "review" : plan?.state === "approved" ? "landing" : "working";
    return { ended, failure: undefined, own: false, phase };
  }
  const state = run.state;
  const reason = run.stop_reason ?? "";
  const code = reasonCode(reason);
  const made =
    (plan === undefined && (run.undoable || (run.reversals ?? []).length > 0)) ||
    (plan?.rows ?? []).some((row) => row.state === "done");
  if (plan?.state === "rejected" || (state === "stopped" && code === "PLAN_REJECTED")) {
    return { ended, failure: undefined, own: false, phase: made ? "result" : "rejected" };
  }
  const own = state === "stopped" && code === PERSON_STOP;
  const ending =
    state === "done"
      ? undefined
      : state === "failed"
        ? failureWords(reason)
        : endWords(
            BOUND_CODES[code] === true ? "stopped_bound" : "stopped_person",
            reason,
            run.level,
            plan !== undefined && signInEnded(reason) ? resultWords(plan) : ""
          );
  const failure =
    own && !made && ending !== undefined
      ? { ...ending, text: plan === undefined ? STOPPED : STOPPED_BEFORE_CHANGES }
      : ending;
  if (made || (plan !== undefined && (plan.state === "done" || plan.state === "approved"))) {
    return { ended, failure, own, phase: "result" };
  }
  if (state === "done") return { ended, failure: undefined, own: false, phase: "question" };
  return { ended, failure, own, phase: "failure" };
}

const FAILURE_KEPT_MS = 7 * 24 * 60 * 60 * 1000;

export type FailureKept = "expired" | "kept" | undefined;

export function failureKept(run: ChangeRun | undefined): FailureKept {
  if (run === undefined) return undefined;
  const { ended, own, phase } = phaseOf(run);
  if (!ended || own || phase !== "failure") return undefined;
  const failedAt = Date.parse(run.finished_at ?? run.created_at);
  return Date.now() - failedAt < FAILURE_KEPT_MS ? "kept" : "expired";
}

function changedOf(plan: ChangePlan | undefined, approved: ChangePlan | undefined) {
  if (plan?.state !== "waiting") return NOTHING_CHANGED;
  const rows = plan.rows ?? [];
  const moved =
    approved !== undefined && approved.plan === plan.plan && approved.version !== plan.version
      ? changedRows(approved, plan)
      : NOTHING_CHANGED;
  const returned = rows.some((row) => row.state === "approved")
    ? rows.filter((row) => row.state === "waiting").map((row) => row.row)
    : [];
  const carried = rows
    .filter((row) => row.state === "waiting" && row.changed_since_approval === true)
    .map((row) => row.row);
  const more = [...returned, ...carried];
  return more.length === 0 ? moved : new Set([...moved, ...more]);
}

function lineKey(line: UndoLine): string {
  return `${line.plan}:${line.row}`;
}

export function undoShown(
  run: ChangeRun | undefined,
  answer: UndoAnswer | undefined
): UndoAnswer | undefined {
  const stored = run?.reversals ?? [];
  if (answer === undefined && stored.length === 0) return undefined;
  const kept = new Set(stored.map(lineKey));
  const fresh = (answer?.lines ?? []).filter((line) => !kept.has(lineKey(line)));
  return { lines: [...stored, ...fresh], run: answer?.run ?? run?.id ?? "" };
}

export interface Ended {
  readonly replaced: boolean;
  readonly undoable: boolean;
}

export interface Run extends Phase {
  readonly approve: () => void;
  readonly changed: ReadonlySet<number>;
  readonly choices: Choices | undefined;
  readonly edit: (row: number, field: string, words: string) => void;
  readonly editValue: (row: number, name: string, value: unknown) => void;
  readonly edits: RowEdits;
  readonly endBeforeNext: () => Promise<Ended | undefined>;
  readonly fresh: boolean;
  readonly gone: boolean;
  readonly holdRead: () => void;
  readonly local: RunLocal;
  readonly lost: string | undefined;
  readonly reading: boolean;
  readonly notKept: readonly NotKept[];
  readonly patch: (change: (current: RunLocal) => Partial<RunLocal>) => void;
  readonly plan: ChangePlan | undefined;
  readonly pressedEarly: boolean;
  readonly readable: boolean;
  readonly reject: () => void;
  readonly reply: string | undefined;
  readonly reread: () => void;
  readonly run: ChangeRun | undefined;
  readonly stop: () => void;
  readonly ticks: Ticks;
  readonly toggle: (row: number, tick: boolean) => void;
  readonly undo: UndoAnswer | undefined;
  readonly undoRun: () => void;
  readonly values: ValueEdits;
  readonly waitsForChanges: boolean;
}

function subscribeOnline(listener: () => void): () => void {
  return onlineManager.subscribe(listener);
}

function isOnline(): boolean {
  return onlineManager.isOnline();
}

function subscribeNothing(): () => void {
  return () => undefined;
}

function onlineUnasked(): boolean {
  return true;
}

export interface RunRead {
  readonly fresh: boolean;
  readonly gone: boolean;
  readonly lost: string | undefined;
  readonly reading: boolean;
  readonly run: ChangeRun | undefined;
}

function goneLocal(local: RunLocal): RunLocal {
  return {
    ...local,
    answer: undefined,
    blocks: [],
    reply: undefined,
    running: [],
    steps: [],
    writing: undefined,
  };
}

export function useRunRead(id: string | undefined): RunRead {
  const read = useQuery({
    ...runQuery(id ?? ""),
    enabled: id !== undefined,
    refetchInterval: (query) => {
      const seen = query.state.data;
      return seen !== undefined && !runEnded(seen.state) && seen.plan?.state === "approved"
        ? LANDING_READ_MS
        : false;
    },
  });
  const online = useSyncExternalStore(
    id === undefined ? subscribeNothing : subscribeOnline,
    id === undefined ? onlineUnasked : isOnline
  );
  const gone = id !== undefined && read.isError && runGone(read.error);
  return {
    fresh: read.isFetchedAfterMount,
    gone,
    lost:
      id === undefined || gone
        ? undefined
        : read.failureCount > 0
          ? readFailedWords(read.failureReason)
          : online
            ? undefined
            : LOST_WORDS,
    reading: id !== undefined && read.isFetching,
    run: id === undefined ? undefined : read.data,
  };
}

export function useRun(id: string | undefined, login: string | undefined): Run {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const [held, setLocal] = useState<RunLocal>(() => freshLocal(id));
  let local = held;
  if (held.id !== id) {
    local = freshLocal(id);
    setLocal(local);
  }
  const patchOf = (forId: string, change: (current: RunLocal) => Partial<RunLocal>) =>
    setLocal((current) => (current.id === forId ? { ...current, ...change(current) } : current));

  const { fresh, gone, lost, reading, run } = useRunRead(id);
  const [following, setFollowing] = useState(() => ({ id }));
  let stream = following;
  if (following.id !== id) {
    stream = { id };
    setFollowing(stream);
  }

  useEffect(() => {
    const { id } = stream;
    if (id === undefined) return;
    const controller = new AbortController();
    const key = [RUN_READS, id];
    const invalidate = () => void queryClient.invalidateQueries({ exact: true, queryKey: key });
    const reread = () => {
      const joins =
        queryClient.getQueryData(key) === undefined &&
        queryClient.isFetching({ exact: true, queryKey: key }) > 0;
      if (!joins) {
        invalidate();
        return;
      }
      void queryClient
        .refetchQueries({ exact: true, queryKey: key }, { cancelRefetch: false })
        .then(invalidate);
    };
    const update = (change: (current: RunLocal) => Partial<RunLocal>) =>
      setLocal((current) => (current.id === id ? { ...current, ...change(current) } : current));
    let slow: ReturnType<typeof setTimeout> | undefined;
    let said = false;
    const sayReconnecting = (now: boolean) => {
      said = now;
      update(() => ({ reconnecting: now }));
    };
    void followChangeRun(
      id,
      (event) => {
        switch (event.kind) {
          case "call":
            update((current) =>
              event.running
                ? {
                    running: [
                      ...current.running,
                      { label: event.label, pair: event.pair, since: Date.now() },
                    ],
                  }
                : {
                    running: withoutStep(current.running, event),
                    steps: [
                      ...current.steps,
                      {
                        count: event.count,
                        failed: event.failed,
                        kind: stepKind(event.label, event.sort),
                        label: event.label,
                        noun: event.noun,
                      },
                    ],
                  }
            );
            return;
          case "reply":
            update(() => ({
              ...(event.beforePlan ? { answer: event.text } : { reply: event.text }),
              writing: undefined,
            }));
            return;
          case "text":
            update((current) => ({ writing: `${current.writing ?? ""}${event.text}` }));
            return;
          case "block":
            update((current) => ({ blocks: [...current.blocks, event.block] }));
            return;
          case "replace":
            update(() =>
              event.blocks
                ? { answer: undefined, blocks: [], reply: undefined, writing: undefined }
                : { writing: undefined }
            );
            return;
          case "end":
            update(() => ({ streamed: true }));
            reread();
            rereadConversations(queryClient);
            return;
          case "plan":
            reread();
            rereadConversations(queryClient);
            return;
          default:
            reread();
        }
      },
      controller.signal,
      async () => {
        try {
          const answer = await queryClient.fetchQuery({ ...runQuery(id), staleTime: 0 });
          return runEnded(answer.state);
        } catch (error) {
          return runGone(error);
        }
      },
      (away) => {
        clearTimeout(slow);
        if (away) slow = setTimeout(() => sayReconnecting(true), RECONNECT_SAID_MS);
        else if (said) sayReconnecting(false);
      }
    ).catch(() => undefined);
    return () => {
      controller.abort();
      clearTimeout(slow);
      if (said) sayReconnecting(false);
    };
  }, [queryClient, stream]);

  const endedReply = run !== undefined && runEnded(run.state) ? (run.reply ?? "") : undefined;
  useEffect(() => {
    if (id === undefined || !local.streamed || endedReply === undefined) return;
    if (local.streamedRead === endedReply) return;
    if (local.streamedRead === undefined) {
      setLocal((current) =>
        current.id === id ? { ...current, streamedRead: endedReply } : current
      );
      return;
    }
    setLocal((current) =>
      current.id === id
        ? {
            ...current,
            answer: undefined,
            blocks: [],
            reply: undefined,
            running: [],
            steps: [],
            streamed: false,
            streamedRead: undefined,
            writing: undefined,
          }
        : current
    );
    setFollowing({ id });
  }, [endedReply, id, local.streamed, local.streamedRead]);

  const phase = phaseOf(run);
  const plan = run?.plan;
  const rows = plan?.rows ?? [];
  const queued = phase.phase === "landing" && run?.state === "queued" && plan?.state === "approved";
  const capability = useQuery({ ...goingCapabilityQuery(), enabled: queued });
  const waitsForChanges = queued && capability.data?.can_change === false;
  const stored = useSyncExternalStore(subscribeKeptRuns, () => keptChoices(id));
  const choices = useMemo(
    () => choicesOn(stored ?? choicesKeptAcrossReloads(login, id, plan), plan),
    [id, login, stored, plan]
  );
  useEffect(() => {
    if (id !== undefined && choices !== undefined) keepChoices(id, choices);
  }, [choices, id]);
  const waiting = plan?.state === "waiting";
  useEffect(() => {
    if (id !== undefined && waiting) keepChoicesAcrossReloads(login, id, choices);
  }, [choices, id, login, waiting]);
  const fits = choices !== undefined && plan !== undefined && choicesFit(choices, plan);
  const ticks = fits ? choices.ticks : NO_TICKS;
  const edits = fits ? choices.edits : NO_EDITS;
  const values = fits ? choices.values : NO_VALUES;
  const choose = (change: (now: Choices) => Partial<Choices>) => {
    if (id === undefined || plan === undefined || local.busy === "approve") return;
    const now: Choices = fits
      ? choices
      : {
          edits: NO_EDITS,
          notKept: NOTHING_LOST,
          on: choicePlan(plan),
          ticks: NO_TICKS,
          values: NO_VALUES,
        };
    keepChoices(id, { ...now, ...change(now) });
  };
  const reread = () => {
    if (id === undefined) return;
    void queryClient.invalidateQueries({ exact: true, queryKey: [RUN_READS, id] });
    rereadConversations(queryClient);
  };
  const planKey =
    id === undefined || plan?.state !== "waiting"
      ? undefined
      : `${id}:${plan.plan}:${plan.version}`;
  const [readKey, setReadKey] = useState<string | undefined>(undefined);
  const [readFrom, setReadFrom] = useState(0);
  useEffect(() => {
    if (planKey === undefined || readFrom < 0) return;
    const timer = setTimeout(() => setReadKey(planKey), PLAN_READ_MS);
    return () => clearTimeout(timer);
  }, [planKey, readFrom]);
  const readable = planKey !== undefined && readKey === planKey;
  const [early, setEarly] = useState<{ readonly key: string } | undefined>(undefined);
  useEffect(() => {
    if (early === undefined) return;
    const timer = setTimeout(() => setEarly(undefined), EARLY_SHOWN_MS);
    return () => clearTimeout(timer);
  }, [early]);

  const failedWith = (forId: string, refusal: Refusal) => (error: unknown) => {
    if (signInLost(error)) {
      const note = endedWithoutVerdict(error) ? refusal.endedUnknown : refusal.ended;
      keepEndedPress(forId, note);
      void askSignInAgain(queryClient);
      patchOf(forId, () => ({ busy: undefined, note }));
      return;
    }
    patchOf(forId, () => ({ busy: undefined, note: refusalWords(error, refusal) }));
    reread();
  };

  const pressed = (forId: string) => {
    keepEndedPress(forId, undefined);
  };

  const planAnswered = () => {
    void queryClient.invalidateQueries({ queryKey: myInboxKey });
    void queryClient.invalidateQueries({ queryKey: inboxKey });
    reread();
  };

  const reviewFailed = (forId: string, sent: ChangePlan, refusal: Refusal) => (error: unknown) => {
    if (signInLost(error) || !planMovedOn(error)) {
      failedWith(forId, refusal)(error);
      return;
    }
    const told = (moved: boolean) =>
      patchOf(forId, () => ({
        busy: undefined,
        note: moved
          ? undefined
          : refusal.ownWords
            ? errorWords(error, refusal.signIn?.words ?? refusal.silent)
            : (refusal.signIn?.words ?? refusalWords(error, refusal)),
        stuck: moved ? undefined : (refusal.signIn?.way ?? "leave"),
      }));
    queryClient.fetchQuery({ ...runQuery(forId), staleTime: 0 }).then(
      (fresh) =>
        told(
          fresh.plan?.plan !== sent.plan ||
            fresh.plan.version !== sent.version ||
            fresh.plan.state !== "waiting"
        ),
      () => told(false)
    );
  };

  const approve = () => {
    if (id === undefined || plan?.state !== "waiting" || local.busy !== undefined) return;
    if (approveHeld(rows, ticks, edits, values) !== undefined) return;
    if (!readable) {
      if (planKey !== undefined) setEarly({ key: planKey });
      return;
    }
    setEarly(undefined);
    const shownPlan = plan;
    pressed(id);
    patchOf(id, () => ({
      approved: shownPlan,
      busy: "approve",
      note: undefined,
      stuck: undefined,
    }));
    reviewChangePlan(writes, id, reviewOf(plan, ticks, edits, values)).then(
      (next) => {
        if (next !== null) {
          queryClient.setQueryData<ChangeRun>([RUN_READS, id], (old) =>
            old?.plan?.state === "waiting" &&
            old.plan.plan === shownPlan.plan &&
            old.plan.version === shownPlan.version
              ? { ...old, plan: next }
              : old
          );
        }
        patchOf(id, () => ({ busy: undefined }));
        planAnswered();
      },
      reviewFailed(id, shownPlan, APPROVAL)
    );
  };

  const stop = () => {
    if (id === undefined || phase.ended || local.busy === "stop") return;
    const waited = plan?.state === "waiting";
    patchOf(id, () => ({ busy: "stop", note: undefined }));
    stopChangeRun(id, login).then(
      () => {
        patchOf(id, () => ({ busy: undefined }));
        if (waited) planAnswered();
        else reread();
      },
      (error: unknown) => {
        patchOf(id, () => ({
          busy: undefined,
          note: errorWords(error, "Dispatch did not answer the stop. Press Stop again."),
        }));
        reread();
      }
    );
  };

  const reject = () => {
    if (id === undefined || plan?.state !== "waiting" || local.busy !== undefined) return;
    const shownPlan = plan;
    pressed(id);
    patchOf(id, () => ({ busy: "reject", note: undefined, stuck: undefined }));
    reviewChangePlan(writes, id, {
      decision: "reject",
      plan: plan.plan,
      version: plan.version,
    }).then(
      () => {
        patchOf(id, () => ({ busy: undefined }));
        planAnswered();
      },
      reviewFailed(id, shownPlan, REJECTION)
    );
  };

  const underWay = local.undoUnderWay;
  const keptNow = run?.reversals?.length ?? 0;
  const undoableNow = run?.undoable === true;
  useEffect(() => {
    if (id === undefined || underWay === undefined) return;
    const grown = keptNow > underWay.kept;
    const settle = (note: string | undefined) =>
      setLocal((current) =>
        current.id === id && current.undoUnderWay === underWay
          ? { ...current, note, undoUnderWay: undefined }
          : current
      );
    const left = underWay.at + UNDO_UNDER_WAY_MS - Date.now();
    if ((grown && !undoableNow) || left <= 0) {
      settle(grown ? undefined : UNDO_UNDER_WAY_LATE);
      return;
    }
    if (grown) {
      setLocal((current) =>
        current.id === id && current.undoUnderWay === underWay
          ? { ...current, note: undefined }
          : current
      );
    }
    const reads = setInterval(
      () => void queryClient.invalidateQueries({ exact: true, queryKey: [RUN_READS, id] }),
      UNDO_UNDER_WAY_READ_MS
    );
    const late = setTimeout(() => settle(grown ? undefined : UNDO_UNDER_WAY_LATE), left);
    return () => {
      clearInterval(reads);
      clearTimeout(late);
    };
  }, [id, keptNow, queryClient, underWay, undoableNow]);

  const undoRun = () => {
    if (id === undefined || local.busy !== undefined) return;
    const forId = id;
    const kept = run?.reversals?.length ?? 0;
    let elsewhere = false;
    pressed(forId);
    patchOf(forId, () => ({ busy: "undo", note: undefined, undoUnderWay: undefined }));
    undoChangeRun(writes, forId, () => {
      elsewhere = true;
    }).then(
      (answer) => {
        patchOf(forId, () => ({
          busy: undefined,
          undo: answer ?? { lines: [], run: forId },
        }));
        reread();
      },
      (error: unknown) => {
        if (isKeyInFlight(error) || (elsewhere && unanswered(error))) {
          patchOf(forId, () => ({
            busy: undefined,
            note: UNDO_UNDER_WAY,
            undoUnderWay: { at: Date.now(), kept },
          }));
          return;
        }
        failedWith(forId, UNDO)(error);
      }
    );
  };

  const endBeforeNext = (): Promise<Ended | undefined> => {
    if (id === undefined) return Promise.resolve({ replaced: false, undoable: false });
    const forId = id;
    patchOf(forId, () => ({ busy: "follow", note: undefined }));
    if (gone) return Promise.resolve({ replaced: false, undoable: false });
    if (phase.ended) return Promise.resolve({ replaced: false, undoable: run?.undoable === true });
    const readEnded = (ended: ChangeRun | undefined): Ended => ({
      replaced: ended?.state === "stopped" && ended.undoable !== true,
      undoable: ended?.undoable === true,
    });
    return stopChangeRun(forId, login, "superseded").then(readEnded, (error: unknown) => {
      patchOf(forId, () => ({
        busy: undefined,
        note: errorWords(error, "Dispatch could not end the change before the next one."),
      }));
      reread();
      return undefined;
    });
  };

  const reply = local.reply ?? (run?.reply === "" ? undefined : run?.reply);

  return {
    ...phase,
    approve,
    changed: changedOf(plan, local.approved),
    choices,
    edit: (at, field, words) =>
      choose((now) => ({ edits: { ...now.edits, [at]: { ...now.edits[at], [field]: words } } })),
    editValue: (at, name, value) =>
      choose((now) => ({ values: { ...now.values, [at]: { ...now.values[at], [name]: value } } })),
    edits,
    endBeforeNext,
    fresh,
    gone,
    holdRead: () => {
      setReadKey(undefined);
      setReadFrom((count) => count + 1);
    },
    local: gone ? goneLocal(local) : local,
    lost,
    notKept: fits ? choices.notKept : NOTHING_LOST,
    patch: (change) => {
      if (id !== undefined) patchOf(id, change);
    },
    plan: gone ? undefined : plan,
    pressedEarly: early !== undefined && early.key === planKey,
    readable,
    reading,
    reject,
    reply: gone || reply === local.answer ? undefined : reply,
    reread,
    run,
    stop,
    ticks,
    toggle: (at, tick) => choose((now) => ({ ticks: setTick(rows, now.ticks, at, tick) })),
    undo: undoShown(run, local.undo),
    undoRun,
    values,
    waitsForChanges,
  };
}
