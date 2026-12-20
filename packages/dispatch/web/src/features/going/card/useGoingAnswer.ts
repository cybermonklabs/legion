import {
  GOING_ERROR_ANSWER_STOPPED,
  GOING_EVENT_BLOCK,
  GOING_EVENT_CHANGED,
  GOING_EVENT_CUT,
  GOING_EVENT_DECISION,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
  GOING_EVENT_ITEM,
  GOING_EVENT_NONE,
  GOING_EVENT_REPLACE,
  GOING_EVENT_ROSTER,
  GOING_EVENT_TEXT,
  GOING_EVENT_WAIT,
  GOING_REQUEST_TTL_MS,
} from "@legion/contracts/going";
import { useCallback, useEffect, useRef, useState } from "react";

import { ApiError, api, type WriteBounds } from "../../api/client";
import type {
  GoingBlockData,
  GoingContextInput,
  GoingEndEvent,
  GoingEvent,
  GoingItemEvent,
  GoingLine,
  GoingRosterEvent,
} from "../../api/types";
import { goingBounds } from "../going/going-store";
import { waitUntil } from "../going/run-states";
import { refusalText } from "./offer";
import { MEANING_PAUSE_MS } from "./useTieredSearch";

/** Where one answer stands: asked and not yet streaming, streaming, ended with its `end` frame,
 *  failed - an `error` frame, or a request that never reached the stream - or stopped by the
 *  person, with what it had drawn by then. */
export type GoingAnswerState = "asking" | "streaming" | "ended" | "failed" | "stopped";

/** Whether the answer has settled: ended, failed or stopped, so no frame of it is still to come. */
export function answerSettled(answer: GoingAnswer): boolean {
  return answer.state === "ended" || answer.state === "failed" || answer.state === "stopped";
}

/** Whether the answer has come to something of its own for the panel to draw: its first words,
 *  the model writing none, the server replacing a first answer it refused, a wait on a 429 the
 *  model service answered, which says until when, or its end - an `end` or an `error` frame, a
 *  request that never reached the stream, or the person's stop. Until then the panel keeps the
 *  answer to the words before (`earlier`). */
function answerArrived(answer: GoingAnswer): boolean {
  return (
    answer.text !== "" ||
    answer.none ||
    answer.replaced ||
    answer.waitingUntil !== undefined ||
    answerSettled(answer)
  );
}

/** What the panel keeps once the person types past `before`, the answer to the words they typed
 *  past, where it kept `kept` until then: `before` where it has words of its own, as it stood at
 *  the keystroke; nothing where it came to no words - none, or a failure - since that took the
 *  place of whatever was kept; and `kept` while it had come to nothing yet. A replay answers no
 *  words the person typed, so it is never kept. */
function keptAnswer(
  before: GoingAnswer | undefined,
  kept: GoingAnswer | undefined
): GoingAnswer | undefined {
  if (before === undefined || before.replayed) {
    return kept;
  }
  if (before.text !== "") {
    return before;
  }
  return answerArrived(before) ? undefined : kept;
}

/** What the panel keeps (`keptAnswer`), and the words, project and `enabled` of the render that
 *  worked it out: a change of any of them works it out again. */
interface Keeping {
  readonly answer: GoingAnswer | undefined;
  readonly words: string;
  readonly project: string;
  readonly enabled: boolean;
}

/** `answer` where it answers `words`, the words in the box: the replay while the box is empty,
 *  else the run of those very words. */
function answerTo(answer: GoingAnswer | undefined, words: string): GoingAnswer | undefined {
  if (answer === undefined) {
    return undefined;
  }
  if (answer.replayed) {
    return words === "" ? answer : undefined;
  }
  return answer.words === words ? answer : undefined;
}

