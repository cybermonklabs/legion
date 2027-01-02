import type { CreateProjectInput } from "@legion/contracts";
import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, Field, Input } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useRef, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { projectDefaultAssigneesQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { heldField } from "../../components/held-press";
import { listFieldLabel } from "../../components/list-field-look";
import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { AppDialogActions } from "../shell/AppDialog";
import { ModalForm } from "../shell/ModalForm";
import { writeFailure } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export function NewProjectDialog({
  onClose,
  restoreFocusTo,
}: {
  readonly onClose: () => void;
  readonly restoreFocusTo: () => HTMLElement | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const keyBox = useRef<HTMLInputElement>(null);
  const [key, setKey] = useState("");
  const [name, setName] = useState("");
  const [picked, setPicked] = useState<string>();
  const [picking, setPicking] = useState(false);
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const assignee = picked ?? viewer;
  const submitGuard = useSubmitGuard();
  const create = useKeyedWrite({
    inline: true,
    label: (input: CreateProjectInput) => `New project ${input.key}`,
    method: "POST",
    onSettled: () => submitGuard.release(),
    onSuccess: (made) => {
      void queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey });
      void queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey });
      if (made !== null) {
        onClose();
        return;
      }
      setKey("");
      setName("");
      setPicked(undefined);
    },
    write: (input, bounds) => api.createProject(input, bounds),
  });
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const named = name.trim();
    if (key === "" || named === "" || assignee === undefined) return;
    submitGuard.guard(() => create.mutate({ default_assignee: assignee, key, name: named }));
  };
  const failure = writeFailure(
    create,
    "the new project",
    "made",
    apiErrorMessage(create.error, "Could not create the project.")
  );
  return (
    <ModalForm
      initialFocusRef={keyBox}
      onCancel={onClose}
      onSubmit={submit}
      restoreFocusTo={restoreFocusTo}
      title="New project"
    >
      <Field description="Each issue takes it: CORE-1, CORE-2." label="Key">
        <Input
          {...heldField(create.isPending)}
          mono
          onChange={(event) => {
            create.forgetUnanswered();
            setKey(event.target.value.trim().toUpperCase());
          }}
          placeholder="CORE"
          ref={keyBox}
          required
          value={key}
        />
      </Field>
      <Field label="Name">
        <Input
          {...heldField(create.isPending)}
          maxLength={PROJECT_NAME_MAX}
          onChange={(event) => setName(event.target.value)}
          placeholder="Core platform"
          required
          value={name}
        />
      </Field>
      <div className={listFieldLabel}>
        <span aria-hidden="true">Default assignee</span>
        <PeoplePicker
          disabled={create.isPending || assignee === undefined}
          label="Default assignee"
          mode="single"
          onOpenChange={setPicking}
          onPick={setPicked}
          open={picking}
          rows={(logins) => peopleWith(assignee, logins)}
          triggerSizing="fill"
          value={assignee}
        />
        <p className={`font-normal ${textMutedOnSurface}`}>
          Also becomes the owner of the project.
        </p>
      </div>
      {create.unanswered === undefined ? null : (
        <LandedWithoutAnswer what={`Project ${create.unanswered.variables.key}`} />
      )}
      {create.isError ? (
        <QueryError
          message={failure.message}
          onRetry={failure.retryable ? () => submitGuard.retryLast(create) : undefined}
          retrying={create.isPending}
        />
      ) : null}
      <AppDialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <Button pending={create.isPending} type="submit" variant="primary">
          Create project
        </Button>
      </AppDialogActions>
    </ModalForm>
  );
}
