import {
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SERVER_BUSY,
} from "@legion/contracts";
import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { Link } from "react-router-dom";

import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { ItemChip } from "../../refs/ItemChip";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { nodeRouteFromHref } from "../../refs/routes";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { useFollowInPlace } from "../../refs/useFollowInPlace";
import { ANSWER_WITHDRAWN_WORDS, MODEL_UNREACHABLE_WORDS, NO_MODEL_WORDS } from "../answer-status";
import { useWaitWords } from "../useWaitWords";
import { answerSettled, type GoingAnswer } from "./useGoingAnswer";

const noteClassName = `text-xs ${textMutedOnSurface}`;

const FAILURE_WORDS: Readonly<Record<string, string>> = {
  [GOING_ERROR_ANSWER_DID_NOT_ARRIVE]: "The model did not reply.",
  [GOING_ERROR_ANSWER_FAILED]: MODEL_UNREACHABLE_WORDS,
  [GOING_ERROR_ANSWER_WITHDRAWN]: ANSWER_WITHDRAWN_WORDS,
  [GOING_ERROR_NO_MODEL_CONFIGURED]: NO_MODEL_WORDS,
  [GOING_ERROR_SERVER_BUSY]: "Dispatch was too busy to finish this answer. Ask again.",
};

/** The note of an answer the person stopped. */
const STOPPED_WORDS = "You stopped this answer.";

function note(kind: string, words: string, role?: "status" | "alert"): ReactNode {
  return (
    <p
      className={role === "alert" ? `text-xs ${dangerText}` : noteClassName}
      data-testid={`going-answer-${kind}`}
      role={role}
    >
      {words}
    </p>
  );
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
 * settled, and says the person stopped it. Nothing the card draws writes anything or opens the
 * panel by itself.
 *
 * The text is the stream's `text` frames drawn through the page's markdown renderer as plain
 * text: the server escaped every punctuation byte of it, so no link, image, tag or code span
 * comes of anything the model wrote. The text's links are its `item` frames: an issue an item
 * frame names is its chip (design v3, state 4), once, in the text where the text writes its key -
 * the one reference the renderer reads in it - and beneath the text where it does not, as is every
 * other item, by its title, but for an item of an issue the text draws as its chip. A caller
 * that has a structured result supplies its own rendered content below the prose. Each line
 * below says what the stream said about the answer: that it waits for
 * the model service until a time, while it does and answers the words in the box now, until that
 * time has passed (`useWaitWords`), that it was cut, that the server changed it, that the model
 * wrote none, that it rests on no source, that it failed, or that the person stopped it. A
 * failure says why and, where the card offers Open in panel, its one next step (`errorText`),
 * which that button is.
 *
 * An answer to words the person has typed past (`stale`) is drawn as it stood when they typed
 * on, its links, block and lines with it, inside a dashed outline with its text muted, under a
 * line naming the words it answers - and, where its run was still writing it then, saying it
 * stopped before it finished, so part of an answer never reads as the whole - until the next
 * answer has something of its own to draw. That line is a status, so a screen reader hears it
 * once, and the answer, which is in no live region, is not read out again; the panel is not busy
 * while it shows, as nothing more of it is coming.
 */
interface AnswerViewProps {
  readonly answer: GoingAnswer;
  readonly children?: ReactNode;
  readonly onPaint?: () => void;
  readonly onStop: (() => void) | undefined;
}

interface AnswerPresentation {
  readonly stale?: boolean;
  readonly intro?: ReactNode;
  readonly action?: ReactNode;
  readonly errorStep?: string | undefined;
}

export function AnswerPanel({
  onOpenInPanel,
  stale,
  ...view
}: AnswerViewProps & {
  readonly onOpenInPanel: (() => void) | undefined;
  readonly stale: boolean;
}): ReactNode {
  const { answer } = view;
  const offered = onOpenInPanel !== undefined && answer.error !== GOING_ERROR_NO_MODEL_CONFIGURED;
  return (
    <ShortAnswerPanel
      {...view}
      presentation={{
        stale,
        errorStep:
          offered && answer.error !== GOING_ERROR_SERVER_BUSY
            ? " Ask for the full answer."
            : undefined,
        intro: (
          <>
            {answer.replayed ? (
              <p className={`mb-2 ${noteClassName}`} data-testid="going-answer-replayed">
                Your last question: “{answer.words}”
              </p>
            ) : null}
            {stale ? (
              <p className={`mb-2 ${noteClassName}`} data-testid="going-answer-stale" role="status">
                Answer to your earlier words: “{answer.words}”
                {answerSettled(answer) ? null : ", stopped before it finished"}
              </p>
            ) : null}
          </>
        ),
        action: offered ? (
          <button
            className={secondaryButtonCompact}
            data-testid="going-answer-open"
            onClick={onOpenInPanel}
            type="button"
          >
            Open in panel
          </button>
        ) : null,
      }}
    />
  );
}

export function ShortAnswerPanel({
  answer,
  children,
  onPaint,
  onStop,
  presentation,
}: AnswerViewProps & { readonly presentation?: AnswerPresentation }): ReactNode {
  useLayoutEffect(() => onPaint?.(), [onPaint]);
  const stale = presentation?.stale === true;
  const actions =
    onStop !== undefined || (presentation?.action !== undefined && presentation.action !== null);
  const answering = !stale && !answerSettled(answer);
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
        className={`max-h-[28vh] overflow-y-auto px-3 pt-3 text-sm ${actions ? "pb-1" : "pb-3"}`}
        data-testid="going-answer-body"
      >
        {presentation?.intro}
        <AnswerBody answer={answer} errorStep={presentation?.errorStep} stale={stale}>
          {children}
        </AnswerBody>
      </div>
      {actions ? (
        <div className="flex justify-end gap-2 px-3 pt-1 pb-3">
          {onStop === undefined ? null : (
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
          )}
          {presentation?.action}
        </div>
      ) : null}
    </section>
  );
}

