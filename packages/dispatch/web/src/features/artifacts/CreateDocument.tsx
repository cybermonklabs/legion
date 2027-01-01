import { Button } from "@legion/design/ui";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { api, apiErrorMessage } from "../../api/client";
import { projectDocumentHolding } from "../../api/project-documents";
import type { Artifact } from "../../api/types";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { armHeldClick } from "../../components/held-press";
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

function loadedTitleCheck(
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
}): { readonly form: DocumentFormProps; readonly press: () => void } {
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
    if (name === "" || refusal !== null) {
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
    form: {
      checking: titleCheck.isPending,
      onCancel: close,
      onTitleChange: titleCheck.reset,
      onTitleSubmit: submit,
      open: creating,
      pending: create.isPending,
      problem,
      refusal,
      refusalShownBy,
      unanswered: create.unanswered?.variables,
    },
    press: () => {
      if (creating) {
        close();
        return;
      }
      setCreating(true);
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
  const { form, press } = useDocumentCreate({
    check: loadedTitleCheck(documents),
    owner,
    refusal: refusal?.words ?? null,
    refusalShownBy: refusal?.id,
  });
  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_DOCUMENT_LABEL,
      onPress: press,
      refusal,
    },
    form,
  };
}

export function CreateProjectDocument({ project }: { readonly project: string }): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const { form, press } = useDocumentCreate({
    check: (title) => projectDocumentHolding(project, title),
    owner: { project },
    refusal: null,
    refusalShownBy: undefined,
  });
  return (
    <>
      <div className="flex w-full items-center md:ml-auto md:min-h-12 md:w-auto">
        <Button
          onClick={(event) => {
            armHeldClick(event);
            press();
          }}
          ref={opener}
          variant="secondary-compact"
        >
          {NEW_DOCUMENT_LABEL}
        </Button>
      </div>
      <div
        className={form.open || form.unanswered !== undefined ? "w-full md:order-last" : "hidden"}
      >
        <DocumentForm {...form} opener={() => opener.current} />
      </div>
    </>
  );
}
