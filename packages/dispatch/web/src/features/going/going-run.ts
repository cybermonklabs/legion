import { sleep } from "@legion/contracts/dispatch-api-constants";

import { ApiError, api, NetworkError, type WriteBounds } from "../../api/client";
import { readEventStream } from "../../api/event-stream";

const RUNS_PATH = "/api/v2/going-runs";
const STREAM_REOPEN_MS = 500;
const STREAM_REOPEN_MAX_MS = 5_000;
const STREAM_PATIENCE_MS = 120_000;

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
    {
      body: { state: "stopped" },
      method: "PUT",
      path: `${RUNS_PATH}/${encodeURIComponent(id)}/state`,
    },
    bounds
  );
}

/** Reopen after the last complete saved event. A gateway or network failure is a drop; a clean
 *  EOF after the server's keepalive is normal rollover, not time spent waiting out a drop. */
export async function streamGoingRunEvents(
  id: string,
  signal: AbortSignal,
  cursor: string,
  accept: (name: string, data: unknown, eventId: string) => boolean,
  reconnecting: (dropped: boolean) => void
): Promise<void> {
  const path = `${RUNS_PATH}/${encodeURIComponent(id)}/events`;
  let after = cursor;
  let waited = 0;
  let backoff = STREAM_REOPEN_MS;
  let dropped = false;
  const options = {
    onOpen: () => {
      if (!dropped) return;
      dropped = false;
      reconnecting(false);
    },
    throwNotFound: true,
  };
  for (;;) {
    signal.throwIfAborted();
    const before = after;
    let ended = false;
    let keepalive = false;
    let idleClose = false;
    let failure: unknown;
    try {
      const result = await readEventStream(
        path,
        (event) => {
          if (ended) return;
          if (event.name === "keepalive") {
            keepalive = true;
            return;
          }
          const next = event.id;
          // S5's saved sequence is int64; Number would round distinct cursors together.
          if (next === undefined || !/^\d+$/u.test(next)) return;
          if (BigInt(next) <= BigInt(after)) return;
          const data: unknown = JSON.parse(event.data);
          ended = accept(event.name, data, next);
          after = next;
        },
        signal,
        after,
        options
      );
      idleClose = result === "end" && keepalive;
    } catch (error) {
      signal.throwIfAborted();
      if (!(error instanceof NetworkError || (error instanceof ApiError && error.status >= 500))) {
        throw error;
      }
      failure = error;
    }
    if (ended) return;
    const progress = idleClose || after !== before;
    if (progress) {
      waited = 0;
      backoff = STREAM_REOPEN_MS;
    } else if (waited >= STREAM_PATIENCE_MS) {
      throw new NetworkError(path, failure ?? new Error("The run's stream closed before its end."));
    }
    if (!idleClose && !dropped) {
      dropped = true;
      reconnecting(true);
    }
    const delay = Math.min(backoff, STREAM_PATIENCE_MS - waited);
    if (!progress) {
      waited += delay;
      backoff = Math.min(backoff * 2, STREAM_REOPEN_MAX_MS);
    }
    await sleep(delay, signal);
  }
}
