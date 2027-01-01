import { sleep } from "@legion/contracts/dispatch-api-constants";
import type {
  GoingPlan,
  GoingPlanRow,
  GoingPlanValue,
  GoingReviewInput,
  GoingRunWithPlan,
  Undo,
  UndoLine,
} from "@legion/contracts/dispatch-api-v2";

import { ApiError, api, isRefusal, type WriteMethod, writeRequest } from "../../../api/client";
import { readEventStream, type StreamEvent } from "../../../api/event-stream";
import type { GoingBlockData } from "../../../api/types";
import { ACTION_BOUND_MS } from "../../../components/focus-place";
import { SignInEndedError, WriteBoundError } from "../../writes/keyed-write";
import { type Attempt, plainWrite, type Writes } from "../../writes/write-store";
import { goingBounds } from "../going-store";
import type { ApprovalMode, RunLevel } from "../RunControls";
import { markGone, owesStop } from "./run-store";

export interface RowSource {
  readonly field?: string;
  readonly record: string;
  readonly words: string;
}

export type PlanRow = Omit<GoingPlanRow, "class"> & {
  readonly class: GoingPlanRow["class"] | "send" | "text";
  readonly source?: RowSource;
  readonly undoable?: boolean;
};
export type ChangePlan = Omit<GoingPlan, "rows"> & { readonly rows: PlanRow[] | null };
export type ChangeRun = Omit<GoingRunWithPlan, "plan"> & {
  readonly no_undo?: string;
  readonly plan?: ChangePlan;
};
export type PlanReview = GoingReviewInput;
export type PlanValue = GoingPlanValue;
export type UndoAnswer = Undo;
export type { UndoLine };

export interface RunContext {
  readonly block: string;
  readonly blocks: readonly string[];
  readonly issue: string;
  readonly issues: readonly string[];
  readonly path: string;
  readonly project: string;
  readonly selection: string;
  readonly session: string;
}

export function wireContext(context: RunContext): Omit<RunContext, "blocks" | "issues"> & {
  readonly blocks: string[];
  readonly issues: string[];
} {
  return { ...context, blocks: [...context.blocks], issues: [...context.issues] };
}

export interface PlaceName {
  readonly lead: string;
  readonly name: string;
}

export interface RunPlace {
  readonly context: RunContext;
  readonly scope: PlaceName | undefined;
}

export interface NewRun {
  readonly context: RunContext;
  readonly continues?: string;
  readonly key: string;
  readonly kind?: "new_issue";
  readonly level: RunLevel;
  readonly line: "ask" | "do" | "file" | undefined;
  readonly mode?: ApprovalMode;
  readonly words: string;
}

export type RunEvent =
  | {
      readonly count: number | undefined;
      readonly failed: string | undefined;
      readonly kind: "call";
      readonly label: string;
      readonly noun: string | undefined;
      readonly pair: string | undefined;
      readonly running: boolean;
      readonly sort: string | undefined;
    }
  | { readonly kind: "reply"; readonly text: string; readonly beforePlan: boolean }
  | { readonly kind: "text"; readonly text: string }
  | { readonly kind: "block"; readonly block: GoingBlockData }
  | { readonly kind: "replace"; readonly blocks: boolean }
  | { readonly kind: "plan" }
  | { readonly kind: "row" }
  | { readonly kind: "end"; readonly reason: string; readonly state: string };

const REPLY_BEFORE_PLAN = "plan";

const ENDED_STATES: Readonly<Record<string, true>> = { done: true, failed: true, stopped: true };

const NOT_LATEST = "GOING_RUN_NOT_LATEST";

export function runNotLatest(error: unknown): boolean {
  return error instanceof ApiError && error.code === NOT_LATEST;
}

export function runEnded(state: string | undefined): boolean {
  return state !== undefined && ENDED_STATES[state] === true;
}

export function startChangeRun(
  { context, continues, key, kind, level, line, mode, words }: NewRun,
  login: string | undefined
): Promise<{ readonly id: string }> {
  return api.send(
    writeRequest(
      "post",
      "/api/v2/going-runs",
      {},
      {
        context: wireContext(context),
        level,
        words,
        ...(line === undefined ? {} : { line }),
        ...(continues === undefined ? {} : { continues }),
        ...(kind === undefined ? {} : { kind }),
        ...(mode === undefined ? {} : { mode }),
      }
    ),
    { ...goingBounds(login), key }
  );
}

export function readChangeRun(id: string, signal?: AbortSignal): Promise<ChangeRun> {
  return api.get(
    "/api/v2/going-runs/{id}",
    { id },
    undefined,
    signal === undefined ? undefined : { signal }
  );
}

export type StopReason = "superseded";

export async function stopChangeRun(
  id: string,
  login: string | undefined,
  reason?: StopReason
): Promise<ChangeRun | undefined> {
  const body =
    reason === undefined ? { state: "stopped" as const } : { reason, state: "stopped" as const };
  const stop = (): Promise<ChangeRun> =>
    api.send(
      writeRequest("put", "/api/v2/going-runs/{id}/state", { id }, body),
      goingBounds(login)
    );
  let ended: ChangeRun;
  try {
    ended = await stop();
  } catch (error) {
    if (runGone(error)) {
      markGone(id);
      return undefined;
    }
    if (isRefusal(error)) {
      owesStop(id, true);
      throw error;
    }
    try {
      ended = await stop();
    } catch (again) {
      if (runGone(again)) {
        markGone(id);
        return undefined;
      }
      owesStop(id, true);
      throw again;
    }
  }
  owesStop(id, false);
  return ended;
}

