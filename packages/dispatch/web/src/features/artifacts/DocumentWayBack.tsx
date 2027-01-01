import { Button } from "@legion/design/ui";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useCallback, useRef, useState } from "react";

import {
  type ArtifactDeleteMode,
  type ArtifactOwner,
  api,
  apiErrorMessage,
} from "../../api/client";
import { waitingForPausedReads } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import type { Artifact } from "../../api/types";
import { holdHandOff, pressOfWrite } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { canRetryWrite, type ManagedDeletePress, useWrites } from "../writes/write-store";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import {
  DELETE_CHANGE_NOT_SAVED,
  DELETE_MODE_UNAVAILABLE,
  DELETE_NOT_KEPT,
  DeleteModeRefused,
} from "./document-delete-write";
import { TitleForm } from "./TitleForm";

export const CLOSED_ISSUE_RENAME_REFUSAL = "This issue is closed. Reopen it to correct the title.";

const CLOSED_ISSUE_DELETE_REFUSAL = "This issue is closed. Reopen it to delete this document.";
const PROJECT_DELETE_REFUSAL = "This project does not allow deleting documents.";

export const CLOSED_ISSUE_NAME_VERSION_REFUSAL =
  "This issue is closed. Reopen it to name a version.";

const REMOVAL_IS_PERMANENT =
  "Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back.";
const DELETION_IS_RECOVERABLE = "Comments, asks and links on it stay, and Restore brings it back.";

export const ARTIFACTS_NOT_LOADED = "Could not load artifacts.";

export type RestorableDocument = Pick<
  Artifact,
  "id" | "name" | "project" | "slug" | "issue_key" | "session_id"
>;

function artifactOwner(
  artifact: Pick<Artifact, "project" | "issue_key" | "session_id">
): ArtifactOwner {
  if (artifact.session_id !== null) {
    return { session: artifact.session_id };
  }
  return artifact.issue_key === null
    ? { project: artifact.project }
    : { issue: artifact.issue_key };
}

function refreshArtifact(
  queryClient: QueryClient,
  artifact: Pick<Artifact, "id" | "project" | "slug" | "issue_key" | "session_id">
): Promise<void> {
  const list = refreshOwnerArtifacts(queryClient, artifactOwner(artifact));
  void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
  void queryClient.invalidateQueries({
    queryKey: ["artifact-ref", `${artifact.project}/${artifact.slug}`],
  });
  return list;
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
    >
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
    </TitleForm>
  );
}

export function canDeleteDocument(artifact: Artifact): boolean {
  return (
    artifact.kind === "doc" &&
    artifact.session_id === null &&
    !artifact.primary &&
    (artifact.role ?? "") === ""
  );
}

export function correctionIsOffered(artifact: Artifact): boolean {
  return artifact.kind === "doc" && !(artifact.primary && artifact.issue_key !== null);
}

interface DisplayedDelete {
  readonly id: number;
  open: boolean;
}

type DeletePrompt =
  | { readonly kind: "reading" }
  | { readonly kind: "refused"; readonly problem: string }
  | {
      readonly kind: "confirm";
      readonly snapshot: ArtifactDeleteMode;
      readonly retry?: number | undefined;
      readonly again?: boolean;
      readonly problem?: string;
    };

