import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useCallback, useRef, useState } from "react";

import { type ArtifactOwner, api, apiErrorMessage } from "../../api/client";
import { waitingForPausedReads } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import type { Artifact } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { retriesUnderItsKey, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { documentDeleteWrite } from "./document-delete-kind";
import {
  DELETE_MODE_UNAVAILABLE,
  DeleteModeRefused,
  type DocumentDeleteAttempt,
  type DocumentDeleteDecision,
  DocumentDeleteUnconfirmed,
  deleteConfirmedDocument,
} from "./document-delete-write";
import { TitleForm } from "./TitleForm";

export const CLOSED_ISSUE_RENAME_REFUSAL = "This issue is closed. Reopen it to correct the title.";

const CLOSED_ISSUE_DELETE_REFUSAL = "This issue is closed. Reopen it to delete this document.";
const PROJECT_DELETE_REFUSAL = "This project does not allow deleting documents.";

const REMOVAL_IS_PERMANENT =
  "Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back.";
const DELETION_IS_RECOVERABLE = "Comments, asks and links on it stay, and Restore brings it back.";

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
      idle={
        <RefusableButton
          look="secondary-compact"
          onPress={() => {
            setTitle(artifact.name);
            setCorrecting(true);
          }}
          refusal={refusal}
        >
          Correct title
        </RefusableButton>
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

interface DeletePress {
  readonly artifact: Artifact;
  readonly decision: DocumentDeleteDecision;
  readonly attempt: DocumentDeleteAttempt;
  check?: AbortController | undefined;
  readonly replaces?: { readonly id: number; readonly key: string } | undefined;
}

type DeletePrompt =
  | { readonly kind: "reading" }
  | { readonly kind: "refused"; readonly problem: string }
  | {
      readonly kind: "confirm";
      readonly recoverable: boolean;
      readonly decision?: DocumentDeleteDecision | undefined;
      readonly problem?: string;
    };

/** The Delete button comes before its refusal. */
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
  const confirming = prompt?.kind === "confirm";
  const modeRead = useRef<AbortController | undefined>(undefined);
  const activeDecision = useRef<DocumentDeleteDecision | undefined>(undefined);
  const finishCheck = (press: DeletePress, check = press.check) => {
    if (check === undefined || press.check !== check) return;
    press.check = undefined;
    if (modeRead.current === check) modeRead.current = undefined;
  };
  const takeClaim = useCallback(() => {
    const decision = activeDecision.current;
    activeDecision.current = undefined;
    return decision === undefined
      ? undefined
      : writes
          .rows()
          .find((row) => row.detail === decision && row.status === "refused" && row.claimed);
  }, [writes]);
  const releaseClaim = useCallback(() => {
    const claimed = takeClaim();
    if (claimed !== undefined) writes.unclaim(claimed.id);
  }, [takeClaim, writes]);
  const deleteHost = useCallback(
    (node: HTMLDivElement | null) => {
      if (node !== null) return;
      releaseClaim();
      modeRead.current?.abort();
      modeRead.current = undefined;
    },
    [releaseClaim]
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
  const remove = useKeyedWrite({
    inline: (press) => {
      finishCheck(press);
      return (
        !press.attempt.attempted || (activeDecision.current === press.decision ? "claim" : false)
      );
    },
    label: ({ artifact: document }: DeletePress) => `Delete ${document.name}`,
    method: "DELETE",
    kind: documentDeleteWrite,
    detail: ({ decision }: DeletePress) => decision,
    write: (press, bounds) => {
      const check = press.check;
      if (check === undefined)
        return deleteConfirmedDocument(press.decision, bounds, press.attempt);
      // A held turn can be rejoined. Only sending or a terminal outcome ends this check.
      return deleteConfirmedDocument(press.decision, bounds, press.attempt, {
        cancelled: check.signal,
        beforeSend: () => finishCheck(press, check),
      });
    },
    onMutate: () => {
      onDeleteHoldChange?.(true);
      return pressOfWrite();
    },
    onError: (error, press) => {
      const changed = error instanceof DeleteModeRefused;
      if (
        activeDecision.current !== press.decision ||
        (!changed && !(error instanceof DocumentDeleteUnconfirmed))
      ) {
        return;
      }
      const problem = changed ? error.problem : error.message;
      const prior = press.attempt.attempted ? " The first request may have reached Dispatch." : "";
      setPrompt((current) => {
        const next =
          current?.kind === "confirm"
            ? confirmationFor(changed ? error.recoverable : current.recoverable)
            : undefined;
        if (next?.kind === "confirm") {
          const again = changed ? " Confirm again." : "";
          return {
            ...next,
            decision: changed ? undefined : press.decision,
            problem: `${problem}${again}${prior}`,
          };
        }
        const message = next?.kind === "refused" ? next.problem : problem;
        return { kind: "refused", problem: `${message}${prior}` };
      });
    },
    onSettled: (_answer, _error, press) => {
      finishCheck(press);
      onDeleteHoldChange?.(false);
      submitGuard.release();
    },
    onSuccess: (result, { artifact: removed, decision, replaces }, press: WritePress) => {
      if (result === null) return;
      if (
        replaces !== undefined &&
        writes.rows().some((row) => row.id === replaces.id && row.key === replaces.key)
      ) {
        writes.supersede(replaces.id);
      }
      if (activeDecision.current === decision) activeDecision.current = undefined;
      const list = waitingForPausedReads(queryClient, () => refreshArtifact(queryClient, removed));
      onRemoved?.(removed);
      return holdThrough(removed.id, list, press).finally(() => setPrompt(undefined));
    },
  });
  function confirmationFor(recoverable: boolean): DeletePrompt {
    const refusal = recoverable ? null : permanentRefusal;
    return refusal === null
      ? { kind: "confirm", recoverable }
      : { kind: "refused", problem: refusal };
  }

  function openConfirmation() {
    submitGuard.guard(() => {
      const check = new AbortController();
      modeRead.current = check;
      setPrompt({ kind: "reading" });
      const refuse = (problem: string): DeletePrompt => ({ kind: "refused", problem });
      const show = (next: DeletePrompt) => {
        if (next.kind === "refused") releaseClaim();
        setPrompt(next);
      };
      void api.getArtifactDeleteMode(artifact.id, check.signal).then(
        (mode) => {
          if (check.signal.aborted) return;
          modeRead.current = undefined;
          submitGuard.release();
          show(
            mode === undefined ? refuse(DELETE_MODE_UNAVAILABLE) : confirmationFor(mode.recoverable)
          );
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
      const previous = remove.variables;
      const reuse =
        previous !== undefined &&
        confirmation.decision === previous.decision &&
        activeDecision.current === previous.decision &&
        retriesUnderItsKey(remove.error ?? undefined);
      const claimed = takeClaim();
      if (!reuse && claimed !== undefined) writes.unclaim(claimed.id);
      const check = new AbortController();
      modeRead.current = check;
      if (reuse) {
        activeDecision.current = previous.decision;
        previous.check = check;
        setPrompt({
          kind: "confirm",
          recoverable: confirmation.recoverable,
          decision: previous.decision,
        });
        remove.retry();
        return;
      }
      const decision: DocumentDeleteDecision = {
        id: artifact.id,
        recoverable: confirmation.recoverable,
        owner:
          artifact.issue_key === null
            ? { kind: "project", key: artifact.project }
            : { kind: "issue", key: artifact.issue_key },
      };
      activeDecision.current = decision;
      setPrompt({ kind: "confirm", recoverable: confirmation.recoverable, decision });
      const replaces = claimed === undefined ? undefined : { id: claimed.id, key: claimed.key };
      remove.mutate({ artifact, decision, attempt: { attempted: false }, check, replaces });
    });
  }

  function cancelConfirmation() {
    if (modeRead.current !== undefined) {
      modeRead.current.abort();
      modeRead.current = undefined;
      if (prompt?.kind === "reading") {
        submitGuard.release();
      } else {
        releaseClaim();
      }
    }
    // Closing the dialog leaves its refusal on this document until the view goes away.
    setPrompt((current) =>
      current?.kind === "confirm" && current.problem !== undefined
        ? { kind: "refused", problem: current.problem }
        : undefined
    );
  }

  if (
    documentDelete !== true &&
    artifact.issue_key === null &&
    prompt === undefined &&
    !remove.isPending
  ) {
    return null;
  }
  const unsettled = unsettledOf(artifact.id);
  const error = activeDecision.current === remove.variables?.decision ? remove.error : null;
  const problem =
    error instanceof DeleteModeRefused || error instanceof DocumentDeleteUnconfirmed
      ? error.message
      : error !== null
        ? endedStopped(remove)
          ? stoppedWriteNote(
              `the delete of “${(remove.variables?.artifact ?? artifact).name}”`,
              "made",
              { again: "Delete", method: remove.method, stopped: remove.error }
            )
          : apiErrorMessage(error, "Could not delete the document.")
        : unsettled === undefined
          ? undefined
          : `${ARTIFACTS_NOT_LOADED} ${unsettled}.`;
  const busy =
    prompt?.kind === "reading" ? "Checking…" : remove.isPending ? "Deleting…" : undefined;

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2" ref={deleteHost}>
      <RefusableButton
        busy={busy}
        look="secondary-compact"
        onPress={openConfirmation}
        refusal={documentDelete === false ? permanentRefusal : null}
      >
        Delete
      </RefusableButton>
      {prompt?.kind === "refused" || (problem !== undefined && !confirming) ? (
        <p className={`text-sm ${dangerText}`} role="alert">
          {prompt?.kind === "refused" ? prompt.problem : problem}
        </p>
      ) : null}
      {confirming ? (
        <ConfirmDialog
          body={prompt.recoverable ? DELETION_IS_RECOVERABLE : REMOVAL_IS_PERMANENT}
          busyLabel={busy}
          confirmLabel="Delete"
          onCancel={cancelConfirmation}
          onConfirm={() => confirmDeletion(prompt)}
          problem={prompt.problem ?? problem}
          title={`Delete ${artifact.name}?`}
        />
      ) : null}
    </div>
  );
}

/** The Restore button comes before its refusal. */
export function RestoreDocument({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const restore = useKeyedWrite({
    inline: true,
    label: ({ name }: Artifact) => `Restore ${name}`,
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
