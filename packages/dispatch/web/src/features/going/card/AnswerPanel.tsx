import {
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SERVER_BUSY,
  GOING_ERROR_SERVER_RESTARTED,
} from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
} from "../../../theme/shell-classes";
import { ItemChip } from "../../refs/ItemChip";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { nodeRouteFromHref } from "../../refs/routes";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { AnswerBlock } from "../../search/blocks/AnswerBlock";
import { endWords } from "../run-states";
import { useWaitWords } from "../useWaitWords";
import { answerSettled, type GoingAnswer } from "./useGoingAnswer";

const noteClassName = `text-xs ${textMutedOnSurface}`;

const RUN_FAILURES: Readonly<Record<string, string>> = {
  [GOING_ERROR_ANSWER_FAILED]: "MODEL_FAILED",
  [GOING_ERROR_ANSWER_WITHDRAWN]: GOING_ERROR_ANSWER_WITHDRAWN,
  [GOING_ERROR_NO_MODEL_CONFIGURED]: "NO_MODEL",
};

const FULL_ANSWER_STEP = "Ask for the full answer.";

const CARD_FAILURES: Readonly<Record<string, { readonly text: string; readonly step: boolean }>> = {
  [GOING_ERROR_ANSWER_DID_NOT_ARRIVE]: { step: true, text: "The model did not reply." },
  [GOING_ERROR_SERVER_BUSY]: {
    step: false,
    text: "Dispatch was too busy to finish this answer. Ask again.",
  },
  [GOING_ERROR_SERVER_RESTARTED]: { step: false, text: "Dispatch restarted before this answer finished. Ask again." },
};

const STOPPED_WORDS = "You stopped this answer.";

function errorText(code: string, offered: boolean): string {
  const own = CARD_FAILURES[code];
  const reason = RUN_FAILURES[code];
  const words = reason === undefined ? undefined : endWords("failed", reason, "", "");
  if (words?.noModel === true) return words.text;
  const text = own?.text ?? words?.text ?? "Dispatch could not write a short answer.";
  return offered && own?.step !== false ? `${text} ${FULL_ANSWER_STEP}` : text;
}

function changedText(dropped: number): string {
  return dropped === 1
    ? "the answer changed: a link was dropped"
    : `the answer changed: ${dropped} links, images or tags were dropped`;
}

function writesKey(text: string, key: string): boolean {
  return text
    .replace(/\\(.)/gu, "$1")
    .split(/(?<![\w-])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![\w-])/u)
    .some((part, index) => index % 2 === 1 && part === key);
}

function issueOf(href: string): string | undefined {
  const route = nodeRouteFromHref(href);
  return route !== undefined && "key" in route ? route.key : undefined;
}

export function AnswerPanel({
  answer,
  onOpenInPanel,
  onStop,
  stale,
}: {
  readonly answer: GoingAnswer;
  readonly onOpenInPanel: (() => void) | undefined;
  readonly onStop: (() => void) | undefined;
  readonly stale: boolean;
}): ReactNode {
  const answering = !stale && !answerSettled(answer);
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
      {}
      <div
        className={`max-h-[28vh] overflow-y-auto px-3 pt-3 text-sm ${offered || stoppable ? "pb-1" : "pb-3"}`}
        data-testid="going-answer-body"
      >
        <AnswerBody answer={answer} offered={offered} stale={stale} />
      </div>
      {offered || stoppable ? (
        <div className="flex justify-end gap-2 px-3 pt-1 pb-3">
          {stoppable ? (
            <Button
              data-testid="going-answer-stop"
              onClick={onStop}
              onMouseDown={(event) => event.preventDefault()}
              type="button"
              variant="secondary-compact"
            >
              Stop
            </Button>
          ) : null}
          {offered ? (
            <Button
              data-testid="going-answer-open"
              onClick={onOpenInPanel}
              type="button"
              variant="secondary-compact"
            >
              Open in panel
            </Button>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function AnswerBody({
  answer,
  offered,
  stale,
}: {
  readonly answer: GoingAnswer;
  readonly offered: boolean;
  readonly stale: boolean;
}): ReactNode {
  const stopped = stale && !answerSettled(answer);
  const wait = useWaitWords(!stale && !answerSettled(answer) ? answer.waitingUntil : undefined);
  const restsOnNothing =
    answer.end !== undefined &&
    answer.end.items === 0 &&
    answer.block === undefined &&
    !answer.none;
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
        {answer.block === undefined ? null : (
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
          {answer.state === "stopped" ? (
            <p className={noteClassName} data-testid="going-answer-stopped" role="status">
              {answer.stopFailed ? "Your stop did not reach Dispatch." : STOPPED_WORDS}
            </p>
          ) : null}
          {answer.error === undefined ? null : (
            <p className={`text-xs ${dangerText}`} data-testid="going-answer-error" role="alert">
              {errorText(answer.error, offered)}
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
