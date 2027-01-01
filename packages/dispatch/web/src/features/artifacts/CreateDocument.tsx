import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { api, apiErrorMessage } from "../../api/client";
import type { Artifact } from "../../api/types";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { armHeldClick } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { TitleForm } from "./TitleForm";

export const NEW_DOCUMENT_LABEL = "New document";

export const CLOSED_ISSUE_DOCUMENT_REFUSAL = "This issue is closed. Reopen it to add a document.";

function stoppedCreate(title: string): string {
  return stoppedWriteNote(`the document “${title}”`, "made", {
    anew: "Press Create again: if it was, Dispatch says that title is taken and the list shows the document.",
  });
}

export type DocumentOwner = { issue: string } | { project: string };

function documentPath(owner: DocumentOwner, slug: string): string {
  return "issue" in owner
    ? buildIssuePath({ key: owner.issue, kind: "artifact", slug })
    : buildProjectPath({ kind: "document", project: owner.project, slug });
}

type TitleHolder = Pick<Artifact, "kind" | "name">;

type TitleCheck = (title: string) => Promise<TitleHolder | undefined>;

function loadedTitleCheck(
  documents: readonly Pick<Artifact, "kind" | "name" | "slug">[]
): TitleCheck {
  return async (title) =>
    documents.find((document) => document.slug === title) ??
    documents.find((document) => document.name === title);
}

interface DocumentFormProps {
  readonly onCancel: () => void;
  readonly onTitleChange: () => void;
  readonly onTitleSubmit: (title: string) => void;
  readonly open: boolean;
  readonly opener?: () => HTMLElement | null;
  readonly pending: boolean;
  readonly problem: string | undefined;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
  readonly unanswered: string | undefined;
}

export function DocumentForm({
  children,
  unanswered,
  ...form
}: DocumentFormProps & { readonly children?: ReactNode }): ReactNode {
  return (
    <TitleForm
      {...form}
      busyLabel="Creating…"
      formLabel={NEW_DOCUMENT_LABEL}
      submitLabel="Create"
      unanswered={unanswered === undefined ? undefined : `Document ${unanswered}`}
    >
      {children}
    </TitleForm>
  );
}

function useDocumentCreate({
  check,
  owner,
  refusal,
  refusalShownBy,
}: {
  readonly check: TitleCheck;
  readonly owner: DocumentOwner;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
}): { readonly form: DocumentFormProps; readonly start: () => void } {
  const [creating, setCreating] = useState(false);
  const [takenBy, setTakenBy] = useState<TitleHolder | undefined>();
  const [checkFailed, setCheckFailed] = useState(false);
  const checking = useRef<object | null>(null);
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const navigate = useNavigate();
  const create = useKeyedWrite({
    inline: true,
    label: (name: string) => `New document ${name}`,
    method: "POST",
    write: (name: string, bounds) => api.uploadArtifact(owner, { name }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (made) => {
      setCreating(false);
      void refreshOwnerArtifacts(queryClient, owner);
      if (made === null) return;
      navigate(documentPath(owner, made.artifact.slug));
    },
  });
  const submit = async (name: string) => {
    if (name === "" || refusal !== null || checking.current !== null) {
      return;
    }
    const press = {};
    checking.current = press;
    setCheckFailed(false);
    const answer = await check(name).then(
      (held) => ({ held }),
      () => null
    );
    if (checking.current !== press) return;
    checking.current = null;
    setTakenBy(answer?.held);
    if (answer === null) {
      setCheckFailed(true);
    } else if (answer.held === undefined) {
      submitGuard.guard(() => create.mutate(name));
    }
  };
  const clearAnswer = () => {
    setTakenBy(undefined);
    setCheckFailed(false);
  };
  const abandonCheck = () => {
    checking.current = null;
    clearAnswer();
  };
  const problem =
    takenBy !== undefined
      ? `${takenBy.kind === "doc" ? "A document" : "An artifact"} on ${"issue" in owner ? "this issue" : "this project"} already holds that title: ${takenBy.name}.`
      : checkFailed
        ? "Could not check whether that title is free. Try again."
        : create.isError
          ? create.error instanceof SendStoppedError
            ? stoppedCreate(create.variables ?? "")
            : apiErrorMessage(create.error, "Could not create the document.")
          : undefined;

  const close = () => {
    if (create.isPending) return;
    setCreating(false);
    abandonCheck();
  };

  return {
    form: {
      onCancel: close,
      onTitleChange: clearAnswer,
      onTitleSubmit: submit,
      open: creating,
      pending: create.isPending,
      problem,
      refusal,
      refusalShownBy,
      unanswered: create.unanswered?.variables,
    },
    start: () => {
      setCreating(true);
      abandonCheck();
      create.forgetUnanswered();
    },
  };
}

export function useNewDocument({
  documents,
  owner,
  refusal,
}: {
  readonly documents: readonly Pick<Artifact, "kind" | "name" | "slug">[];
  readonly owner: DocumentOwner;
  readonly refusal: BarActionRefusal | undefined;
}): { action: BarActionProps; form: DocumentFormProps } {
  const { form, start } = useDocumentCreate({
    check: loadedTitleCheck(documents),
    owner,
    refusal: refusal?.words ?? null,
    refusalShownBy: refusal?.id,
  });
  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_DOCUMENT_LABEL,
      onPress: form.open ? form.onCancel : start,
      refusal,
    },
    form,
  };
}

export function CreateDocument({
  check,
  owner,
}: {
  readonly check: TitleCheck;
  readonly owner: DocumentOwner;
}): ReactNode {
  const { form, start } = useDocumentCreate({
    check,
    owner,
    refusal: null,
    refusalShownBy: undefined,
  });
  return (
    <DocumentForm {...form}>
      <Button
        onClick={(event) => {
          armHeldClick(event);
          start();
        }}
        variant="secondary-compact"
      >
        {NEW_DOCUMENT_LABEL}
      </Button>
    </DocumentForm>
  );
}
