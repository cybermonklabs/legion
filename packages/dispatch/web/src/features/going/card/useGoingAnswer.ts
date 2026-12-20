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

/** Where one answer stands: asked and not yet streaming, streaming, ended with its `end` frame,
 *  failed - an `error` frame, or a request that never reached the stream - or stopped by the
 *  person, with what it had drawn by then. */
export type GoingAnswerState = "asking" | "streaming" | "ended" | "failed" | "stopped";

/** Whether the answer has settled: ended, failed or stopped, so no frame of it is still to come. */
export function answerSettled(answer: GoingAnswer): boolean {
  return answer.state === "ended" || answer.state === "failed" || answer.state === "stopped";
}

/**
 * One run of Dispatch's answer to the words in the bar, as the frames of its stream have built
 * it so far. Every field is a frame's: the text is the `text` frames joined, the items are the
 * `item` frames in order, and so on.
 */
export interface GoingAnswer {
  /** The run, which addresses its stream; undefined while the request that starts it is out. */
  readonly runId: string | undefined;
  /** The words this answer answers. */
  readonly words: string;
  /** Whether this is the person's last answered run, drawn again from its stream as the bar
   *  opens with an empty box, rather than an answer to the words in the box. */
  readonly replayed: boolean;
  readonly state: GoingAnswerState;
  /** The answer's text so far: plain text whose every ASCII punctuation byte is escaped. */
  readonly text: string;
  /** What the answer cites, each its own link: the only links of its text. A table the answer
   *  draws (`block`) links the issue keys of its issue column too (`TableBlock`). */
  readonly items: readonly GoingItemEvent["data"][];
  /** The words the answer was cut to, where it was cut. */
  readonly cut: number | undefined;
  /** How many pieces of the answer the server did not pass on as the model wrote them. */
  readonly changed: number | undefined;
  /** Whether the model wrote no answer text at all. */
  readonly none: boolean;
  /** Whether the server replaced an answer some of whose words had already streamed: its
   *  `replace` frame voided the text, items, cut, changed and none of the frames before it, and
   *  what this holds of them now is the answer that took its place. */
  readonly replaced: boolean;
  /** What the answer came to, once it ended. */
  readonly end: GoingEndEvent["data"] | undefined;
  /** The `GOING_ERROR_*` code of a run that failed. */
  readonly error: string | undefined;
  /** Why the page could not ask or read the answer: a request that failed short of the stream. */
  readonly unreachable: string | undefined;
  readonly block: GoingBlockData | undefined;
  /** The moment the answer's wait on a 429 the model service answered ends, as its newest `wait`
   *  frame says it (RFC 3339, UTC), while its model call waits it out; undefined for an answer
   *  that waits on nothing: a `wait` frame with no `until` says its wait ended, and a later
   *  `text`, `replace`, `none`, `block`, `end` or `error` frame says it went on or ended. */
  readonly waitingUntil: string | undefined;
}

/** The answer to `words` before any frame of it: asked, with nothing drawn. */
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

/** The answer with one more frame of its stream. */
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

/** The frames of the card's stream by name: a frame of any other name is one a later Dispatch
 *  added, which this page does not draw and reads past. */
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

/** How often in a row the card's stream may end before its run's last frame with nothing new
 *  before the card gives it up: a run whose pod died is ended by the reader that opens it, so
 *  one reopening normally brings the ending. */
export const GOING_STREAM_REOPENS = 3;

/** The wait before the card's stream is opened again after it ended short of its last frame. */
export const GOING_STREAM_REOPEN_MS = 500;

/**
 * `GET /api/v2/going-requests/{id}/stream`: one run's answer, each frame handed to `onFrame` as
 * it arrives, from the stream's first frame (`Last-Event-ID: 0`, which is also how a run
 * answered earlier is drawn again) until the frame that ends the run (`end` or `error`). A
 * connection that ends before that last frame is opened again after the last frame `onFrame`
 * took, so a dropped connection loses nothing and repeats nothing. One that keeps ending with
 * nothing new is given up (`GOING_STREAM_REOPENS`), and said in its own words where Dispatch no
 * longer serves the run, each reopening answering 404. The stream may stay silent while the
 * model thinks, so it is held to no silence deadline: the run's own window bounds it, and
 * `signal` ends it sooner.
 */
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
        // In hand only once handed on: a frame whose parse or handing threw is read again.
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
