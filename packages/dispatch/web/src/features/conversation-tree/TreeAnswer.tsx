import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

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
  "block w-full resize-none bg-transparent p-0 text-page-ink outline-none placeholder:text-page-quiet forced-colors:outline-1 forced-colors:outline-solid";

export function TreeAnswer({
  askId,
  issueKey,
  answering,
  onClose,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly answering: boolean;
  readonly onClose: () => void;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  const box = useRef<HTMLDivElement>(null);
  const held = useRef(0);
  useLayoutEffect(() => {
    if (box.current !== null) held.current = box.current.offsetHeight;
  });
  if (ask === undefined) return null;
  if (ask.state !== "open") return <div aria-hidden style={{ height: held.current }} />;
  return (
    <div className="py-2" ref={box}>
      <AnswerForm answering={answering} ask={ask} onClose={onClose} />
    </div>
  );
}

function AnswerForm({
  ask,
  answering,
  onClose,
}: {
  readonly ask: IssueAskRow;
  readonly answering: boolean;
  readonly onClose: () => void;
}): ReactNode {
  const form = useAskAnswerForm({ ask, getAskThread, readThread: false });
  const text = useAnswerWords(form.words);
  const { answerFieldRef } = form;
  const [tried, setTried] = useState(false);
  useLayoutEffect(() => {
    if (!answering) return;
    const field = answerFieldRef.current?.textarea();
    if (field === undefined || field === null || field.form?.contains(document.activeElement)) {
      return;
    }
    field.focus({ preventScroll: true });
    field.scrollIntoView({ block: "nearest" });
  }, [answerFieldRef, answering]);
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
      data-ask-answer-form={ask.id}
      data-tree-answering={ask.id}
      onSubmit={(event) => {
        setTried(refusal !== null);
        form.submit(event);
      }}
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
      <div className="mt-1 flex min-h-6 min-w-0 items-center gap-2 text-xs">
        <span className={answering || form.answerOut ? "shrink-0" : "invisible shrink-0"}>
          <Button
            data-ask-action=""
            onClickCapture={() => setTried(refusal !== null)}
            pending={form.answerOut}
            refused={refusal ?? undefined}
            type="submit"
            variant="secondary-small"
          >
            {form.answerOut ? ASK_FORM_WORDS.answering : ASK_FORM_WORDS.answer}
          </Button>
        </span>
        {tried && refusal !== null ? (
          <span className="min-w-0 text-page-failed" data-tree-answer-refused="" role="status">
            {refusal}
          </span>
        ) : null}
      </div>
      {form.answerFailure === null ? null : <QueryError message={form.answerFailure.message} />}
    </form>
  );
}
