import { Button, Field, Textarea } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useRef, useState } from "react";

import { QueryError, type QueryErrorProps } from "../../../components/QueryError";
import { ModalForm } from "../../shell/ModalForm";
import { DEFAULT_PROMPT, ownPrompt, STANDARD_FORM_NOTE } from "./words";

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
  const [text, setText] = useState(() => ownPrompt(prompt));
  const trimmed = text.trim();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!pending) onSave(trimmed === "" ? DEFAULT_PROMPT : trimmed);
  };
  return (
    <ModalForm
      initialFocusRef={box}
      onCancel={onCancel}
      onSubmit={submit}
      restoreFocusTo={restoreFocusTo}
      title="The question for this check-in"
    >
      <Field description={STANDARD_FORM_NOTE} label="Question">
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
        <Button onClick={onCancel}>Cancel</Button>
        <Button pending={pending} type="submit" variant="primary">
          Save
        </Button>
      </div>
    </ModalForm>
  );
}
