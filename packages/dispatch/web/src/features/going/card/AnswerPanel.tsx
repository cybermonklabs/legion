import {
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_SUPERSEDED,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SERVER_BUSY,
  GOING_ERROR_SERVER_RESTARTED,
} from "@legion/contracts/going";
import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { endWords } from "../going/run-states";
import { useWaitWords } from "../going/useWaitWords";
import { ItemChip } from "../refs/ItemChip";
import { MarkdownBody } from "../refs/MarkdownBody";
import { nodeRouteFromHref } from "../refs/routes";
import { AnswerBlock } from "./blocks/AnswerBlock";
import { answerSettled, type GoingAnswer } from "./useGoingAnswer";

const noteClassName = `text-xs ${textMutedOnSurface}`;

/** The run's failure (`run-states.ts`) that each failure of the short answer is, by the code its
 *  `error` frame carries: the model failed or refused, the Dispatch has no answering model, or
 *  the answer is withdrawn, as a comment or an issue message it read was deleted since, which a
 *  run reads in the same words (`WITHDRAWN_WORDS`). */
const RUN_FAILURES: Readonly<Record<string, string>> = {
  [GOING_ERROR_ANSWER_FAILED]: "MODEL_FAILED",
  [GOING_ERROR_ANSWER_WITHDRAWN]: GOING_ERROR_ANSWER_WITHDRAWN,
  [GOING_ERROR_NO_MODEL_CONFIGURED]: "NO_MODEL",
};

/** The one next step a failed short answer offers: the run of the words, which the line Ask
 *  starts. */
const FULL_ANSWER_STEP = "Ask for the full answer.";

/** Why a short answer ended with `GOING_ERROR_ANSWER_DID_NOT_ARRIVE`: the run's window, as long as
 *  four model calls of a background run may take (spec R16), ended while a model call waited on
 *  its reply, which only a model service that does not reply reaches. A run whose window ended
 *  while no model call waited on a reply ends with `GOING_ERROR_SERVER_BUSY`, whatever its time;
 *  and a run whose server died ends with `GOING_ERROR_SERVER_RESTARTED`. The card says it in words
 *  of its own: a run's `MODEL_CALL_TIME` words say that one model call passed its own time. */
const NO_REPLY_WORDS = "The model did not reply.";

/** The sentence of a short answer its server ended as it shut down
 *  (`GOING_ERROR_SERVER_RESTARTED`): no person stopped it, and asking again answers it on a
 *  server that runs, so it offers no full answer. */
const RESTARTED_WORDS = "Dispatch restarted while it answered. Ask again.";

/** The sentence of a short answer that ended with no model call waiting on its reply
 *  (`GOING_ERROR_SERVER_BUSY`): its window ended while it waited for a model-call slot or on the
 *  quota's pacer, a read the model asked for ran out of time, or its window was spent before its
 *  next model call; or the quota's pacer, or a 429 the model service answered that agentloop did
 *  not or could not wait out, left its call no time. Dispatch was too busy to finish the answer,
 *  and asking again answers it once Dispatch has room, so it offers no full answer. */
const BUSY_WORDS = "Dispatch was too busy to finish this answer. Ask again.";

/** The sentence of a short answer a newer question of the same person replaced
 *  (`GOING_ERROR_ANSWER_SUPERSEDED`): the newer question is the one being answered, so it offers
 *  no full answer. */
const SUPERSEDED_WORDS = "A newer question replaced this answer.";

/** The failures of the short answer the card says in its own sentence, rather than a run's
 *  (`endWords`), by the code its `error` frame carries: the model that did not reply, with the
 *  full answer as its step, and the server that restarted, the server too busy to finish the
 *  answer and the newer question, with none. */
const CARD_FAILURES: Readonly<Record<string, string>> = {
  [GOING_ERROR_ANSWER_DID_NOT_ARRIVE]: `${NO_REPLY_WORDS} ${FULL_ANSWER_STEP}`,
  [GOING_ERROR_ANSWER_SUPERSEDED]: SUPERSEDED_WORDS,
  [GOING_ERROR_SERVER_BUSY]: BUSY_WORDS,
  [GOING_ERROR_SERVER_RESTARTED]: RESTARTED_WORDS,
};

/** The note of an answer the person stopped, with the card's Stop, Esc in the box, or on another
 *  page or tab (`GOING_ERROR_ANSWER_STOPPED`), once Dispatch took the stop. */
const STOPPED_WORDS = "You stopped this answer.";

/** The note of an answer the person stopped here whose stop did not reach Dispatch
 *  (`stopCancel`): its cancel failed twice, or the request that starts its run failed with no
 *  refusal of Dispatch's. The card no longer follows the answer, which Dispatch may still be
 *  writing. */
