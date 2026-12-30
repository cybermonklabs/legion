import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, Field, Input } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useRef, useState } from "react";

import { ModalForm } from "../shell/ModalForm";

const NO_NAME = "Type a name first.";

export function EpicNameDialog({
  title,
  initial = "",
  submitLabel,
  onCancel,
  onSubmit,
}: {
  title: string;
  initial?: string;
  submitLabel: string;
  onCancel: () => void;
  onSubmit: (name: string, control: HTMLElement) => void;
}): ReactNode {
  const nameRef = useRef<HTMLInputElement>(null);
  const [name, setName] = useState(initial);
  const trimmed = name.trim();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const { currentTarget, nativeEvent } = event;
    const submitter = nativeEvent instanceof SubmitEvent ? nativeEvent.submitter : null;
    if (trimmed !== "") onSubmit(trimmed, submitter ?? currentTarget);
  };
  return (
    <ModalForm initialFocusRef={nameRef} onCancel={onCancel} onSubmit={submit} title={title}>
      <Field label="Name">
        <Input
          maxLength={ISSUE_TITLE_MAX}
          onChange={(event) => setName(event.target.value)}
          ref={nameRef}
          value={name}
        />
      </Field>
      <div className="flex items-center justify-end gap-2 xl:any-pointer-coarse:pt-1">
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          refused={trimmed === "" ? NO_NAME : undefined}
          tabIndex={trimmed === "" ? -1 : undefined}
          title={trimmed === "" ? NO_NAME : undefined}
          type="submit"
          variant="primary"
        >
          {submitLabel}
        </Button>
      </div>
    </ModalForm>
  );
}
