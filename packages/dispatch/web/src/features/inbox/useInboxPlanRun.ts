import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { ApiError } from "../../api/client";
import {
  type RunBusy,
  type RunModel,
  type RunPhase,
  resultWords,
} from "../going/plan-card/PlanCard";
import {
  approveHeld,
  changedRows,
  reviewOf,
  setTick,
  type Ticks,
} from "../going/plan-card/plan-review";
import { planCount, type TitleEdits } from "../going/plan-card/plan-rows";
import {
  type ChangePlan,
  type ChangeRun,
  planMovedOn,
  readChangeRun,
  reviewChangePlan,
  runEnded,
  type UndoAnswer,
  undoChangeRun,
} from "../going/plan-card/run-api";
import { endWords, failureWords, reasonCode } from "../going/run-states";
import { useWrites } from "../writes/write-store";
import { type WaitingPlan, waitingPlansKey } from "./waiting-plans";

export const LANDING_REREAD_MS = 1_000;

const BOUND_CODES: Readonly<Record<string, true>> = {
  CALL_BUDGET: true,
  MODEL_CONTENT_FILTER: true,
  OUTPUT_TOKEN_BUDGET: true,
  TIME_BUDGET: true,
};

interface Local {
  readonly busy: RunBusy | undefined;
  readonly changed: ReadonlySet<number>;
  readonly edits: TitleEdits;
  readonly note: string | undefined;
  readonly ticks: Ticks;
  readonly undo: UndoAnswer | undefined;
}

const FRESH: Local = {
  busy: undefined,
  changed: new Set(),
  edits: {},
  note: undefined,
  ticks: {},
  undo: undefined,
};
const NEEDS_SIGN_IN = "RUN_NEEDS_PERSON_CREDENTIAL";

function errorWords(error: unknown, whenSilent: string): string {
  if (!(error instanceof ApiError)) return whenSilent;
  if (error.code === NEEDS_SIGN_IN) return "Changes need your own sign-in in this browser.";
  const message = error.message.trim();
  if (message === "") return whenSilent;
  const sentence = `${message.charAt(0).toUpperCase()}${message.slice(1)}`;
  return /[.!?]$/u.test(sentence) ? sentence : `${sentence}.`;
}

interface Phase {
  readonly failure: string | undefined;
  readonly phase: RunPhase;
}

function phaseOf(run: ChangeRun | undefined): Phase {
  if (run === undefined) return { failure: undefined, phase: "working" };
  const plan = run.plan;
  if (!runEnded(run.state)) {
    const phase =
      plan?.state === "waiting" ? "review" : plan?.state === "approved" ? "landing" : "working";
    return { failure: undefined, phase };
  }
  const reason = run.stop_reason ?? "";
  const code = reasonCode(reason);
  if (plan?.state === "rejected" || (run.state === "stopped" && code === "PLAN_REJECTED")) {
    return { failure: undefined, phase: "rejected" };
  }
  if (plan !== undefined && (plan.state === "done" || plan.state === "approved")) {
    return { failure: undefined, phase: "result" };
  }
  if (run.state === "done") return { failure: undefined, phase: "question" };
  const words =
    run.state === "failed"
      ? failureWords(reason)
      : endWords(
          BOUND_CODES[code] === true ? "stopped_bound" : "stopped_person",
          reason,
          run.level,
          ""
        );
  return { failure: words?.text, phase: "failure" };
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
      return "";
    case "failure":
      return failure ?? "";
  }
}

export function useInboxPlanRun(waiting: WaitingPlan, toBox: () => void): RunModel {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const id = waiting.run;
  const key = ["going-run", id];
  const [local, setLocal] = useState<Local>(FRESH);
  const patch = (change: Partial<Local>) => setLocal((current) => ({ ...current, ...change }));
  const read = useQuery({
    queryFn: ({ signal }) => readChangeRun(id, signal),
    queryKey: key,
    refetchInterval: (query) => {
      const run = query.state.data;
      return run !== undefined && !runEnded(run.state) && run.plan?.state !== "waiting"
        ? LANDING_REREAD_MS
        : false;
    },
    retry: false,
  });
  const run = read.data;
  const plan = run?.plan;
  const rows = plan?.rows ?? [];
  const settled = () => {
    void queryClient.invalidateQueries({ queryKey: waitingPlansKey });
    void queryClient.invalidateQueries({ exact: true, queryKey: key });
  };
  const failedWith = (whenSilent: string) => (error: unknown) => {
    patch({
      busy: undefined,
      note: planMovedOn(error) ? undefined : errorWords(error, whenSilent),
    });
    settled();
  };

  const approve = () => {
    if (plan?.state !== "waiting" || local.busy !== undefined) return;
    if (approveHeld(rows, local.ticks, local.edits) !== undefined) return;
    const shown = plan;
    patch({ busy: "approve", note: undefined });
    reviewChangePlan(writes, id, reviewOf(shown, local.ticks, local.edits)).then((next) => {
      const again = next?.state === "waiting";
      patch({
        busy: undefined,
        changed: again && next !== null ? changedRows(shown, next) : new Set(),
      });
      if (again) {
        queryClient.setQueryData<ChangeRun>(key, (old) =>
          old === undefined ? old : { ...old, plan: next }
        );
      }
      settled();
    }, failedWith("The approval did not reach Dispatch."));
  };

  const reject = () => {
    if (plan?.state !== "waiting" || local.busy !== undefined) return;
    patch({ busy: "reject", note: undefined });
    reviewChangePlan(writes, id, {
      decision: "reject",
      plan: plan.plan,
      version: plan.version,
    }).then(() => {
      patch({ busy: undefined });
      settled();
    }, failedWith("The rejection did not reach Dispatch."));
  };

  const undoRun = () => {
    if (local.busy !== undefined) return;
    patch({ busy: "undo", note: undefined });
    undoChangeRun(writes, id).then((answer) => {
      patch({ busy: undefined, undo: answer ?? { lines: [], run: id } });
      settled();
    }, failedWith("The undo did not reach Dispatch."));
  };

  const shown = read.isError
    ? { failure: "Dispatch could not read this plan.", phase: "failure" as const }
    : phaseOf(run);
  return {
    approve,
    busy: local.busy,
    changed: local.changed,
    editTitle: (at, title) => patch({ edits: { ...local.edits, [at]: title } }),
    edits: local.edits,
    ended: run !== undefined && runEnded(run.state),
    failure: shown.failure === undefined ? undefined : { action: undefined, text: shown.failure },
    note: local.note,
    phase: shown.phase,
    plan,
    reject,
    reply: undefined,
    status: statusOf(shown.phase, plan, local, shown.failure),
    steps: [],
    ticks: local.ticks,
    toBox,
    toggle: (at, tick) => patch({ ticks: setTick(rows, local.ticks, at, tick) }),
    undo: local.undo,
    undoRun,
    undoable: run?.undoable === true,
    words: run?.words ?? waiting.title,
  };
}
