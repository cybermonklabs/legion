import { Button } from "@legion/design/ui";
import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import {
  type ArtifactOwner,
  api,
  apiErrorMessage,
  isArtifactNotFound,
  removedEvenIfGone,
} from "../../api/client";
import { waitingForPausedReads } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import type { Artifact } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { agentArtifactReadKey } from "../refs/target-id";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { TitleForm } from "./TitleForm";

export const CLOSED_ISSUE_RENAME_REFUSAL = "This issue is closed. Reopen it to correct the title.";

export const CLOSED_ISSUE_DELETE_REFUSAL =
  "This issue is closed. Reopen it to delete this document.";

export const CLOSED_ISSUE_NAME_VERSION_REFUSAL =
  "This issue is closed. Reopen it to name a version.";

const REMOVAL_IS_PERMANENT =
  "Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back.";

export const ARTIFACTS_NOT_LOADED = "Could not load artifacts.";

function artifactOwner(artifact: Artifact): ArtifactOwner {
  if (artifact.session_id !== null) {
    return { session: artifact.session_id };
  }
  return artifact.issue_key === null
    ? { project: artifact.project }
    : { issue: artifact.issue_key };
}

function refreshArtifact(queryClient: QueryClient, artifact: Artifact): Promise<void> {
  const list = refreshOwnerArtifacts(queryClient, artifactOwner(artifact));
  void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
  void queryClient.invalidateQueries({
    queryKey: ["artifact-ref", `${artifact.project}/${artifact.slug}`],
  });
  return list;
}

function artifactLabelReads({
  id,
  issue_key,
  project,
  session_id,
  slug,
}: Artifact): readonly QueryKey[] {
  const key = ["artifact", id];
  if (session_id !== null) return [key, agentArtifactReadKey(session_id, slug)];
  if (issue_key !== null) return [key, ["artifacts", issue_key, slug]];
  return [key, ["artifact-ref", `${project}/${slug}`], ["doc-summary", project, slug]];
}

function stoppedCorrection(title: string): string {
  return stoppedWriteNote(`the title “${title}”`, "saved", {
    anew: "The heading reads the title again from Dispatch: where it does not show this one, Save sends it again as a new correction.",
  });
}

export function CorrectTitle({
  artifact,
  refusal = null,
}: {
  readonly artifact: Artifact;
  readonly refusal?: string | null;
}): ReactNode {
  const [correcting, setCorrecting] = useState(false);
  const [title, setTitle] = useState(artifact.name);
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const rename = useKeyedWrite({
    inline: true,
    label: ({ artifact: corrected, name }: { artifact: Artifact; name: string }) =>
      `Rename ${corrected.name} to ${name}`,
    labelSource: ({ artifact: corrected }) => ({
      fallback: "Rename",
      reads: artifactLabelReads(corrected),
    }),
    method: "PATCH",
    write: ({ artifact: corrected, name }, bounds) =>
      api.renameArtifact(corrected.id, { name }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (_result, { artifact: corrected }) => {
      setCorrecting(false);
      void refreshArtifact(queryClient, corrected);
    },
    onError: (error, { artifact: corrected }) => {
      if (error instanceof SendStoppedError) void refreshArtifact(queryClient, corrected);
    },
  });
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const name = title.trim();
    if (name === "" || name === artifact.name || refusal !== null) {
      setCorrecting(false);
      return;
    }
    submitGuard.guard(() => rename.mutate({ artifact, name }));
  };
  const problem = rename.isError
    ? rename.error instanceof SendStoppedError
      ? stoppedCorrection(rename.variables?.name ?? "")
      : apiErrorMessage(rename.error, "Could not correct the title.")
    : undefined;

  return (
    <TitleForm
      busyLabel="Saving…"
      formLabel="Correct title"
      idle={
        <Button
          data-acts-at-once=""
          onClick={
            heldPress(false, () => {
              setTitle(artifact.name);
              setCorrecting(true);
            }).onClick
          }
          refused={refusal ?? undefined}
          variant="secondary-compact"
        >
          Correct title
        </Button>
      }
      onCancel={() => {
        setCorrecting(false);
        setTitle(artifact.name);
      }}
      onSubmit={submit}
      onTitleChange={setTitle}
      open={correcting}
      pending={rename.isPending}
      problem={problem}
      refusal={refusal}
      submitLabel="Save"
      title={title}
    />
  );
}

export function removalIsOffered(artifact: Artifact): boolean {
  return (
    artifact.kind === "doc" &&
    artifact.issue_key !== null &&
    !artifact.primary &&
    (artifact.role ?? "") === ""
  );
}

export function correctionIsOffered(artifact: Artifact): boolean {
  return artifact.kind === "doc" && !(artifact.primary && artifact.issue_key !== null);
}

export function RemoveDocument({
  artifact,
  onRemoved,
  refusal = null,
}: {
  readonly artifact: Artifact;
  readonly onRemoved?: (removed: Artifact) => void;
  readonly refusal?: string | null;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [confirming, setConfirming] = useState(false);
  const [unsettledOf, holdThrough] = useListReadBound(["artifacts", artifact.issue_key]);
  const remove = useKeyedWrite({
    inline: true,
    label: ({ name }: Artifact) => `Delete ${name}`,
    labelSource: (removed) => ({ fallback: "Delete", reads: artifactLabelReads(removed) }),
    method: "DELETE",
    write: ({ id }, bounds) =>
      removedEvenIfGone(api.deleteArtifact(id, bounds), isArtifactNotFound),
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: (_result, removed, press: WritePress) => {
      const list = waitingForPausedReads(queryClient, () => refreshArtifact(queryClient, removed));
      onRemoved?.(removed);
      return holdThrough(removed.id, list, press).finally(() => setConfirming(false));
    },
  });
  const unsettled = unsettledOf(artifact.id);
  const problem = remove.isError
    ? endedStopped(remove)
      ? stoppedWriteNote(`the delete of “${(remove.variables ?? artifact).name}”`, "made", {
          again: "Delete",
          method: remove.method,
          stopped: remove.error,
        })
      : apiErrorMessage(remove.error, "Could not delete the document.")
    : unsettled === undefined
      ? undefined
      : `${ARTIFACTS_NOT_LOADED} ${unsettled}.`;
  const busy = remove.isPending ? "Deleting…" : undefined;

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <Button
        onClick={heldPress(remove.isPending, () => setConfirming(true)).onClick}
        pending={remove.isPending}
        refused={refusal ?? undefined}
        variant="secondary-compact"
      >
        {busy ?? "Delete"}
      </Button>
      {problem === undefined || confirming ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
      {confirming ? (
        <ConfirmDialog
          body={REMOVAL_IS_PERMANENT}
          busyLabel={busy}
          confirmLabel="Delete"
          onCancel={() => setConfirming(false)}
          onConfirm={() =>
            submitGuard.guard(() => (remove.isError ? remove.retry() : remove.mutate(artifact)))
          }
          problem={problem}
          title={`Delete ${artifact.name}?`}
        />
      ) : null}
    </div>
  );
}
