import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { ApiError } from "../../../api/client";
import { useWrites } from "../../writes/write-store";
import { type EndWords, endWords, failureWords, reasonCode } from "../run-states";
import type { RunBusy, RunPhase } from "./PlanCard";
import { approveHeld, changedRows, reviewOf, setTick, type Ticks } from "./plan-review";
import type { RowEdits } from "./plan-rows";
import {
  type ChangePlan,
  type ChangeRun,
  followChangeRun,
  planMovedOn,
  readChangeRun,
  reviewChangePlan,
  runEnded,
  stopChangeRun,
  type UndoAnswer,
  undoChangeRun,
} from "./run-api";

export interface RunLocal {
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

function freshLocal(id: string | undefined): RunLocal {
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

export function errorWords(error: unknown, whenSilent: string): string {
  if (!(error instanceof ApiError)) return whenSilent;
  if (error.code === NEEDS_SIGN_IN) return "Changes need your own sign-in in this browser.";
  const message = error.message.trim();
  if (message === "") return whenSilent;
  const sentence = `${message.charAt(0).toUpperCase()}${message.slice(1)}`;
  return /[.!?]$/u.test(sentence) ? sentence : `${sentence}.`;
}

export interface Phase {
  readonly ended: boolean;
  readonly failure: EndWords | undefined;
  readonly phase: RunPhase;
}

export function phaseOf(run: ChangeRun | undefined, local: RunLocal): Phase {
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

export interface Run extends Phase {
  readonly approve: () => void;
  readonly edit: (row: number, words: string) => void;
  readonly endBeforeNext: () => Promise<boolean>;
  readonly local: RunLocal;
  readonly patch: (change: (current: RunLocal) => Partial<RunLocal>) => void;
  readonly plan: ChangePlan | undefined;
  readonly readFailed: boolean;
  readonly reject: () => void;
  readonly reread: () => void;
  readonly run: ChangeRun | undefined;
  readonly toggle: (row: number, tick: boolean) => void;
  readonly undoRun: () => void;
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
    const update = (change: (current: RunLocal) => Partial<RunLocal>) =>
      setLocal((current) => (current.id === id ? { ...current, ...change(current) } : current));
    void followChangeRun(
      id,
      (event) => {
        switch (event.kind) {
          case "call":
            update((current) => ({ steps: [...current.steps, event.label] }));
            return;
          case "reply":
            update(() => ({ reply: event.text }));
            return;
          case "end":
            update(() => ({ end: { reason: event.reason, state: event.state } }));
            reread();
            return;
          default:
            reread();
        }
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

  const phase = phaseOf(run, local);
  const readFailed = id !== undefined && read.isError;
  const plan = run?.plan;
  const rows = plan?.rows ?? [];
  const reread = () => {
    if (id !== undefined)
      void queryClient.invalidateQueries({ exact: true, queryKey: ["going-run", id] });
  };

  const failedWith = (forId: string, whenSilent: string) => (error: unknown) => {
    patchOf(forId, () => ({
      busy: undefined,
      note: planMovedOn(error) ? undefined : errorWords(error, whenSilent),
    }));
    reread();
  };

  const approve = () => {
    if (id === undefined || plan?.state !== "waiting" || local.busy !== undefined) return;
    if (approveHeld(rows, local.ticks, local.edits) !== undefined) return;
    const shownPlan = plan;
    patchOf(id, () => ({ busy: "approve", note: undefined }));
    reviewChangePlan(writes, id, reviewOf(plan, local.ticks, local.edits)).then(
      (next) => {
        const again = next?.state === "waiting";
        patchOf(id, () => ({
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
    patchOf(id, () => ({ busy: "reject", note: undefined }));
    reviewChangePlan(writes, id, {
      decision: "reject",
      plan: plan.plan,
      version: plan.version,
    }).then(
      () => {
        patchOf(id, () => ({ busy: undefined }));
        reread();
      },
      failedWith(id, "The rejection did not reach Dispatch.")
    );
  };

  const undoRun = () => {
    if (id === undefined || local.busy !== undefined) return;
    patchOf(id, () => ({ busy: "undo", note: undefined }));
    undoChangeRun(writes, id).then(
      (answer) => {
        patchOf(id, () => ({ busy: undefined, undo: answer ?? { lines: [], run: id } }));
        reread();
      },
      failedWith(id, "The undo did not reach Dispatch.")
    );
  };

  const endBeforeNext = (): Promise<boolean> => {
    if (id === undefined) return Promise.resolve(true);
    const ending =
      phase.phase === "review" && plan !== undefined
        ? reviewChangePlan(writes, id, {
            decision: "reject",
            plan: plan.plan,
            version: plan.version,
          })
        : phase.ended || readFailed
          ? Promise.resolve()
          : stopChangeRun(id, login);
    patchOf(id, () => ({ busy: "follow", note: undefined }));
    return ending.then(
      () => true,
      (error: unknown) => {
        failedWith(id, "Dispatch could not end the change before the next one.")(error);
        return false;
      }
    );
  };

  return {
    ...phase,
    approve,
    edit: (at, words) => {
      if (id !== undefined)
        patchOf(id, (current) => ({ edits: { ...current.edits, [at]: words } }));
    },
    endBeforeNext,
    local,
    patch: (change) => {
      if (id !== undefined) patchOf(id, change);
    },
    plan,
    readFailed,
    reject,
    reread,
    run,
    toggle: (at, tick) => {
      if (id !== undefined)
        patchOf(id, (current) => ({ ticks: setTick(rows, current.ticks, at, tick) }));
    },
    undoRun,
  };
}
