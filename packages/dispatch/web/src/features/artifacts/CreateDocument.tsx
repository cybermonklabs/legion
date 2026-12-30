import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { useNavigate } from "react-router-dom";

import { api, apiErrorMessage } from "../../api/client";
import type { Artifact } from "../../api/types";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { armHeldClick } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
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

function documentHolding(
  documents: readonly Pick<Artifact, "kind" | "name" | "slug">[],
  title: string
): Pick<Artifact, "kind" | "name" | "slug"> | undefined {
  return (
    documents.find((document) => document.slug === title) ??
    documents.find((document) => document.name === title)
  );
}

interface DocumentFormProps {
  readonly onCancel: () => void;
  readonly onTitleChange: (() => void) | undefined;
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
      idle={children}
      submitLabel="Create"
    >
      {unanswered === undefined ? null : (
        <div className="w-full">
          <LandedWithoutAnswer what={`Document ${unanswered}`} />
        </div>
      )}
    </TitleForm>
  );
}

function useDocumentCreate({
  documents,
  owner,
  refusal,
  refusalShownBy,
}: {
  readonly documents: readonly Pick<Artifact, "kind" | "name" | "slug">[];
  readonly owner: DocumentOwner;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
}): { readonly form: DocumentFormProps; readonly start: () => void } {
  const [creating, setCreating] = useState(false);
  const [takenBy, setTakenBy] = useState<Pick<Artifact, "kind" | "name" | "slug"> | undefined>();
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
  const submit = (name: string) => {
    if (name === "" || refusal !== null) {
      return;
    }
    const held = documentHolding(documents, name);
    if (held !== undefined) {
      setTakenBy(held);
      return;
    }
    setTakenBy(undefined);
    submitGuard.guard(() => create.mutate(name));
  };
  const problem =
    takenBy !== undefined
      ? `${takenBy.kind === "doc" ? "A document" : "An artifact"} on ${"issue" in owner ? "this issue" : "this project"} already holds that title: ${takenBy.name}.`
      : create.isError
        ? create.error instanceof SendStoppedError
          ? stoppedCreate(create.variables ?? "")
          : apiErrorMessage(create.error, "Could not create the document.")
        : undefined;

  const close = () => {
    if (create.isPending) return;
    setCreating(false);
    setTakenBy(undefined);
  };

  return {
    form: {
      onCancel: close,
      onTitleChange: takenBy === undefined ? undefined : () => setTakenBy(undefined),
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
      setTakenBy(undefined);
      create.forgetUnanswered();
    },
  };
}

export function useNewDocument({
  documents,
  opener,
  owner,
  refusal,
}: {
  readonly documents: readonly Pick<Artifact, "kind" | "name" | "slug">[];
  readonly opener: () => HTMLElement | null;
  readonly owner: DocumentOwner;
  readonly refusal: BarActionRefusal | undefined;
}): { action: BarActionProps; form: DocumentFormProps } {
  const { form, start } = useDocumentCreate({
    documents,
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
    form: { ...form, opener },
  };
}

export function CreateDocument({
  documents,
  owner,
}: {
  readonly documents: readonly Pick<Artifact, "kind" | "name" | "slug">[];
  readonly owner: DocumentOwner;
}): ReactNode {
  const { form, start } = useDocumentCreate({
    documents,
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