const STOP_LOST_WORDS = "Your stop did not reach Dispatch, so this answer may go on.";

/**
 * A failed short answer in the reader's words (design v3, rules 1 and 7), by the code its `error`
 * frame carries: why, in the sentence a run's same failure says (`endWords`), or in the card's own
 * where the model did not reply, then its one next step, the full answer. A code this page does
 * not know, one a later Dispatch added, is said in words too, never as the code. A Dispatch with
 * no answering model says the one sentence of state 13 and offers no step, as a run does; an
 * answer its server ended as it shut down, or was too busy to finish, says to ask again, and one a
 * newer question replaced says so, each with no step.
 */
function errorText(code: string): string {
  const own = CARD_FAILURES[code];
  if (own !== undefined) return own;
  const reason = RUN_FAILURES[code];
  const words = reason === undefined ? undefined : endWords("failed", reason, "", "");
  if (words?.noModel === true) return words.text;
  return `${words?.text ?? "Dispatch could not write a short answer."} ${FULL_ANSWER_STEP}`;
}

/** What the server did to the answer, in the reader's words: `dropped` pieces of it - a link, an
 *  image, a tag, an address - were not passed on as the model wrote them. */
function changedText(dropped: number): string {
  return dropped === 1
    ? "the answer changed: a link was dropped"
    : `the answer changed: ${dropped} links, images or tags were dropped`;
}

/** Whether `text`, a text frame's markdown with every punctuation byte escaped, writes `key` as a
 *  word of its own once its escapes are read. */
function writesKey(text: string, key: string): boolean {
  return text
    .replace(/\\(.)/gu, "$1")
    .split(/(?<![\w-])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![\w-])/u)
    .some((part, index) => index % 2 === 1 && part === key);
}

/** The issue an item's `href` belongs to - an issue's own page, its spec, one of its documents,
 *  asks, comments or messages - and undefined for an item of no issue, such as a project's
 *  document. */
function issueOf(href: string): string | undefined {
  const route = nodeRouteFromHref(href);
  return route !== undefined && "key" in route ? route.key : undefined;
}

/**
 * Dispatch's short answer to the words in the bar (R3), drawn as a compact card above the hits
 * (the one layout C1 shows; the card never sits among the rows of the list, so no option of the
 * listbox holds a button). Its text shows at most 3 lines, whatever the answer's length: the card
 * is small by its layout, not by selecting, shortening or rewriting an answer, and the whole
 * answer is the panel's. Under the text, `Open in panel` (`onOpenInPanel`) is a button of its own,
 * which the bar offers only for an answer to the words in the box now - never for one typed past
 * (`stale`), whose words are no longer the question - and which submits those words, as Enter on
 * the line Ask does. Beside it, while the answer to the words in the box is asked or streams,
 * `Stop` (`onStop`) cancels its run, as Esc in the box does - on a `stale` card too, which shows
 * the answer typed past in that answer's place: the card keeps the text, links and block it drew,
 * settled, and says the person stopped it once Dispatch took the cancel, or that the stop did not
 * reach Dispatch where it did not (`stopCancel`). Nothing the card draws writes anything or opens
 * the panel by itself.
 *
 * The text is the stream's `text` frames drawn through the page's markdown renderer as plain
 * text: the server escaped every punctuation byte of it, so no link, image, tag or code span
 * comes of anything the model wrote. The text's links are its `item` frames: an issue an item
 * frame names is its chip (design v3, state 4), once, in the text where the text writes its key -
 * the one reference the renderer reads in it - and beneath the text where it does not, as is every
 * other item, by its title, but for an item of an issue the text draws as its chip. The block,
 * where the answer draws one, follows the text, as its frame follows the text's; a table's column
 * of issue keys links each issue too (`TableBlock`), a key the server's steps put there from the
 * run's own reads. Each line below says what the stream said about the answer: that it waits for
 * the model service until a time, while it does and answers the words in the box now, until that
 * time has passed (`useWaitWords`), that it was cut, that the server changed it, that the model
 * wrote none, that it rests on no source, how fresh the roster it read was, or that it failed - or
 * that the person stopped it, or that their stop did not reach Dispatch. A failure says why and its
 * own next step (`errorText`), which the button is.
 *
 * An answer to words the person has typed past (`stale`) is drawn as it stood when they typed
 * on, its links, block and lines with it, inside a dashed outline with its text muted, under a
 * line naming the words it answers - and, where its run was still writing it then, saying it
 * stopped before it finished, so part of an answer never reads as the whole - until the next
 * answer has something of its own to draw. That line is a status, so a screen reader hears it
 * once, and the answer, which is in no live region, is not read out again; the panel is not busy
 * while it shows, as nothing more of it is coming.
 *
 * The decision the stream carries is no part of the answer, so nothing of it shows here.
 */
