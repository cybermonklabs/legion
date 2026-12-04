import { type QueryClient, useQueryClient } from "@tanstack/react-query";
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
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { TitleForm } from "./TitleForm";

/** Why a closed issue takes no correction. Its document is read-only there, as the page says,
 *  and its title is part of what is read. */
export const CLOSED_ISSUE_RENAME_REFUSAL = "This issue is closed. Reopen it to correct the title.";

/** What the Artifacts tab says when its list read failed, and what a delete's row says before
 *  why the list read after it has not settled. */
export const ARTIFACTS_NOT_LOADED = "Could not load artifacts.";

/** Who holds `artifact`: its issue, its project, or the agent whose conversation holds it. */
function artifactOwner(artifact: Artifact): ArtifactOwner {
  if (artifact.session_id !== null) {
    return { session: artifact.session_id };
  }
  return artifact.issue_key === null
    ? { project: artifact.project }
    : { issue: artifact.issue_key };
}

/**
 * Refreshes every read that shows the document's title or its row, so a correction, a delete and
 * a restore all land on the open page with no reload: its owner's document list, its deleted
 * documents among them (`DeletedDocumentRoute`), and, for an issue, the issue read the artifact
 * page's header draws from; the document's own read; and the project document page, which reads
 * it by `project/slug`. The slug does not move with any of the three, so the same keys name the
 * document after it. Answers when the owner's document list has been read again, or has failed to
 * be (`refreshOwnerArtifacts`). The delete of a file or an image, whole or one earlier version of
 * it (`RemoveFile`), refreshes the same reads, which show the file and its versions, and before
 * them every read its event refreshes (`fileRemovalTargets`), which name the file elsewhere.
 *
 * The live stream refreshes the same reads from the event the write appends
 * (`api/event-refresh.ts`), which is how one reader's correction reaches another's page; this is
 * what makes the writer's own page move whether or not that stream is up.
 */
export function refreshArtifact(queryClient: QueryClient, artifact: Artifact): Promise<void> {
  const list = refreshOwnerArtifacts(queryClient, artifactOwner(artifact));
  void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
  void queryClient.invalidateQueries({
    queryKey: ["artifact-ref", `${artifact.project}/${artifact.slug}`],
  });
  return list;
}

/** What the correction form says of a correction the reader stopped: Dispatch may have saved it,
 *  and the heading is read again from Dispatch (`refreshArtifact`), so it shows which title holds.
 *  Save is a press of its own, under a key of its own (`useKeyedWrite`), and sends nothing where
 *  the field holds the title the page shows (`CorrectTitle`). */
function stoppedCorrection(title: string): string {
  return stoppedWriteNote(`the title “${title}”`, "saved", {
    anew: "The heading reads the title again from Dispatch: where it does not show this one, Save sends it again as a new correction.",
  });
}

/**
 * The control that corrects a document's title, on the document's own page: a `Correct title`
 * button, then the title as it stands and a submit. The write carries the name alone, so the
 * slug, the reference key and the role do not move and every citation of the document holds.
 *
 * Every refusal is the server's own sentence, shown as it came: the name rules a new document's
 * name is held to, a title the owner already holds, and the owner's own refusals. With a
 * `refusal` - the issue is closed - nothing is corrected, and the button says why, on a hidden
 * line of its own (`RefusableButton`).
 *
 * It holds the correction it made - the open form, the title typed into it and what became of
 * its last Save - so it is drawn for one document alone, and its host keys it by the document
 * (`ArtifactHeader`), which an issue's page and a project document's page each draw for one
 * document after another.
 */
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
    // The press carries the document it corrects: the indicator names it, the route takes its
    // id, and the reads made again are its own, from the press rather than from the render the
    // write runs under.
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
    // A correction the reader stopped may have landed, and the heading still shows the title the
    // page held before it. Reading the document again is all this does - the write is settled and
    // no attempt of it is left to make - so the heading shows the title Dispatch holds, which is
    // what the form's sentence sends the reader to read.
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
  // The write is `inline`, so the shell lets go of a correction the reader stopped and this form
  // is the only place the reader learns what became of it: it may have been saved, which is no
  // failure to report.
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

/**
 * Whether a document's delete (`RemoveDocument`, whose dialog says Restore brings it back) is
 * offered on `artifact`. Dispatch deletes a document of an issue, open or closed, or of a project,
 * written in or not, and refuses the issue's primary document and a document that plays a role,
 * such as `plan.md`, because the issue cannot do without them (`409 ARTIFACT_NOT_DELETABLE`). A
 * file or an image is deleted too, but only from its own page (`fileRemovalIsOffered` and
 * `RemoveFile` in `FileDelete.tsx`), since its delete cannot be undone, so this answers false for
 * one and no list row offers its delete. A press that is always refused is offered nowhere, so
 * every host of the control reads this.
 */
export function removalIsOffered(artifact: Artifact): boolean {
  return artifact.kind === "doc" && !artifact.primary && (artifact.role ?? "") === "";
}

/**
 * Whether a correction of `artifact`'s title is offered at all. Dispatch corrects a document's
 * title, and refuses two kinds whatever name the correction carries: an artifact that is no
 * document, because a file or an image keeps the name it was uploaded with, and the issue's
 * spec, because the spec's name is how the spec is written whole (`renameArtifact`). A role
 * document and a project document are both corrected, so neither is read here. A press that is
 * always refused is offered nowhere, so the header reads this before it renders `CorrectTitle`.
 */
