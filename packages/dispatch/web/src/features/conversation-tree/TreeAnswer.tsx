import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { QueryError } from "../../components/QueryError";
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
  const [tried, setTried] = useState(false);
  useLayoutEffect(() => {
    const field = answerFieldRef.current?.textarea();
    field?.focus({ preventScroll: true });
    field?.scrollIntoView({ block: "nearest" });
  }, [answerFieldRef]);
  const type = (body: string) => {
    setTried(false);
    form.words.set(body);
    if (body.trim() !== "" && form.selected.length === 0 && !form.otherSelected) {
      form.toggleOther();
    }
  };
  const refusal = form.answerRefusal;
  return (
    <form
      className="mt-2"
      data-ask-answer-form={ask.id}
      data-tree-answering={ask.id}
      onSubmit={(event) => {
        setTried(refusal !== null);
        form.submit(event);
      }}
    >
      <div className="flex flex-wrap items-end gap-2">
        <div className="min-w-48 flex-1">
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
        </div>
        <Button
          data-ask-action=""
          onClickCapture={() => setTried(refusal !== null)}
          pending={form.answerOut}
          refused={refusal ?? undefined}
          type="submit"
          variant="secondary"
        >
          {form.answerOut ? ASK_FORM_WORDS.answering : ASK_FORM_WORDS.answer}
        </Button>
      </div>
      {tried && refusal !== null ? (
        <p className="pt-1 text-xs text-page-failed" data-tree-answer-refused="" role="status">
          {refusal}
        </p>
      ) : null}
      {form.answerFailure === null ? null : <QueryError message={form.answerFailure.message} />}
    </form>
  );
}