export function AnswerPanel({
  answer,
  onOpenInPanel,
  onStop,
  stale,
}: {
  readonly answer: GoingAnswer;
  /** Submits the words in the box as a run in the panel; undefined where the card offers none,
   *  as the bar passes it for a `stale` answer. */
  readonly onOpenInPanel: (() => void) | undefined;
  /** Stops the answer to the words in the box and cancels its run: the card's Stop. The bar
   *  passes it only while that answer can be stopped - asked or streaming - and undefined
   *  otherwise, so the card offers no Stop on an answer that has settled, or on the last answer
   *  drawn again. On a `stale` answer it stops the newer run the pause asked in its place. */
  readonly onStop: (() => void) | undefined;
  /** Whether `answer` answers words the person has typed past. */
  readonly stale: boolean;
}): ReactNode {
  const answering = !stale && !answerSettled(answer);
  // A Dispatch with no answering model says its one sentence and offers no step.
  const offered = onOpenInPanel !== undefined && answer.error !== GOING_ERROR_NO_MODEL_CONFIGURED;
  const stoppable = onStop !== undefined;
  return (
    <section
      aria-busy={answering}
      aria-label="Answer"
      className={`shrink-0 border-b ${borderDefault}`}
      data-run={answer.runId}
      data-state={stale ? "stale" : answer.state}
      data-testid="going-answer"
    >
      {/* The text scrolls inside its own box, short of the buttons, so a tall block or a long
          list of sources never pushes them out of reach. Its padding keeps a link's focus ring
          clear of the box's edge, which would clip it. */}
      <div
        className={`max-h-[28vh] overflow-y-auto px-3 pt-3 text-sm ${offered || stoppable ? "pb-1" : "pb-3"}`}
        data-testid="going-answer-body"
      >
        <AnswerBody answer={answer} stale={stale} />
      </div>
      {offered || stoppable ? (
        <div className="flex justify-end gap-2 px-3 pt-1 pb-3">
          {stoppable ? (
            <button
              className={secondaryButtonCompact}
              data-testid="going-answer-stop"
              onClick={onStop}
              // A press leaves the focus in the box, so the person types on after the stop, and
              // the bar's `onStop` puts it back there after a key's; the button leaves with the
              // answer it stopped.
              onMouseDown={(event) => event.preventDefault()}
              type="button"
            >
              Stop
            </button>
          ) : null}
          {offered ? (
            <button
              className={secondaryButtonCompact}
              data-testid="going-answer-open"
              onClick={onOpenInPanel}
              type="button"
            >
              Open in panel
            </button>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function AnswerBody({
  answer,
  stale,
}: {
  readonly answer: GoingAnswer;
  readonly stale: boolean;
}): ReactNode {
  const stopped = stale && !answerSettled(answer);
  // What the line of the wait says while the answer to the words in the box waits on a 429 whose
  // time has not passed.
  const wait = useWaitWords(!stale && !answerSettled(answer) ? answer.waitingUntil : undefined);
  // An answer that ended citing nothing and drawing no block rests on no source of Dispatch's; a
  // block is filled from a read the server made, so an answer that draws one rests on that read.
  // One the model wrote no text for says that instead, and its end frame's count of nothing says
  // nothing more.
  const restsOnNothing =
    answer.end !== undefined &&
    answer.end.items === 0 &&
    answer.block === undefined &&
    !answer.none;
  // The issues of the item frames whose keys the text writes are drawn there, as their chips,
  // each once however often the text writes its key (`MarkdownBody`); every other item is drawn
  // beneath it, but for an item of an issue the text draws as its chip, such as that issue's spec:
  // the server names such an item by its issue's title, so it would draw that title a second
  // time, as a link of its own, where the chip already opens the issue.
  const inText = useMemo(
    () =>
      answer.items
        .filter((item) => item.kind === "issue" && writesKey(answer.text, item.id))
        .map((item) => item.id),
    [answer.items, answer.text]
  );
  const beneath = answer.items.filter(
    (item) => !inText.includes(item.kind === "issue" ? item.id : (issueOf(item.href) ?? ""))
  );
  // The wrapper is drawn whether or not the answer is stale, so going stale moves no part of the
  // answer to another element: only the wrapper's classes change.
  return (
    <>
      {answer.replayed ? (
        <p className={`mb-2 ${noteClassName}`} data-testid="going-answer-replayed">
          Your last question: “{answer.words}”
        </p>
      ) : null}
      {stale ? (
        <p className={`mb-2 ${noteClassName}`} data-testid="going-answer-stale" role="status">
          Answer to your earlier words: “{answer.words}”
          {stopped ? ", stopped before it finished" : null}
        </p>
      ) : null}
      <div
        className={stale ? `rounded-lg border border-dashed px-3 py-2 ${borderStrong}` : undefined}
      >
        {!answerSettled(answer) && answer.text === "" ? (
          <p className={noteClassName} data-testid="going-answer-status" role="status">
            Answering…
          </p>
        ) : null}
        {answer.text === "" ? null : (
          // The answer carries the ✦ the line on top marks the agent's own words with, so it
          // reads as the agent's answer and not as one more hit (design v3, state 1).
          <div className="flex gap-2">
            <span
              aria-hidden="true"
              className={`shrink-0 text-sm ${textMutedOnSurface}`}
              data-testid="going-answer-mark"
            >
              ✦
            </span>
            <div
              className={`line-clamp-3 min-w-0 flex-1 ${stale ? textMutedOnSurface : textPrimaryOnSurface}`}
              data-testid="going-answer-text"
            >
              <MarkdownBody
                chips
                knownIssueKeys={inText}
                markdown={answer.text}
                referenceText={inText.join(" ")}
                softBreaks="line"
                surface="agent-turn-text"
              />
            </div>
          </div>
        )}
        {answer.block === undefined ? null : (
          // The block is its answer's: what the reader did with it - a table's Show all - goes
          // with that answer, so the next run's table, whose first words and block can reach
          // the page in one render, starts as a table of its own, at its first rows.
          <AnswerBlock block={answer.block} key={answer.runId} />
        )}
        {beneath.length === 0 ? null : (
          <ul
            aria-label="Sources"
            className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
            data-testid="going-answer-items"
          >
            {beneath.map((item) => (
              <li key={item.href}>
                <Link
                  className={
                    item.kind === "issue"
                      ? "no-underline"
                      : `underline ${linkText} ${linkHoverText}`
                  }
                  data-kind={item.kind}
                  data-testid="going-answer-item"
                  to={item.href}
                >
                  {item.kind === "issue" ? (
                    <ItemChip issue={item.id} />
                  ) : item.title === "" ? (
                    item.id
                  ) : (
                    item.title
                  )}
                </Link>
              </li>
            ))}
          </ul>
        )}
        <div className="mt-2 space-y-1">
          {wait === undefined ? null : (
            <p className={noteClassName} data-testid="going-answer-wait" role="status">
              {wait}
            </p>
          )}
          {answer.none ? (
            <p className={noteClassName} data-testid="going-answer-none" role="status">
              no answer found
            </p>
          ) : null}
          {answer.cut === undefined ? null : (
            <p className={noteClassName} data-testid="going-answer-cut">
              answer cut to {answer.cut} words
            </p>
          )}
          {answer.changed === undefined ? null : (
            <p className={noteClassName} data-testid="going-answer-changed">
              {changedText(answer.changed)}
            </p>
          )}
          {answer.replaced ? (
            <p className={noteClassName} data-testid="going-answer-replaced">
              Dispatch replaced the first answer.
            </p>
          ) : null}
          {restsOnNothing ? (
            <p className={noteClassName} data-testid="going-answer-no-source">
              This answer rests on no source.
            </p>
          ) : null}
          {answer.roster === undefined ? null : (
            <p className={noteClassName} data-testid="going-answer-roster">
              {answer.roster.source === "stored"
                ? "live roster unavailable"
                : `roster ${Math.round(answer.roster.age_ms / 1000)} s old`}
            </p>
          )}
          {answer.state === "stopped" && answer.stopCancel === undefined ? (
            <p className={noteClassName} data-testid="going-answer-stopped" role="status">
              {STOPPED_WORDS}
            </p>
          ) : null}
          {answer.stopCancel === "failed" ? (
            <p
              className={`text-xs ${dangerText}`}
              data-testid="going-answer-stop-failed"
              role="alert"
            >
              {STOP_LOST_WORDS}
            </p>
          ) : null}
          {answer.error === undefined ? null : (
            <p className={`text-xs ${dangerText}`} data-testid="going-answer-error" role="alert">
              {errorText(answer.error)}
            </p>
          )}
          {answer.unreachable === undefined ? null : (
            <p
              className={`text-xs ${dangerText}`}
              data-testid="going-answer-unreachable"
              role="alert"
            >
              Could not ask for an answer: {answer.unreachable}
            </p>
          )}
        </div>
      </div>
    </>
  );
}
