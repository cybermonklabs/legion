import { Button, Field, Textarea } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { NOTHING_KEPT } from "../../../components/field-arrival";
import { ChangedMeanwhile } from "../../../components/InPlaceField";
import { QueryError, type QueryErrorProps } from "../../../components/QueryError";
import { ModalForm } from "../../shell/ModalForm";
import { DEFAULT_PROMPT, ownPrompt, STANDARD_FORM_NOTE } from "./words";

const PROMPT_MAX = 4000;

interface Draft {
  // The stored question as the box showed it when the person began to type over it.
  readonly over: string;
  readonly text: string;
}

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
  const noticeId = useId();
  const stored = ownPrompt(prompt);
  const [draft, setDraft] = useState<Draft | undefined>(undefined);
  const [kept, setKept] = useState(NOTHING_KEPT);
  useEffect(() => {
    if (draft === undefined || draft.over === stored) return;
    const typed = draft.text.trim();
    if (typed !== draft.over && typed !== stored) {
      setKept((mine) => [typed, ...mine.filter((one) => one !== typed)]);
    }
    setDraft(undefined);
  }, [draft, stored]);
  const choose = (text: string | undefined) => {
    setKept(NOTHING_KEPT);
    setDraft(text === undefined ? undefined : { over: stored, text });
    box.current?.focus();
  };
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (pending || kept.length > 0) return;
    const typed = draft?.text.trim();
    if (typed === undefined || typed === draft?.over) onCancel();
    else onSave(typed === "" ? DEFAULT_PROMPT : typed);
  };
  return (
    <ModalForm
      initialFocusRef={box}
      onCancel={onCancel}
      onSubmit={submit}
      restoreFocusTo={restoreFocusTo}
      title="The question for this check-in"
    >
      <Field
        describedBy={kept.length === 0 ? undefined : noticeId}
        description={STANDARD_FORM_NOTE}
        label="Question"
      >
        <Textarea
          maxLength={PROMPT_MAX}
          onChange={(event) => setDraft({ over: draft?.over ?? stored, text: event.target.value })}
          // As in the comment editor, the box waits for the person's choice, so no typing can stand
          // beside the kept text and be dropped by either choice.
          readOnly={kept.length > 0}
          ref={box}
          rows={6}
          value={draft?.text ?? stored}
        />
      </Field>
      {kept.length === 0 ? null : (
        <ChangedMeanwhile
          by="elsewhere"
          id={noticeId}
          label="Question"
          mine={kept}
          onKeepTheirs={() => choose(undefined)}
          onUse={choose}
        />
      )}
      {failure === undefined ? null : <QueryError {...failure} />}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          pending={pending}
          refused={kept.length === 0 ? undefined : "Choose your text or the new one first."}
          type="submit"
          variant="primary"
        >
          Save
        </Button>
      </div>
    </ModalForm>
  );
}