/**
 * One run of Dispatch's answer to the words in the bar, as the frames of its stream have built
 * it so far. Every field is a frame's: the text is the `text` frames joined, the items are the
 * `item` frames in order, and so on. The decision model's `decision` frame names the line on top
 * (`line`), which the bar draws above the hits and the panel does not.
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
   *  draws (`block`) links the issue keys of its issue column too, which the server's steps put
   *  there from the run's own reads (`TableBlock`). */
  readonly items: readonly GoingItemEvent["data"][];
  /** The words the answer was cut to, where it was cut. */
  readonly cut: number | undefined;
  /** How many pieces of the answer the server did not pass on as the model wrote them. */
  readonly changed: number | undefined;
  /** Whether the model wrote no answer text at all. */
  readonly none: boolean;
  /** Whether the server replaced an answer some of whose words had already streamed - its check
   *  refused the reply, or the model's next answer did not extend a preamble that streamed: its
   *  `replace` frame voided the text, items, cut, changed and none of the frames before it, and
   *  what this holds of them now is the answer that took its place. */
  readonly replaced: boolean;
  /** What the answer came to, once it ended. */
  readonly end: GoingEndEvent["data"] | undefined;
  /** The `GOING_ERROR_*` code of a run that failed. */
  readonly error: string | undefined;
  /** Why the page could not ask or read the answer: a request that failed short of the stream. */
  readonly unreachable: string | undefined;
  readonly roster: GoingRosterEvent["data"] | undefined;
  readonly block: GoingBlockData | undefined;
  /** The moment the answer's wait on a 429 the model service answered ends, as its newest `wait`
   *  frame says it (RFC 3339, UTC), while its model call waits it out; undefined for an answer
   *  that waits on nothing: a `wait` frame with no `until` says its wait ended, and a later
   *  `text`, `replace`, `none`, `block`, `end` or `error` frame says it went on or ended. */
  readonly waitingUntil: string | undefined;
  /** The line on top the decision model's action gives (`decision` frame), undefined until that
   *  frame comes, and for a run that carries none. */
  readonly line: GoingLine | undefined;
  /** The cancel the person's stop of this answer sends (`stopAnswer`): `"out"` while Dispatch has
   *  not answered it, and `"failed"` where the stop did not reach Dispatch, so the answer may go
   *  on there: its cancel failed twice, or the stop came while the request that starts the run
   *  was out and that request failed with no refusal of Dispatch's (`ask`). Undefined once
   *  Dispatch took it or refused that request, for a stop Dispatch itself reported
   *  (`GOING_ERROR_ANSWER_STOPPED`), and for an answer the person did not stop. */
  readonly stopCancel: "out" | "failed" | undefined;
}

/** The last run of this page that answered, kept outside the bar so that reopening the bar draws
 *  it again from its stream while Dispatch still keeps it (`GOING_REQUEST_TTL_MS`), and nothing
 *  of it - not a chart, not a copy of its text - is stored anywhere else. */
interface AnsweredRun {
  readonly id: string;
  readonly words: string;
  readonly createdAt: string;
}

let lastAnswered: AnsweredRun | undefined;

/** The run reopening the bar draws again: the last that answered, while Dispatch keeps it. */
function lastAnsweredRun(): AnsweredRun | undefined {
  if (lastAnswered === undefined) {
    return undefined;
  }
  const created = Date.parse(lastAnswered.createdAt);
  if (Number.isNaN(created) || Date.now() - created >= GOING_REQUEST_TTL_MS) {
    lastAnswered = undefined;
  }
  return lastAnswered;
}

/** Forgets the last answered run: a test's reset, and a replay Dispatch no longer serves. */
export function forgetAnsweredRun(): void {
  lastAnswered = undefined;
}

function freshAnswer(words: string, replayed: boolean, runId?: string): GoingAnswer {
  return {
    block: undefined,
    changed: undefined,
    cut: undefined,
    end: undefined,
    error: undefined,
    items: [],
    line: undefined,
    none: false,
    replaced: false,
    replayed,
    roster: undefined,
    runId,
    state: "asking",
    stopCancel: undefined,
    text: "",
    unreachable: undefined,
    waitingUntil: undefined,
    words,
  };
}

