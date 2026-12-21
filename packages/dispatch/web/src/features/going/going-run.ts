import { sleep } from "@legion/contracts/dispatch-api-constants";

import { api, NetworkError, type WriteBounds } from "../../api/client";
import { readEventStream } from "../../api/event-stream";

const RUNS_PATH = "/api/v2/going-runs";
const STREAM_REOPEN_MS = 250;
const STREAM_REOPENS_WITHOUT_PROGRESS = 3;

export interface GoingContextInput {
  readonly path?: string;
  readonly project?: string;
  readonly issue?: string;
  readonly block?: string;
}

export type GoingLine = "ask" | "do" | "file";
export type GoingLevel = "fast" | "standard" | "deep";

/** The owner projection from Dispatch's v2 run routes (`goingrun.Run`). No answer text is in it. */
export interface GoingRun {
  readonly id: string;
  readonly conversation: string;
  readonly continues: string | null;
  readonly words: string;
  readonly context: Required<GoingContextInput> | null;
  readonly level: GoingLevel;
  readonly mode: "ask" | "auto_review";
  readonly line: GoingLine | null;
  readonly state: "queued" | "working" | "waiting" | "done" | "stopped" | "failed";
  readonly stop_reason: string | null;
  readonly issues: readonly string[];
  readonly used: {
    readonly calls: number;
    readonly tokens: number;
    readonly working_ms: number;
    readonly model_ms?: number;
    readonly pace_ms?: number;
    readonly tool_ms?: number;
    readonly queued_ms?: number;
  };
  readonly created_at: string;
  readonly first_step_at: string | null;
  readonly first_text_at: string | null;
  readonly finished_at: string | null;
}

interface RunInput {
  readonly words: string;
  readonly context: GoingContextInput;
  readonly level: GoingLevel;
  readonly continues?: string;
  readonly line?: GoingLine;
}

/** The server assigns a conversation, or finds it from the latest ended turn named by `continues`. */
export function createGoingRun(body: RunInput, bounds: WriteBounds): Promise<GoingRun> {
  return api.send<GoingRun>({ body, method: "POST", path: RUNS_PATH }, bounds);
}

export function stopGoingRun(id: string, bounds: WriteBounds): Promise<GoingRun> {
  return api.send<GoingRun>(
    { body: { state: "stopped" }, method: "PUT", path: `${RUNS_PATH}/${encodeURIComponent(id)}/state` },
    bounds
  );
}

/** Follow one run's saved events. An EOF, keepalive or transport failure is not a terminal
 *  event. Reopen after the last complete event accepted by the fold, including unknown events
 *  (a newer server can send them). Each run has its own cursor; a new turn begins at zero. */
export async function streamGoingRunEvents(
  id: string,
  signal: AbortSignal,
  cursor: string,
  accept: (name: string, data: unknown, eventId: string) => boolean,
  reconnecting: () => void
): Promise<void> {
  const path = `${RUNS_PATH}/${encodeURIComponent(id)}/events`;
  let after = cursor;
  let noProgress = 0;
  let ended = false;
  for (;;) {
    signal.throwIfAborted();
    const before = after;
    try {
      await readEventStream(
        path,
        (event) => {
          const next = event.id;
          // S5's saved sequence is int64; Number would round distinct cursors together.
          if (ended || event.name === "keepalive" || next === undefined || !/^\d+$/u.test(next)) {
            return;
          }
          if (BigInt(next) <= BigInt(after)) return;
          const data: unknown = JSON.parse(event.data);
          ended = accept(event.name, data, next);
          after = next;
        },
        signal,
        after
      );
    } catch (error) {
      if (!(error instanceof NetworkError)) throw error;
    }
    if (ended) return;
    noProgress = after === before ? noProgress + 1 : 0;
    if (noProgress >= STREAM_REOPENS_WITHOUT_PROGRESS) {
      throw new Error("The run's stream kept closing before its end.");
    }
    reconnecting();
    await sleep(STREAM_REOPEN_MS, signal);
  }
}
