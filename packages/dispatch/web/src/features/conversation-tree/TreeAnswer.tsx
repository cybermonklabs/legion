import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect } from "react";

import { issueAsksQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { getAskThread } from "../ask-body/ask-writes";
import { MentionField } from "../conversation/MentionField";
import { useAnswerWords, useAskAnswerForm } from "../inbox/useAskAnswerForm";

const ANSWER_BOX = dispatchWritingBox("ask-answer", "ask-answer");

const ANSWER_LOOK =
  "block w-full resize-none rounded-md border border-page-line bg-page-paper px-2 py-1 text-page-ink outline-none placeholder:text-page-quiet";

export function TreeAnswer({
  askId,
  issueKey,
  onClose,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly onClose: () => void;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  if (ask === undefined || ask.state !== "open") return null;
  return <AnswerForm ask={ask} onClose={onClose} />;
}

function AnswerForm({
  ask,
  onClose,
}: {
  readonly ask: IssueAskRow;
  readonly onClose: () => void;
}): ReactNode {
  const form = useAskAnswerForm({ ask, getAskThread, readThread: false });
  const text = useAnswerWords(form.words);
  const { answerFieldRef } = form;
  useLayoutEffect(() => {
    answerFieldRef.current?.textarea()?.focus({ preventScroll: true });
  }, [answerFieldRef]);
  const type = (body: string) => {
    form.words.set(body);
    if (body.trim() !== "" && form.selected.length === 0 && !form.otherSelected) {
      form.toggleOther();
    }
  };
  return (
    <form
      className="mt-2 space-y-2"
      data-ask-answer-form={ask.id}
      data-tree-answering={ask.id}
      onSubmit={(event) => form.submit(event)}
    >
      <MentionField
        askAnswer
        body={text}
        fieldRef={answerFieldRef}
        issueKey={ask.issue_key ?? undefined}
        label={ASK_FORM_WORDS.your_answer}
        labelHidden
        look={ANSWER_LOOK}
        onChange={(change) => type(change.body)}
        onKeyDown={(event) => {
          if (event.key === "Escape") {
            event.preventDefault();
            event.stopPropagation();
            onClose();
            return;
          }
          submitOnModifiedEnter(event);
        }}
        placeholder={form.answerPlaceholder}
        writing={ANSWER_BOX}
      />
      <RefusableButton
        busy={form.answerOut ? ASK_FORM_WORDS.answering : undefined}
        look="secondary-compact"
        refusal={form.answerRefusal}
        type="submit"
        wordsMark={{ "data-ask-action": "" }}
      >
        {ASK_FORM_WORDS.answer}
      </RefusableButton>
      {form.answerFailure === null ? null : <QueryError message={form.answerFailure.message} />}
    </form>
  );
}