/** The answer with one more frame of its stream. */
function withFrame(answer: GoingAnswer, frame: GoingEvent): GoingAnswer {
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
    case GOING_EVENT_DECISION:
      return { ...answer, line: frame.data.line };
    case GOING_EVENT_BLOCK:
      return { ...answer, block: frame.data, waitingUntil: undefined };
    case GOING_EVENT_ROSTER:
      return { ...answer, roster: frame.data };
    case GOING_EVENT_END:
      return { ...answer, end: frame.data, state: "ended", waitingUntil: undefined };
    case GOING_EVENT_ERROR:
      // The person stopped the answer elsewhere - on another page or tab, or on this page before
      // a reload - so a reader that did not stop it settles it as the card's own stop does:
      // stopped, keeping what it drew, and no failure.
      return frame.data.code === GOING_ERROR_ANSWER_STOPPED
        ? { ...answer, state: "stopped", waitingUntil: undefined }
        : { ...answer, error: frame.data.code, state: "failed", waitingUntil: undefined };
  }
}

/** The answer as it stands once the page could not ask for it or read it, saying why. */
function unreachableAnswer(answer: GoingAnswer, error: unknown): GoingAnswer {
  return {
    ...answer,
    state: "failed",
    unreachable: refusalText(error, "Dispatch did not answer."),
  };
}

/** The run the bar has out: at most one per bar. `id` is unset while its request is out.
 *  `reason` is what its cancel tells Dispatch once the bar lets it go: `"superseded"` where a
 *  newer question of the person's takes its place, and undefined, a stop, otherwise. `told`
 *  hears whether that cancel reached Dispatch, where the person's stop let the run go
 *  (`stopAnswer`), and is undefined for every other let-go, whose cancel no one waits on. */
interface OutRun {
  readonly controller: AbortController;
  readonly replayed: boolean;
  readonly words: string;
  id: string | undefined;
  ended: boolean;
  reason: "superseded" | undefined;
  told: ((reached: boolean) => void) | undefined;
}

/** What `useGoingAnswer` answers: the answer, the earlier answer the panel keeps in its place,
 *  the person's stop of the answer and whether it has one to stop, and the drop of the answer no
 *  card draws. */
export interface GoingAnswerHook {
  readonly answer: GoingAnswer | undefined;
  /** The answer to words the person has typed past, as it stood at the keystroke but for its
   *  stop's cancel, which settles here as on `answer` (`stopAnswer`), and which the panel keeps
   *  marked as theirs while `answer` has come to nothing of its own (`answerArrived`); undefined
   *  while the box is empty, and never a replay. */
  readonly earlier: GoingAnswer | undefined;
  /** The person's stop of the answer to the words in the box, the card's Stop and Esc in the
   *  box: cancels its run on Dispatch and lets its stream go, as a keystroke does, and keeps
   *  what it drew, settled as `stopped`, its cancel `stopCancel` until Dispatch answers it. A
   *  replay, or an answer that has settled, has nothing to stop. */
  readonly stopAnswer: () => void;
  /** Whether `stopAnswer` has an answer to stop: the answer to the words in the box is asked or
   *  streams, and is no replay. So it is while the panel keeps an `earlier` answer in its place,
   *  and before any card draws it. */
  readonly stoppable: boolean;
  /** Drops the answer to the words in the box, under a line on top that acts on the words
   *  rather than answers them (Do, or a File line): stops its run as a keystroke does, lets the
   *  answer go, so the next words keep nothing of it, and forgets its run where it is the last
   *  answered one, so the bar opening again draws nothing of it either. */
  readonly drop: () => void;
}