export function correctionIsOffered(artifact: Artifact): boolean {
  return artifact.kind === "doc" && !(artifact.primary && artifact.issue_key !== null);
}

/**
 * The control that deletes a document, on its row in its owner's document list and on its own
 * page: a `Delete` button that opens one dialog, which names the document and says what stays,
 * with Cancel, which sends nothing, and Delete. Dispatch keeps every row of the document and marks
 * it deleted, so its comments, asks and links stay and its page offers Restore
 * (`DeletedDocument`). A refusal is the server's own sentence - the primary document or a role
 * document (`409 ARTIFACT_NOT_DELETABLE`), or no line to Dispatch - shown in the dialog, which
 * stays open on it, Delete there its Retry, and the document stays.
 *
 * It holds the delete it made - `Deleting…`, a refusal and its Retry, and why the list read after
 * it has not settled - so it is drawn for one document alone, and each host keys it by the
 * document: the issue's document list keys the row it sits in (`ArtifactRow`), and the page's
 * header, which the issue's page and a project document's page draw for one document after
 * another, keys the control itself (`ArtifactHeader`).
 *
 * Every delete of an owner's document reads that owner's one document list again, so every Delete
 * of the owner takes that list's one hold (`useListReadBound`), whichever host draws it: a later
 * delete forgets why an earlier one's read had not settled, whichever document's it was, and this
 * control says why that read has not settled only where its own document's delete made the latest
 * one. The dialog stays open, its Delete held, through that read, and closes once it settles.
 *
 * `onRemoved` is the host's own way back from the page of a document that was deleted, handed the
 * document the delete was of. It is called when the delete lands, by when the reader may have left
 * that document's page.
 */
export function RemoveDocument({
  artifact,
  onRemoved,
}: {
  readonly artifact: Artifact;
  readonly onRemoved?: (removed: Artifact) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [confirming, setConfirming] = useState(false);
  const [unsettledOf, holdThrough] = useListReadBound(
    artifact.issue_key === null
      ? ["project", artifact.project, "artifacts"]
      : ["artifacts", artifact.issue_key]
  );
  const remove = useKeyedWrite({
    inline: true,
    // The press carries the document it deletes: the indicator names it, and the route takes its
    // id from the press rather than from the render the write runs under.
    label: ({ name }: Artifact) => `Delete ${name}`,
    // A second delete of a deleted document answers `204` as the first did. A document an earlier
    // build's removal took while a release rolls is gone, and a delete made again then finds none
    // (`404 ARTIFACT_NOT_FOUND`), which is the delete done (`removedEvenIfGone`): it lands as a
    // `204` does (`onSuccess`), and no refusal is shown.
    method: "DELETE",
    write: ({ id }, bounds) =>
      removedEvenIfGone(api.deleteArtifact(id, bounds), isArtifactNotFound),
    onSettled: () => submitGuard.release(),
    // Pending, and the dialog's Delete held, through the read of the document list that takes the
    // row away, so the dialog keeps the reader's focus until the row goes. That read settles either
    // way, and a failed one lets the dialog go. A read that has not settled by the request
    // deadline (`REQUEST_DEADLINE_MS`) - one paused while the browser is offline - lets it go
    // then, and the control says why the list is not read yet (`useListReadBound`) until it
    // settles or another delete makes the next one. The hold is the press's the delete began
    // under (`pressOfWrite`).
    onMutate: pressOfWrite,
    onSuccess: (_result, removed, press: WritePress) => {
      // The read waits on a fetch the network had already paused, which that deadline ends too.
      const list = waitingForPausedReads(queryClient, () => refreshArtifact(queryClient, removed));
      onRemoved?.(removed);
      return holdThrough(removed.id, list, press).finally(() => setConfirming(false));
    },
  });
  const unsettled = unsettledOf(artifact.id);
  // A delete the reader stopped may have been made, and the dialog's Delete is its Retry. A list
  // read that has not settled is said in the words the Artifacts tab says for one that failed.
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
      <RefusableButton
        busy={busy}
        look="secondary-compact"
        onPress={() => setConfirming(true)}
        refusal={null}
      >
        Delete
      </RefusableButton>
      {problem === undefined || confirming ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
      {confirming ? (
        <ConfirmDialog
          body="Comments, asks and links on it stay, and Restore brings it back."
          busyLabel={busy}
          confirmLabel="Delete"
          onCancel={() => setConfirming(false)}
          // A press of Delete while a refusal is on screen is the Retry of the press that refusal
          // is about (`retry`). Where the reader stopped that delete and it had landed, the Retry
          // answers as the first did.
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

/**
 * The control that restores a deleted document, on its deleted page (`DeletedDocument`): a
 * `Restore` button. Dispatch brings the document back with every version, comment, ask, review
 * and link it kept, and the page then draws it live, read again as a correction's is
 * (`refreshArtifact`); the button is held, `Restoring…`, until its owner's list has been read
 * again. A refusal is the server's own sentence, shown beside the button, which is its Retry; a
 * restore the reader stopped may have been made, and says so.
 */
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
