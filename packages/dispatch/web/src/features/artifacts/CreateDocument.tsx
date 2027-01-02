import type { Artifact } from "@legion/contracts";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { useNavigate } from "react-router-dom";
import { api, apiErrorMessage } from "../../api/client";
import type { BarActionProps } from "../../components/BarAction";
import type { BarActionRefusal } from "../../components/bar-action-choice";
import { PLUS_GLYPH } from "../../components/bar-look";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { doubtedNote } from "../writes/keyed-write";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { TitleForm } from "./TitleForm";

export const NEW_DOCUMENT_LABEL = "New document";

export const CLOSED_ISSUE_DOCUMENT_REFUSAL = "This issue is closed. Reopen it to add a document.";

function doubtedCreate(error: Error, title: string): string | undefined {
  return doubtedNote(
    error,
    `the document “${title}”`,
    "made",
    "Press Create again: if it was, Dispatch says that title is taken and the list shows the document."
  );
}

export type DocumentOwner = { issue: string } | { project: string };

function documentPath(owner: DocumentOwner, slug: string): string {
  return "issue" in owner
    ? buildIssuePath({ key: owner.issue, kind: "artifact", slug })
    : buildProjectPath({ kind: "document", project: owner.project, slug });
}

type TitleHolder = Pick<Artifact, "kind" | "name">;

type TitleCheck = (title: string) => Promise<TitleHolder | undefined>;

export function loadedTitleCheck(
  documents: readonly Pick<Artifact, "kind" | "name" | "slug">[]
): TitleCheck {
  return async (title) =>
    documents.find((document) => document.slug === title) ??
    documents.find((document) => document.name === title);
}

interface DocumentFormProps {
  readonly checking: boolean;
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

export function DocumentForm({ unanswered, ...form }: DocumentFormProps): ReactNode {
  return (
    <TitleForm
      {...form}
      busyLabel="Creating…"
      formLabel={NEW_DOCUMENT_LABEL}
      submitLabel="Create"
      unanswered={unanswered === undefined ? undefined : `Document ${unanswered}`}
    />
  );
}

export function useNewDocument({
  check,
  owner,
  refusal,
}: {
  readonly check: TitleCheck;
  readonly owner: DocumentOwner;
  readonly refusal?: BarActionRefusal;
}): { readonly action: BarActionProps; readonly form: DocumentFormProps } {
  const [creating, setCreating] = useState(false);
  const titleCheck = useMutation(
    useStableMutationOptions({ mutationFn: check, networkMode: "always" })
  );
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
    if (name === "" || refusal !== undefined) {
      return;
    }
    titleCheck.mutate(name, {
      onSuccess: (held) => {
        if (held === undefined) submitGuard.guard(() => create.mutate(name));
      },
    });
  };
  const takenBy = titleCheck.data;
  const problem =
    takenBy !== undefined
      ? `${takenBy.kind === "doc" ? "A document" : "An artifact"} on ${"issue" in owner ? "this issue" : "this project"} already holds that title: ${takenBy.name}.`
      : titleCheck.isError
        ? "Could not check whether that title is free. Try again."
        : create.isError
          ? (doubtedCreate(create.error, create.variables ?? "") ??
            apiErrorMessage(create.error, "Could not create the document."))
          : undefined;

  const close = () => {
    if (create.isPending) return;
    setCreating(false);
    titleCheck.reset();
  };

  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_DOCUMENT_LABEL,
      onPress: () => {
        if (creating) {
          close();
          return;
        }
        setCreating(true);
        create.forgetUnanswered();
      },
      pending: create.isPending,
      refusal,
    },
    form: {
      checking: titleCheck.isPending,
      onCancel: close,
      onTitleChange: titleCheck.reset,
      onTitleSubmit: submit,
      open: creating,
      pending: create.isPending,
      problem,
      refusal: refusal?.words ?? null,
      refusalShownBy: refusal?.id,
      unanswered: create.unanswered?.variables,
    },
  };
}