/**
 * Dispatch's answer to the words in the bar. A run starts on the pause the bar already waits for
 * before it searches by meaning (`MEANING_PAUSE_MS`), never on a keystroke, so a person typing
 * without stopping costs no model call; the bar has one run out at most, and the next keystroke,
 * closing the bar, a line on top that acts on the words (`drop`) and the person's own stop
 * (`stopAnswer`) each cancel it (`POST /api/v1/going/requests/{id}/cancel`), so a run the person
 * typed past or stopped stops spending and no frame of it reaches the panel after the keystroke
 * or the stop. The person's stop sends its cancel once more where the first fails, and the answer
 * says whether either reached Dispatch (`stopCancel`). A question goes with the chip's `context`,
 * and is asked only where `enabled` says this Dispatch answers at all.
 *
 * What the panel drew of the run typed past stays, as it stood at the keystroke, as the `earlier`
 * answer, until the answer to the words in the box has words of its own, or finds none, or
 * fails. A run the person typed past with no words drawn yet leaves what was kept before it;
 * emptying the box, asking the same words of another project and closing the bar keep nothing.
 *
 * A run that answered is kept outside the bar (`lastAnsweredRun`), unless it was dropped, and the
 * bar opening again with an empty box draws it from the first frame of its stream, as Dispatch
 * still serves it.
 *
 * Answers the run of the words in the box, the replay while the box is empty, or undefined, the
 * earlier answer, `stopAnswer`, whether it has an answer to stop, and `drop`.
 */
