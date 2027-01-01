import { Button, Field, Textarea } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useRef, useState } from "react";

import { QueryError, type QueryErrorProps } from "../../../components/QueryError";
import { ModalForm } from "../../shell/ModalForm";
import { DEFAULT_PROMPT } from "./words";

const PROMPT_MAX = 4000;

export function QuestionDialog({
  failure,
  onCancel,
  onSave,
  pending,
  prompt,
  restoreFocusTo,
}: {
  failure?: Pick<QueryErrorProps, "message" | "onRetry"> | undefined;
  onCancel: () => void;
  onSave: (prompt: string) => void;
  pending: boolean;
  prompt: string;
  restoreFocusTo: () => HTMLElement | undefined;
}): ReactNode {
  const box = useRef<HTMLTextAreaElement>(null);
  const [text, setText] = useState(prompt);
  const trimmed = text.trim();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (trimmed !== "" && !pending) onSave(trimmed);
  };
  return (
    <ModalForm
      initialFocusRef={box}
      onCancel={onCancel}
      onSubmit={submit}
      restoreFocusTo={restoreFocusTo}
      title="The question for this check-in"
    >
      <Field label="Question">
        <Textarea
          maxLength={PROMPT_MAX}
          onChange={(event) => setText(event.target.value)}
          ref={box}
          rows={6}
          value={text}
        />
      </Field>
      {failure === undefined ? null : <QueryError {...failure} />}
      <div className="flex flex-wrap items-center justify-end gap-2">
        {trimmed === DEFAULT_PROMPT ? null : (
          <Button onClick={() => setText(DEFAULT_PROMPT)} variant="ghost">
            Use the usual question
          </Button>
        )}
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          pending={pending}
          refused={trimmed === "" ? "Write a question first." : undefined}
          type="submit"
          variant="primary"
        >
          {pending ? "Saving…" : "Save"}
        </Button>
      </div>
    </ModalForm>
  );
}