function AnswerBody({
  answer,
  children,
  errorStep,
  stale,
}: {
  readonly answer: GoingAnswer;
  readonly children?: ReactNode;
  readonly errorStep?: string | undefined;
  readonly stale: boolean;
}): ReactNode {
  const follow = useFollowInPlace();
  // What the line of the wait says while the answer to the words in the box waits on a 429 whose
  // time has not passed.
  const wait = useWaitWords(!stale && !answerSettled(answer) ? answer.waitingUntil : undefined);
  // An answer that ended citing nothing and drawing no block rests on no source of Dispatch's; a
  // block is filled from a read the server made, so an answer that draws one rests on that read.
  // One the model wrote no text for says that instead, and its end frame's count of nothing says
  // nothing more.
  const restsOnNothing =
    answer.end?.items === 0 && (children === undefined || children === null) && !answer.none;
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
      {/* biome-ignore lint/a11y/noStaticElementInteractions: Only the links in the answer are interactive. */}
      {/* biome-ignore lint/a11y/useKeyWithClickEvents: Enter on a link produces its own click. */}
      <div
        className={stale ? `rounded-lg border border-dashed px-3 py-2 ${borderStrong}` : undefined}
        onClick={follow}
      >
        {!answerSettled(answer) && answer.text === ""
          ? note("status", "Answering…", "status")
          : null}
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
                taskComments={WHOLE_TEXT}
              />
            </div>
          </div>
        )}
        {children}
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
          {wait === undefined ? null : note("wait", wait, "status")}
          {answer.none ? note("none", "no answer found", "status") : null}
          {answer.cut === undefined ? null : note("cut", `answer cut to ${answer.cut} words`)}
          {answer.changed === undefined ? null : note("changed", changedText(answer.changed))}
          {answer.replaced ? note("replaced", "Dispatch replaced the first answer.") : null}
          {restsOnNothing ? note("no-source", "This answer rests on no source.") : null}
          {answer.state === "stopped"
            ? note(
                "stopped",
                answer.stopFailed ? "Your stop did not reach Dispatch." : STOPPED_WORDS,
                "status"
              )
            : null}
          {answer.error === undefined
            ? null
            : note(
                "error",
                (FAILURE_WORDS[answer.error] ?? "Dispatch could not write a short answer.") +
                  (errorStep ?? ""),
                "alert"
              )}
          {answer.unreachable === undefined
            ? null
            : note("unreachable", `Could not ask for an answer: ${answer.unreachable}`, "alert")}
        </div>
      </div>
    </>
  );
}
