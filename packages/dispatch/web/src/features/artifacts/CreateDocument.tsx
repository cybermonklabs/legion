import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { api, apiErrorMessage } from "../../api/client";
import type { Artifact } from "../../api/types";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { RefusableButton } from "../../components/RefusableButton";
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

export interface TitleHolder {
  readonly kind: string;
  readonly name: string;
}

export type TitleCheck = (title: string) => Promise<TitleHolder | undefined>;

function documentHolding(documents: readonly Artifact[], title: string): Artifact | undefined {
  return (
    documents.find((document) => document.slug === title) ??
    documents.find((document) => document.name === title)
  );
}

const loadedTitleCheck =
  (documents: readonly Artifact[]): TitleCheck =>
  async (title) =>
    documentHolding(documents, title);

interface DocumentCreate {
  readonly close: () => void;
  readonly form: (idle: ReactNode, opener?: () => HTMLElement | null) => ReactNode;
  readonly open: boolean;
  readonly start: () => void;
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
}): DocumentCreate {
  const [creating, setCreating] = useState(false);
  const [takenBy, setTakenBy] = useState<TitleHolder | undefined>();
  const [checkFailed, setCheckFailed] = useState(false);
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
      void refreshOwnerArtifacts(
        queryClient,
        owner,
        made === null ? undefined : { artifact: made.artifact.id, version: made.version.number }
      );
      if (made === null) return;
      navigate(documentPath(owner, made.artifact.slug));
    },
  });
  const asked = useRef<object | null>(null);
  // The guard belongs to one press. A lookup from a press the reader has left behind must not
  // release the guard a later press holds, or the press after that one takes its place.
  const letGo = (press: object) => {
    if (asked.current !== press) return;
    asked.current = null;
    submitGuard.release();
  };
  const submit = (name: string) => {
    if (name === "" || refusal !== null) {
      return;
    }
    submitGuard.guard(() => {
      setCheckFailed(false);
      const press = {};
      asked.current = press;
      check(name).then(
        (held) => {
          if (asked.current !== press) return;
          setTakenBy(held);
          if (held === undefined) {
            asked.current = null;
            create.mutate(name);
          } else {
            letGo(press);
          }
        },
        () => {
          if (asked.current !== press) return;
          setCheckFailed(true);
          letGo(press);
        }
      );
    });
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
    // The press this form holds ends with the form, so the next Create is not swallowed by a guard
    // the reader cannot see; a lookup still in flight for it releases nothing when it lands.
    const held = asked.current;
    if (held !== null) letGo(held);
    setCreating(false);
    setTakenBy(undefined);
    setCheckFailed(false);
  };

  return {
    close,
    form: (idle, opener) => (
      <TitleForm
        busyLabel="Creating…"
        formLabel={NEW_DOCUMENT_LABEL}
        idle={idle}
        onCancel={close}
        onTitleChange={
          takenBy === undefined && !checkFailed
            ? undefined
            : () => {
                setTakenBy(undefined);
                setCheckFailed(false);
              }
        }
        onTitleSubmit={submit}
        open={creating}
        opener={opener}
        pending={create.isPending}
        problem={problem}
        refusal={refusal}
        refusalShownBy={refusalShownBy}
        submitLabel="Create"
      >
        {create.unanswered === undefined ? null : (
          <div className="w-full">
            <LandedWithoutAnswer what={`Document ${create.unanswered.variables}`} />
          </div>
        )}
      </TitleForm>
    ),
    open: creating,
    start: () => {
      asked.current = null;
      setCreating(true);
      setTakenBy(undefined);
      setCheckFailed(false);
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
  readonly documents: readonly Artifact[];
  readonly opener: () => HTMLElement | null;
  readonly owner: DocumentOwner;
  readonly refusal: BarActionRefusal | undefined;
}): { action: BarActionProps; form: ReactNode } {
  const create = useDocumentCreate({
    check: loadedTitleCheck(documents),
    owner,
    refusal: refusal?.words ?? null,
    refusalShownBy: refusal?.id,
  });
  return {
    action: {
      icon: PLUS_GLYPH,
      label: NEW_DOCUMENT_LABEL,
      onPress: create.open ? create.close : create.start,
      refusal,
    },
    form: create.form(null, opener),
  };
}

export function CreateDocument({
  check,
  owner,
}: {
  readonly check: TitleCheck;
  readonly owner: DocumentOwner;
}): ReactNode {
  const create = useDocumentCreate({ check, owner, refusal: null, refusalShownBy: undefined });
  return create.form(
    <RefusableButton look="secondary-compact" onPress={create.start} refusal={null}>
      {NEW_DOCUMENT_LABEL}
    </RefusableButton>
  );
}
