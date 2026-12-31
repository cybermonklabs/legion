import {
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SERVER_BUSY,
  GOING_ERROR_SERVER_RESTARTED,
} from "@legion/contracts/going";
import { Button } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { Link } from "react-router-dom";

import { textPrimaryOnSurface } from "../../../theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  linkHoverText,
  linkText,
  surfaceBg,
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
  [GOING_ERROR_SERVER_RESTARTED]: "Dispatch restarted before this answer finished. Ask again.",
};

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

interface AnswerViewProps {
  readonly answer: GoingAnswer;
  readonly children?: ReactNode;
  readonly onPaint?: () => void;
  readonly onStop: (() => void) | undefined;
}

interface AnswerPresentation {
  readonly stale?: boolean;
  readonly namesWords?: boolean;
  readonly onOpenInPanel?: (() => void) | undefined;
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
          offered &&
          answer.error !== GOING_ERROR_SERVER_BUSY &&
          answer.error !== GOING_ERROR_SERVER_RESTARTED
            ? " Ask for the full answer."
            : undefined,
        namesWords: true,
        onOpenInPanel: offered ? onOpenInPanel : undefined,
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
  const onOpenInPanel = presentation?.onOpenInPanel;
  const foot = answer.state === "ended" ? footWords(answer) : undefined;
  const actions = onStop !== undefined || onOpenInPanel !== undefined || foot !== undefined;
  const answering = !stale && !answerSettled(answer);
  return (
    <section
      aria-busy={answering}
      aria-label="Answer"
      className={`shrink-0 rounded-lg border ${borderDefault} ${surfaceBg}`}
      data-run={answer.runId}
      data-state={stale ? "stale" : answer.state}
      data-testid="going-answer"
    >
      <div
        className={`max-h-[28vh] overflow-y-auto px-3 pt-2 text-sm ${actions ? "pb-1" : "pb-2"}`}
        data-testid="going-answer-body"
      >
        {presentation?.namesWords === true ? (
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
        ) : null}
        <AnswerBody answer={answer} errorStep={presentation?.errorStep} stale={stale}>
          {children}
        </AnswerBody>
      </div>
      {actions ? (
        <div className="flex flex-wrap items-center justify-end gap-2 px-3 pt-1 pb-2">
          {foot === undefined ? null : (
            <p className={`mr-auto text-xs ${textMutedOnSurface}`} data-testid="going-answer-foot">
              {foot}
            </p>
          )}
          {onStop === undefined ? null : (
            <Button
              data-testid="going-answer-stop"
              onClick={onStop}
              onMouseDown={(event) => event.preventDefault()}
              type="button"
              variant="secondary-compact"
            >
              Stop
            </Button>
          )}
          {onOpenInPanel === undefined ? null : (
            <Button
              data-testid="going-answer-open"
              onClick={onOpenInPanel}
              type="button"
              variant="secondary-compact"
            >
              Open in panel
            </Button>
          )}
        </div>
      ) : null}
    </section>
  );
}

function footWords(answer: GoingAnswer): string | undefined {
  if (answer.end === undefined) return undefined;
  const { items } = answer.end;
  const read = items === 0 ? "no items" : items === 1 ? "1 item" : `${items} items`;
  const took =
    answer.tookMs === undefined ? "" : ` · in ${Math.max(1, Math.round(answer.tookMs / 1000))} s`;
  return `Short answer · read ${read}${took}`;
}

const GENERAL_KNOWLEDGE = [
  "The full answer answers this from general knowledge.",
  "The full answer answers the rest from general knowledge.",
];

const ESCAPED_PUNCTUATION = /\\([!-/:-@[-`{-~])/gu;

function answersFromGeneralKnowledge(markdown: string): boolean {
  const said = markdown.replace(ESCAPED_PUNCTUATION, "$1");
  return GENERAL_KNOWLEDGE.some((sentence) => said.includes(sentence));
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
  const wait = useWaitWords(!stale && !answerSettled(answer) ? answer.waitingUntil : undefined);
  const restsOnNothing =
    answer.end?.items === 0 &&
    (children === undefined || children === null) &&
    !answer.none &&
    !answersFromGeneralKnowledge(answer.text);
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
          <div
            className={`line-clamp-3 min-w-0 ${stale ? textMutedOnSurface : textPrimaryOnSurface}`}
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