export function useGoingAnswer({
  context,
  enabled,
  login,
  project,
  words,
}: {
  /** The chip, as the question is asked with it. */
  readonly context: GoingContextInput;
  /** Whether the words are a question to ask: a query the bar searches, on a Dispatch that
   *  answers. */
  readonly enabled: boolean;
  /** The person asking, whose login each request carries (`Dispatch-Login`), as every write of
   *  the page does; undefined while the page has not read it. */
  readonly login: string | undefined;
  /** The project the words are asked of, `""` for every project: the filter chip's. */
  readonly project: string;
  /** The words in the box, trimmed. */
  readonly words: string;
}): GoingAnswerHook {
  const [answer, setAnswer] = useState<GoingAnswer | undefined>(undefined);
  // What the panel keeps of the answer to words the person typed past, worked out once, in the
  // render the words change in: that render still holds the answer they typed past, which the
  // effect below lets go only after it, so the render already draws what is kept. Where the
  // person typed on, the panel keeps what it drew of that run (`keptAnswer`); where they emptied
  // the box, the chip asks the same words of another project or the bar stops asking, it keeps
  // none.
  const [keeping, setKeeping] = useState<Keeping>(() => ({
    answer: undefined,
    enabled,
    project,
    words,
  }));
  if (keeping.words !== words || keeping.project !== project || keeping.enabled !== enabled) {
    setKeeping({
      answer:
        keeping.words !== words && words !== "" ? keptAnswer(answer, keeping.answer) : undefined,
      enabled,
      project,
      words,
    });
  }
  const out = useRef<OutRun | null>(null);
  // The run the person's last stop let go, whose cancel the answer waits on: a later stop's run
  // takes its place, so only the cancel of the stop the answer shows settles it.
  const stopped = useRef<OutRun | null>(null);
  // The chip and the asker are read as a request goes, not watched: moving the chip between
  // keystrokes is no new question, and the run asked before the move keeps the chip it was asked
  // with.
  const contextNow = useRef(context);
  contextNow.current = context;
  const loginNow = useRef(login);
  loginNow.current = login;
  // Each request under a key of its own, carrying the asker's login and held to the page's
  // silence deadline, as the one keyed path takes every write of the page.
  const bounds = useCallback((): WriteBounds => goingBounds(loginNow.current), []);

  // Cancels `run`, whose id is `id`, on Dispatch with its reason. The person's stop (`told`) is
  // sent once more where the first cancel fails, and hears whether either reached Dispatch; any
  // other cancel is sent once, and no one waits on it.
  const cancelRun = useCallback(
    (run: OutRun, id: string) => {
      const send = () => api.cancelGoingRequest(id, bounds(), run.reason);
      const told = run.told;
      if (told === undefined) {
        send().catch(() => undefined);
        return;
      }
      send()
        .catch(send)
        .then(
          () => told(true),
          () => told(false)
        );
    },
    [bounds]
  );

  // Lets the run out go, cancelling it on Dispatch with `reason`, which only the next keystroke's
  // newer question gives: the person's stop, closing the bar and `drop` give none. The person's
  // stop passes `told`, which hears whether the cancel reached Dispatch.
  const stop = useCallback(
    (reason?: "superseded", told?: (reached: boolean) => void) => {
      const run = out.current;
      out.current = null;
      if (run === null) {
        return;
      }
      run.reason = reason;
      run.told = told;
      run.controller.abort();
      // A run still answering is cancelled on Dispatch, so its model call ends. One whose
      // request is still out is cancelled as that request answers (`ask`), with the same reason,
      // and one that ended, or a replay of one, has nothing left to stop.
      if (run.id === undefined) {
        return;
      }
      if (!run.ended && !run.replayed) {
        cancelRun(run, run.id);
      } else {
        told?.(true);
      }
    },
    [cancelRun]
  );

  const drop = useCallback(() => {
    // The run's `end` frame may have come in with the decision, before a render read either, and
    // recorded it as the last answered run (`follow`).
    if (lastAnswered !== undefined && lastAnswered.id === out.current?.id) {
      forgetAnsweredRun();
    }
    stop();
    setAnswer(undefined);
  }, [stop]);

  // The person's stop: the run is cancelled and let go as a keystroke lets it go, and the answer
  // keeps what it drew, settled as `stopped`, its cancel `"out"` until Dispatch answers it - or
  // answers the request that starts the run, where the stop came while that was out (`ask`): the
  // stop took, or it did not reach Dispatch. The answer settles so, and so does the copy the panel
  // keeps of it once the person typed on while the cancel was out (`keeping`), which would show
  // neither note otherwise. A run that ended has no answer left to stop.
  const stopAnswer = useCallback(() => {
    const run = out.current;
    if (run === null || run.replayed) {
      return;
    }
    const ours = (current: GoingAnswer | undefined): current is GoingAnswer =>
      current !== undefined && !current.replayed && current.words === run.words;
    stopped.current = run;
    setAnswer((current) =>
      ours(current) && !answerSettled(current)
        ? { ...current, state: "stopped", stopCancel: "out" }
        : current
    );
    stop(undefined, (reached) => {
      if (stopped.current !== run) {
        return;
      }
      stopped.current = null;
      const settle = (current: GoingAnswer | undefined): GoingAnswer | undefined =>
        ours(current) && current.stopCancel === "out"
          ? { ...current, stopCancel: reached ? undefined : "failed" }
          : current;
      setAnswer(settle);
      setKeeping((kept) => {
        const settled = settle(kept.answer);
        return settled === kept.answer ? kept : { ...kept, answer: settled };
      });
    });
  }, [stop]);

  const follow = useCallback((run: OutRun, id: string, createdAt: string | undefined) => {
    const update = (next: (current: GoingAnswer) => GoingAnswer) => {
      if (out.current !== run) {
        return;
      }
      setAnswer((current) => (current?.runId === id ? next(current) : current));
    };
    api
      .streamGoingAnswer(
        id,
        (frame) => {
          if (out.current !== run) {
            return;
          }
          if (frame.event === GOING_EVENT_END || frame.event === GOING_EVENT_ERROR) {
            run.ended = true;
          }
          if (frame.event === GOING_EVENT_END && createdAt !== undefined) {
            lastAnswered = { createdAt, id, words: run.words };
          }
          update((current) => withFrame(current, frame));
        },
        run.controller.signal
      )
      .catch((error: unknown) => {
        if (run.controller.signal.aborted || out.current !== run) {
          return;
        }
        run.ended = true;
        if (run.replayed) {
          // A run Dispatch no longer serves - swept, or another person's since a sign-in - is
          // no answer to draw again, and the bar opens as it would with none kept.
          if (error instanceof ApiError && error.status === 404) {
            forgetAnsweredRun();
          }
          setAnswer(undefined);
          return;
        }
        update((current) => unreachableAnswer(current, error));
      });
  }, []);

  const ask = useCallback(
    (asked: string, askedOf: string) => {
      const run: OutRun = {
        controller: new AbortController(),
        ended: false,
        id: undefined,
        reason: undefined,
        replayed: false,
        told: undefined,
        words: asked,
      };
      out.current = run;
      setAnswer(freshAnswer(asked, false));
      // The request is not aborted with the run: Dispatch may already have started it, so a run
      // the person typed past while it was out is cancelled the moment its id is known.
      const input = { context: contextNow.current, project: askedOf, words: asked };
      api.createGoingRequest(input, bounds()).then(
        (request) => {
          run.id = request.id;
          if (out.current !== run) {
            cancelRun(run, request.id);
            return;
          }
          setAnswer((current) =>
            current?.words === asked && !current.replayed
              ? { ...current, runId: request.id }
              : current
          );
          follow(run, request.id, request.created_at);
        },
        (error: unknown) => {
          if (out.current !== run) {
            // A stop that let the run go while its request was out reached Dispatch only where
            // Dispatch refused the request (an `ApiError` below 500), as it then started no run
            // of it. Any other failure - a dropped connection (`NetworkError`), a silence past the
            // deadline (`RequestTimeoutError`), a 5xx - may follow a request that landed, whose
            // run goes on with no id to cancel it by, so the stop did not reach Dispatch.
            run.told?.(error instanceof ApiError && error.status < 500);
            return;
          }
          run.ended = true;
          setAnswer((current) =>
            current?.words === asked && !current.replayed
              ? unreachableAnswer(current, error)
              : current
          );
        }
      );
    },
    [bounds, cancelRun, follow]
  );

  // Every change of the words cancels the run out, and the pause after the last of them asks
  // the next: the same wait the meaning search makes, so a question is asked only of words the
  // person stopped on.
  useEffect(() => {
    // The run before answers words the person has typed past, so it is cancelled and its answer
    // let go; the replay stays only while the box is still empty. Where the bar asks the words
    // now in the box, a newer question takes the run's place, and its cancel says so
    // (`"superseded"`); an emptied box, or words the bar asks nothing of, stop it. What the panel
    // keeps of it the render the words changed in worked out already (`keeping`).
    if (out.current?.replayed !== true || words !== "") {
      stop(enabled ? "superseded" : undefined);
    }
    setAnswer((current) => (current?.replayed === true && words === "" ? current : undefined));
    if (!enabled) {
      return;
    }
    const timer = window.setTimeout(() => ask(words, project), MEANING_PAUSE_MS);
    return () => window.clearTimeout(timer);
  }, [ask, enabled, project, stop, words]);

  // The bar opens with an empty box: the last run that answered is drawn again, from its stream's
  // first frame, until the person types.
  useEffect(() => {
    const kept = lastAnsweredRun();
    if (kept === undefined) {
      return;
    }
    const run: OutRun = {
      controller: new AbortController(),
      ended: false,
      id: kept.id,
      reason: undefined,
      replayed: true,
      told: undefined,
      words: kept.words,
    };
    out.current = run;
    setAnswer(freshAnswer(kept.words, true, kept.id));
    follow(run, kept.id, undefined);
  }, [follow]);

  // Closing the bar cancels the run it has out.
  useEffect(() => stop, [stop]);

  const current = answerTo(answer, words);
  return {
    answer: current,
    drop,
    earlier: current !== undefined && answerArrived(current) ? undefined : keeping.answer,
    stopAnswer,
    stoppable: current !== undefined && !current.replayed && !answerSettled(current),
  };
}
