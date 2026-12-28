import type { AgentStreamQuestion } from "@legion/contracts";
import type { ReactNode } from "react";

import { textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { MODE_LABELS } from "../../conversation/delivery";
import type { QuestionForm } from "../native-question";
import { LeftOut } from "./left-out";
import { keyedByWords } from "./word-keys";

function QuestionWords({ question }: { question: AgentStreamQuestion }): ReactNode {
  return (
    <>
      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question.question}</p>
      {question.choices.length === 0 ? null : (
        <ul className="list-disc pl-6">
          {keyedByWords(question.choices, (choice) => choice).map(([key, choice]) => (
            <li key={key}>{choice}</li>
          ))}
        </ul>
      )}
      <LeftOut count={question.omitted} item={["choice", "choices"]} />
    </>
  );
}

export function FormWords({ form }: { form: QuestionForm }): ReactNode {
  return (
    <>
      {keyedByWords(form.questions, (question) => question.question).map(([key, question]) => (
        <QuestionWords key={key} question={question} />
      ))}
      <LeftOut count={form.omitted} item={["question", "questions"]} />
    </>
  );
}

export function QuestionNotice({
  form,
  titled,
}: {
  form: QuestionForm;
  titled: boolean;
}): ReactNode {
  return (
    <div className="space-y-2 pt-2 pb-1" data-testid="agent-native-question">
      {titled ? <p className="text-xs font-semibold">Question from the agent</p> : null}
      <FormWords form={form} />
      <p className={`text-xs ${textSecondaryOnCanvas}`}>
        Reply in the message box with Delivery mode set to <strong>{MODE_LABELS.steer}</strong>. If
        this question stays here after your message is sent, the form is still open, and the agent
        reads your message only once the form is answered or closed where the session runs.
      </p>
    </div>
  );
}