export function RemoveDocument({
  artifact,
  documentDelete,
  isClosed,
  onDeleteHoldChange,
  onRemoved,
}: {
  readonly artifact: Artifact;
  readonly documentDelete: boolean | undefined;
  readonly isClosed: boolean;
  readonly onDeleteHoldChange?: ((held: boolean) => void) | undefined;
  readonly onRemoved?: (removed: Artifact) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const submitGuard = useSubmitGuard();
  const [prompt, setPrompt] = useState<DeletePrompt>();
  const [deleting, setDeleting] = useState(false);
  const modeRead = useRef<AbortController | undefined>(undefined);
  const displayed = useRef<DisplayedDelete | undefined>(undefined);
  const notice = useRef<number | undefined>(undefined);
  const deleteHost = useRef<HTMLDivElement>(null);
  const attachDeleteHost = useCallback(
    (node: HTMLDivElement | null) => {
      deleteHost.current = node;
      if (node !== null) return;
      modeRead.current?.abort();
      modeRead.current = undefined;
      if (displayed.current !== undefined) {
        displayed.current.open = false;
        writes.closeDocumentDelete(displayed.current.id);
      }
      if (notice.current !== undefined) writes.unclaim(notice.current);
    },
    [writes]
  );
  const permanentRefusal =
    artifact.issue_key === null
      ? PROJECT_DELETE_REFUSAL
      : isClosed
        ? CLOSED_ISSUE_DELETE_REFUSAL
        : null;
  const [unsettledOf, holdThrough] = useListReadBound(
    artifact.issue_key === null
      ? ["project", artifact.project, "artifacts"]
      : ["artifacts", artifact.issue_key]
  );
  function confirmationFor(
    snapshot: ArtifactDeleteMode
  ): Extract<DeletePrompt, { kind: "confirm" | "refused" }> {
    const refusal = snapshot.recoverable ? null : permanentRefusal;
    return refusal === null ? { kind: "confirm", snapshot } : { kind: "refused", problem: refusal };
  }

  function openConfirmation() {
    if (deleting || prompt?.kind === "confirm") return;
    submitGuard.guard(() => {
      const check = new AbortController();
      modeRead.current = check;
      setPrompt({ kind: "reading" });
      const refuse = (problem: string): DeletePrompt => ({ kind: "refused", problem });
      const show = (next: DeletePrompt) => {
        if (notice.current !== undefined) writes.unclaim(notice.current);
        setPrompt(next);
      };
      void api.getArtifactDeleteMode(artifact.id, check.signal).then(
        (mode) => {
          if (check.signal.aborted) return;
          modeRead.current = undefined;
          submitGuard.release();
          show(mode === undefined ? refuse(DELETE_MODE_UNAVAILABLE) : confirmationFor(mode));
        },
        (error: unknown) => {
          if (check.signal.aborted) return;
          modeRead.current = undefined;
          submitGuard.release();
          show(refuse(apiErrorMessage(error, DELETE_MODE_UNAVAILABLE)));
        }
      );
    });
  }

  function confirmDeletion(confirmation: Extract<DeletePrompt, { kind: "confirm" }>) {
    submitGuard.guard(() => {
      const focus = pressOfWrite();
      const start: ManagedDeletePress | undefined =
        confirmation.retry === undefined
          ? writes.confirmDocumentDelete(
              {
                id: artifact.id,
                label: `Delete ${artifact.name}`,
                approval: confirmation.snapshot,
                owner:
                  artifact.issue_key === null
                    ? { kind: "project", key: artifact.project }
                    : { kind: "issue", key: artifact.issue_key },
              },
              notice.current,
              focus
            )
          : writes.retryDocumentDelete(confirmation.retry, focus);
      if (start === undefined) {
        submitGuard.release();
        const row = writes.rows().find(({ id }) => id === confirmation.retry);
        setPrompt({
          kind: "refused",
          problem:
            row?.status === "refused"
              ? row.refusal.message
              : "Open the document and confirm Delete again.",
        });
        return;
      }
      const shown = { id: start.id, open: true };
      displayed.current = shown;
      const releaseFocus = holdHandOff(focus);
      setDeleting(true);
      if (start.id !== 0) onDeleteHoldChange?.(true);
      void start.settled
        .then(
          async () => {
            const list = waitingForPausedReads(queryClient, () =>
              refreshArtifact(queryClient, artifact)
            );
            const held = holdThrough(artifact.id, list, focus);
            if (deleteHost.current !== null && displayed.current === shown) onRemoved?.(artifact);
            await held;
            if (deleteHost.current !== null && displayed.current === shown) {
              notice.current = undefined;
              setPrompt(undefined);
            }
          },
          (error: unknown) => {
            if (deleteHost.current === null || displayed.current !== shown) return;
            const problem =
              error instanceof Error ? error.message : "Could not delete the document.";
            if (!shown.open) {
              if (
                [DELETE_NOT_KEPT, DELETE_CHANGE_NOT_SAVED].some((text) => problem.startsWith(text))
              )
                setPrompt({ kind: "refused", problem });
              return;
            }
            if (shown.id !== 0) notice.current = shown.id;
            if (error instanceof DeleteModeRefused) {
              const offered = confirmationFor(error.observed);
              setPrompt(
                offered.kind === "confirm"
                  ? { ...offered, again: true, problem: `${error.problem} Confirm again.` }
                  : { kind: "refused", problem: `${offered.problem} ${error.problem}` }
              );
              return;
            }
            const row = writes.rows().find(({ id }) => id === shown.id);
            setPrompt({
              kind: "confirm",
              snapshot: confirmation.snapshot,
              problem,
              retry: row?.status === "refused" && canRetryWrite(row.refusal) ? shown.id : undefined,
            });
          }
        )
        .finally(() => {
          releaseFocus();
          if (start.id !== 0) onDeleteHoldChange?.(false);
          if (displayed.current !== shown) return;
          displayed.current = undefined;
          submitGuard.release();
          if (deleteHost.current !== null) setDeleting(false);
        });
    });
  }

  function cancelConfirmation() {
    const shown = displayed.current;
    if (shown !== undefined) {
      shown.open = false;
      writes.closeDocumentDelete(shown.id);
    }
    if (shown !== undefined && notice.current !== undefined) writes.unclaim(notice.current);
    modeRead.current?.abort();
    if (modeRead.current !== undefined) submitGuard.release();
    modeRead.current = undefined;
    setPrompt((current) =>
      shown === undefined && current?.kind === "confirm" && current.problem !== undefined
        ? { kind: "refused", problem: current.problem }
        : undefined
    );
  }

  if (documentDelete !== true && artifact.issue_key === null && prompt === undefined && !deleting) {
    return null;
  }
  const unsettled = unsettledOf(artifact.id);
  const problem = unsettled === undefined ? undefined : `${ARTIFACTS_NOT_LOADED} ${unsettled}.`;
  const confirming = prompt?.kind === "confirm";
  const busy = prompt?.kind === "reading" ? "Checking…" : deleting ? "Deleting…" : undefined;

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2" ref={attachDeleteHost}>
      <Button
        onClick={heldPress(busy !== undefined, openConfirmation).onClick}
        pending={busy !== undefined}
        refused={(documentDelete === false ? permanentRefusal : null) ?? undefined}
        variant="secondary-compact"
      >
        {busy ?? "Delete"}
      </Button>
      {prompt?.kind === "refused" || (problem !== undefined && !confirming) ? (
        <p className={`text-sm ${dangerText}`} role="alert">
          {prompt?.kind === "refused" ? prompt.problem : problem}
        </p>
      ) : null}
      {confirming ? (
        <ConfirmDialog
<<<<<<< branch
          body={prompt.snapshot.recoverable ? DELETION_IS_RECOVERABLE : REMOVAL_IS_PERMANENT}
||||||| below both
          body={REMOVAL_IS_PERMANENT}
=======
>>>>>>> main
          busyLabel={busy}
          confirmLabel={prompt.again ? "Confirm again" : "Delete"}
          onCancel={cancelConfirmation}
          onConfirm={() => confirmDeletion(prompt)}
          problem={prompt.problem ?? problem}
          title={`Delete ${artifact.name}?`}
        >
          {REMOVAL_IS_PERMANENT}
        </ConfirmDialog>
      ) : null}
    </div>
  );
}

export function RestoreDocument({
  artifact,
}: {
  readonly artifact: RestorableDocument;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const restore = useKeyedWrite({
    inline: true,
    label: ({ name }: RestorableDocument) => `Restore ${name}`,
    method: "POST",
    write: ({ id }, bounds) => api.restoreArtifact(id, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (_result, restored) => refreshArtifact(queryClient, restored),
  });
  const problem = restore.isError
    ? endedStopped(restore)
      ? stoppedWriteNote(`the restore of “${(restore.variables ?? artifact).name}”`, "made", {
          again: "Restore",
          method: restore.method,
          stopped: restore.error,
        })
      : apiErrorMessage(restore.error, "Could not restore the document.")
    : undefined;

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <RefusableButton
        busy={restore.isPending ? "Restoring…" : undefined}
        look="secondary-compact"
        onPress={() =>
          submitGuard.guard(() => (restore.isError ? restore.retry() : restore.mutate(artifact)))
        }
        refusal={null}
      >
        Restore
      </RefusableButton>
      {problem === undefined ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
    </div>
  );
}
