import {
  GOING_EVENT_BLOCK,
  GOING_EVENT_CHANGED,
  GOING_EVENT_CUT,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
  GOING_EVENT_ITEM,
  GOING_EVENT_NONE,
  GOING_EVENT_REPLACE,
  GOING_EVENT_TEXT,
  GOING_EVENT_WAIT,
} from "@legion/contracts";
import { sleep } from "@legion/contracts/dispatch-api-constants";

import { readEventStream } from "../../../api/event-stream";
import type { GoingBlockData, GoingEndEvent, GoingEvent, GoingItemEvent } from "../../../api/types";
import { waitUntil } from "../run-states";

export type GoingAnswerState = "asking" | "streaming" | "ended" | "failed" | "stopped";

export function answerSettled(answer: GoingAnswer): boolean {
  return answer.state === "ended" || answer.state === "failed" || answer.state === "stopped";
}

export interface GoingAnswer {
  readonly runId: string | undefined;
  readonly words: string;
  readonly replayed: boolean;
  readonly state: GoingAnswerState;
  readonly text: string;
  readonly items: readonly GoingItemEvent["data"][];
  readonly cut: number | undefined;
  readonly changed: number | undefined;
  readonly none: boolean;
  readonly replaced: boolean;
  readonly end: GoingEndEvent["data"] | undefined;
  readonly error: string | undefined;
  readonly unreachable: string | undefined;
  readonly stopFailed?: boolean;
  readonly block: GoingBlockData | undefined;
  readonly waitingUntil: string | undefined;
}

export function freshAnswer(words: string, replayed: boolean, runId?: string): GoingAnswer {
  return {
    block: undefined,
    changed: undefined,
    cut: undefined,
    end: undefined,
    error: undefined,
    items: [],
    none: false,
    replaced: false,
    replayed,
    runId,
    state: "asking",
    text: "",
    unreachable: undefined,
    waitingUntil: undefined,
    words,
  };
}

export function withFrame(answer: GoingAnswer, frame: GoingEvent): GoingAnswer {
  switch (frame.event) {
    case GOING_EVENT_TEXT:
      return {
        ...answer,
        state: "streaming",
        text: answer.text + frame.data.text,
        waitingUntil: undefined,
      };
    case GOING_EVENT_ITEM:
      return answer.items.some((item) => item.href === frame.data.href)
        ? answer
        : { ...answer, items: [...answer.items, frame.data], state: "streaming" };
    case GOING_EVENT_CUT:
      return { ...answer, cut: frame.data.words };
    case GOING_EVENT_CHANGED:
      return { ...answer, changed: frame.data.dropped };
    case GOING_EVENT_NONE:
      return { ...answer, none: true, waitingUntil: undefined };
    case GOING_EVENT_REPLACE:
      return {
        ...answer,
        changed: undefined,
        cut: undefined,
        items: [],
        none: false,
        replaced: true,
        text: "",
        waitingUntil: undefined,
      };
    case GOING_EVENT_WAIT:
      return { ...answer, waitingUntil: waitUntil(frame.data.until) };
    case GOING_EVENT_BLOCK:
      return { ...answer, block: frame.data, waitingUntil: undefined };
    case GOING_EVENT_END:
      return { ...answer, end: frame.data, state: "ended", waitingUntil: undefined };
    case GOING_EVENT_ERROR:
      return { ...answer, error: frame.data.code, state: "failed", waitingUntil: undefined };
  }
}

const GOING_FRAMES: ReadonlySet<string> = new Set<GoingEvent["event"]>([
  GOING_EVENT_TEXT,
  GOING_EVENT_ITEM,
  GOING_EVENT_CUT,
  GOING_EVENT_CHANGED,
  GOING_EVENT_NONE,
  GOING_EVENT_REPLACE,
  GOING_EVENT_WAIT,
  GOING_EVENT_BLOCK,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
]);

export const GOING_STREAM_REOPENS = 3;

export const GOING_STREAM_REOPEN_MS = 500;

export async function streamGoingAnswer(
  id: string,
  onFrame: (frame: GoingEvent) => void,
  signal: AbortSignal
): Promise<void> {
  const path = `/api/v2/going-requests/${encodeURIComponent(id)}/stream`;
  let after = "0";
  let fruitless = 0;
  for (;;) {
    const before = after;
    let ended = false;
    const read = await readEventStream(
      path,
      (event) => {
        if (GOING_FRAMES.has(event.name)) {
          const frame = { data: JSON.parse(event.data), event: event.name } as GoingEvent;
          onFrame(frame);
          ended = frame.event === GOING_EVENT_END || frame.event === GOING_EVENT_ERROR;
        }
        if (event.id !== undefined) after = event.id;
      },
      signal,
      after
    );
    if (ended) return;
    fruitless = after === before ? fruitless + 1 : 0;
    if (fruitless >= GOING_STREAM_REOPENS) {
      throw new Error(
        read === "gone"
          ? "Dispatch no longer holds this answer."
          : "The answer stream kept ending before its run did."
      );
    }
    await sleep(GOING_STREAM_REOPEN_MS, signal);
  }
}
