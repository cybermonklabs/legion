import { useQuery } from "@tanstack/react-query";
import type { MouseEvent, ReactNode } from "react";

import { askThreadQuery, issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { AskAnswerHistory } from "../ask-body/AskCompletionCard";
import { mayTakeBackAnswer } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { markdownText } from "../ask-body/ask-text";
import { putBackTakenWords } from "../inbox/answer-drafts";
import { useTakeBackAnswer } from "../inbox/take-back-answer";

/** Take back in an answer row's own menu: its press, and whether the second after another write
 *  of the ask holds it. */
export interface MenuTakeBack {
  readonly held: boolean;
  readonly press: (press: MouseEvent<HTMLElement>) => void;
}

function AnswerRowTakeBack({
  ask,
  holdsFocus,
  menu,
  onTakenBack,
}: {
  readonly ask: IssueAskRow;
  readonly holdsFocus: () => boolean;
  readonly menu: (takeBack: MenuTakeBack | undefined) => ReactNode;
  readonly onTakenBack: (focus: boolean) => void;
}): ReactNode {
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const thread = useQuery({ ...askThreadQuery(ask.id), enabled: false });
  const { control, failure, pending } = useTakeBackAnswer({
    answer: mayTakeBackAnswer(ask, viewer) ? ask.answer : null,
    answers: thread.data?.answers ?? [],
    ask,
    onTakenBack: ({ answer, ask: from }, focus) => {
      putBackTakenWords(from.id, answer.text);
      onTakenBack(focus || holdsFocus());
    },
  });
  return (
    <>
      {menu(
        control === undefined
          ? undefined
          : {
              held: control.held,
              press: (press) => control.press(press as MouseEvent<HTMLButtonElement>),
            }
      )}
      {pending ? (
        <span
          className="col-span-full min-w-0 py-1 text-xs text-page-quiet"
          data-tree-taking-back=""
          role="status"
        >
          {ASK_RECORD_WORDS.taking_back}
        </span>
      ) : null}
      {failure === null ? null : (
        <span
          className="col-span-full min-w-0 py-1 text-xs font-semibold whitespace-pre-line text-page-failed [overflow-wrap:anywhere]"
          data-tree-refusal=""
          role="alert"
        >
          {failure}
        </span>
      )}
    </>
  );
}

/** The answer row's menu, with Take back for the person who gave the answer: one press takes
 *  the answer back, as Take back in its Edit form does, and the row says while it is out or
 *  why it failed. */
export function TreeRowTakeBack({
  askId,
  holdsFocus,
  issueKey,
  menu,
  onTakenBack,
}: {
  readonly askId: string;
  readonly holdsFocus: () => boolean;
  readonly issueKey: string;
  readonly menu: (takeBack: MenuTakeBack | undefined) => ReactNode;
  readonly onTakenBack: (focus: boolean) => void;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  if (ask === undefined) return menu(undefined);
  return (
    <AnswerRowTakeBack ask={ask} holdsFocus={holdsFocus} menu={menu} onTakenBack={onTakenBack} />
  );
}

/** The history of a question whose answer was taken back, where its row draws no answer form: the
 *  question closed, answered again, or not the reader's to answer. */
export function TreeTakenBackHistory({ askId }: { readonly askId: string }): ReactNode {
  const thread = useQuery(askThreadQuery(askId));
  const read = thread.data;
  const answers = read?.answers ?? [];
  if (read === undefined || !answers.some((answer) => answer.withdrawn_at != null)) return null;
  return (
    <div className="col-span-full min-w-0" data-tree-answer-history="">
      <AskAnswerHistory answers={answers} ask={read.ask} palette="page" renderText={markdownText} />
    </div>
  );
}