function boundedPress<T>(
  writes: Writes,
  label: string,
  method: WriteMethod,
  write: Attempt<T>,
  signInEnds = false
): Promise<T | null> {
  return writes.run({
    detail: null,
    endsAfterMs: ACTION_BOUND_MS,
    inline: true,
    kind: plainWrite,
    label,
    method,
    presentation: "quiet",
    signInEnds,
    write,
  });
}

export function unanswered(error: unknown): boolean {
  return error instanceof WriteBoundError;
}

export function runGone(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

export function signInLost(error: unknown): boolean {
  return error instanceof SignInEndedError;
}

export function reviewChangePlan(
  writes: Writes,
  id: string,
  review: PlanReview
): Promise<ChangePlan | null> {
  return boundedPress(
    writes,
    review.decision === "approve" ? "Approve the plan" : "Discard the plan",
    "PUT",
    (bounds) =>
      api.send(writeRequest("put", "/api/v2/going-runs/{id}/plan-review", { id }, review), bounds),
    true
  );
}

export function undoChangeRun(writes: Writes, id: string): Promise<UndoAnswer | null> {
  return boundedPress(
    writes,
    "Undo the changes",
    "PUT",
    (bounds) => api.send(writeRequest("put", "/api/v2/going-runs/{id}/reversal", { id }), bounds),
    true
  );
}

export function planMovedOn(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409;
}

function pairOf(data: unknown): string | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const step = Reflect.get(data, "step");
  const call = Reflect.get(data, "call");
  return typeof step === "number" && typeof call === "number" ? `${step}.${call}` : undefined;
}

function textOf(data: unknown, name: string): string {
  const value = typeof data === "object" && data !== null ? Reflect.get(data, name) : undefined;
  return typeof value === "string" ? value : "";
}

function blockOf(data: unknown): RunEvent | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const kind = Reflect.get(data, "kind");
  const title = Reflect.get(data, "title");
  const rows = Reflect.get(data, "rows") ?? [];
  if (typeof kind !== "string" || typeof title !== "string" || !Array.isArray(rows))
    return undefined;
  return { block: { ...(data as GoingBlockData), rows }, kind: "block" };
}

export function runEvent(event: StreamEvent): RunEvent | undefined {
  let data: unknown;
  try {
    data = JSON.parse(event.data);
  } catch {
    return undefined;
  }
  switch (event.name) {
    case "call": {
      const count =
        typeof data === "object" && data !== null ? Reflect.get(data, "count") : undefined;
      return {
        count:
          typeof count === "number" && Number.isInteger(count) && count >= 0 ? count : undefined,
        failed: textOf(data, "failed") || undefined,
        kind: "call",
        label: textOf(data, "label"),
        noun: textOf(data, "noun") || undefined,
        pair: pairOf(data),
        running: textOf(data, "state") === "running",
        sort: textOf(data, "kind") || undefined,
      };
    }
    case "reply":
      return {
        beforePlan: textOf(data, "then") === REPLY_BEFORE_PLAN,
        kind: "reply",
        text: textOf(data, "text"),
      };
    case "text":
      return { kind: "text", text: textOf(data, "text") };
    case "block":
      return blockOf(data);
    case "replace":
      return {
        blocks: typeof data === "object" && data !== null && Reflect.get(data, "blocks") === true,
        kind: "replace",
      };
    case "plan":
      return { kind: "plan" };
    case "row":
      return { kind: "row" };
    case "end":
      return { kind: "end", reason: textOf(data, "reason"), state: textOf(data, "state") };
    default:
      return undefined;
  }
}

export const RUN_STREAM_REOPEN_MS = 500;

const RUN_STREAM_REOPEN_MAX_MS = 30_000;

export function reopenDelay(attempt: number): number {
  return Math.min(RUN_STREAM_REOPEN_MS * 2 ** attempt, RUN_STREAM_REOPEN_MAX_MS);
}

export async function followChangeRun(
  id: string,
  onEvent: (event: RunEvent) => void,
  signal: AbortSignal,
  ended: () => Promise<boolean>,
  onAway: (away: boolean) => void = () => undefined
): Promise<void> {
  const path = `/api/v2/going-runs/${encodeURIComponent(id)}/events`;
  let after: string | undefined;
  let fruitless = 0;
  let last = false;
  let away = false;
  const back = () => {
    if (!away || signal.aborted) return;
    away = false;
    onAway(false);
  };
  while (!signal.aborted) {
    const before = after;
    let finished = false;
    await readEventStream(
      path,
      (event) => {
        if (event.id !== undefined) after = event.id;
        back();
        const read = runEvent(event);
        if (read === undefined) return;
        finished ||= read.kind === "end";
        onEvent(read);
      },
      signal,
      after
    );
    if (finished || signal.aborted || last) {
      back();
      return;
    }
    if (!away) {
      away = true;
      onAway(true);
    }
    if (await ended()) {
      last = true;
      continue;
    }
    fruitless = after === before ? fruitless + 1 : 0;
    await sleep(reopenDelay(fruitless), signal).catch(() => undefined);
  }
}
