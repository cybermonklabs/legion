import { linkedItemReferences, linkedItemsCountLine } from "@legion/contracts";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { api, apiErrorMessage, isArtifactNotFound, removedEvenIfGone } from "../../api/client";
import { fileRemovalTargets } from "../../api/event-refresh";
import { refetchJoining } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { useListReadBound } from "../../api/read-bound";
import type { Artifact, ArtifactReferences } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { RefusableButton } from "../../components/RefusableButton";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { parseNodeReference, referenceHref, shortForm } from "../refs/routes";
import { stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";
import { ARTIFACTS_NOT_LOADED } from "./DocumentWayBack";

/**
 * Whether a whole-file delete control is offered on `artifact`'s own page: any file or image of
 * an issue (open or closed) or of a project, never a document (which uses `removalIsOffered`) and
 * never an artifact of an agent's conversation (`session_id !== null`, refused
 * `400 ARTIFACT_AGENT_OWNED`).
 */
export function fileRemovalIsOffered(artifact: Artifact): boolean {
  return artifact.kind !== "doc" && artifact.session_id === null;
}

/**
 * Whether a one-version delete control (`Delete version <N>`) is offered for `artifact` at
 * `version`: the artifact is a deletable file or image (`fileRemovalIsOffered`), a specific
 * `version` is selected, that version exists and is live (`deleted_at === undefined`), and a
 * later live version exists (the latest live version is refused `409 ARTIFACT_VERSION_LATEST`).
 */
export function versionRemovalIsOffered(artifact: Artifact, version: number | undefined): boolean {
  if (!fileRemovalIsOffered(artifact) || version === undefined) {
    return false;
  }
  const versions = artifact.versions ?? [];
  const selected = versions.find((item) => item.number === version);
  if (selected === undefined || selected.deleted_at !== undefined) {
    return false;
  }
  return versions.some((item) => item.number > version && item.deleted_at === undefined);
}

/** One item that links to a file or an image, as listed in the delete confirmation dialog. */
interface LinkedItem {
  readonly key: string;
  readonly label: string;
  readonly href: string | undefined;
}

/** Builds a linkable entry from a `dispatch://` reference string or plain fallback label. */
function linkedItemFromReference(key: string, reference: string): LinkedItem {
  const route = parseNodeReference(reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const label = route === undefined ? reference : shortForm(route);
  return { href, key, label };
}

/** Every item that links to the file from `GET /api/v1/artifacts/{id}/references`, each edge in
 *  `referenced_by` by the `ref` Dispatch built for it and each check result in `screenshots`
 *  (`linkedItemReferences`, which `dispatch artifact-delete` prints too), each as a link. */
export function linkedItemsOf(references: ArtifactReferences): LinkedItem[] {
  return linkedItemReferences(references).map((reference, index) =>
    linkedItemFromReference(`${index}:${reference}`, reference)
  );
}

/**
 * The list of items linking to `artifact`, read when the file delete confirmation dialog opens.
 * While the read is in flight it says so; when it fails it shows the error without blocking
 * Delete; when it answers empty it says "Nothing links to this file."; otherwise it shows the
 * count line and one link per item. The read is keyed outside `["artifact", <id>]`, which the
 * delete's own refresh (`fileRemovalTargets`) and the live stream's (`api/event-refresh.ts`) mark
 * stale, so the delete does not read the list again while the dialog closes.
 */
function LinkedItemsList({ artifactId }: { readonly artifactId: string }): ReactNode {
  const query = useQuery({
    queryKey: ["artifact-references", artifactId],
    queryFn: () => api.getArtifactReferences(artifactId),
    retry: false,
  });

  if (query.isPending) {
    return <p className={`text-sm ${textMutedOnSurface}`}>Loading linked items…</p>;
  }
  if (query.isError) {
    return (
      <p className={`text-sm ${dangerText}`} role="alert">
        {apiErrorMessage(query.error, "Could not load linked items.")}
      </p>
    );
  }
  const items = linkedItemsOf(query.data);
  if (items.length === 0) {
    return (
      <p className={`text-sm ${textSecondaryOnSurface}`}>{linkedItemsCountLine(items.length)}</p>
    );
  }
  return (
    <div className="space-y-1">
      <p className={`text-sm font-medium ${textSecondaryOnSurface}`}>
        {linkedItemsCountLine(items.length)}
      </p>
      <ul
        aria-label="Linked items"
        className={`list-disc space-y-1 pl-5 text-sm ${textSecondaryOnSurface}`}
      >
        {items.map((item) => (
          <li key={item.key}>
            {item.href === undefined ? (
              <span>{item.label}</span>
            ) : (
              <Link className={`underline ${linkText} ${linkHoverText}`} to={item.href}>
                {item.label}
              </Link>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

/**
 * The control that deletes a whole file or image (`version === undefined`) or one earlier version
 * of it (`version !== undefined`), on the artifact's own page: a `Delete` or `Delete version <N>`
 * button that opens one confirmation dialog naming the file, listing every item linking to it
 * (edges and check-result screenshots), and offering `Delete` and `Cancel`.
 *
 * Whole-file delete sends `DELETE /api/v1/artifacts/{id}` and hands the removed artifact to
 * `onRemoved`, which takes the page back to the owner's list (issue artifacts tab or project
 * documents list). Version delete sends `DELETE /api/v1/artifacts/{id}/versions/{number}` and
 * stays on the version's page, which refreshes to show the version's deleted text.
 */
export function RemoveFile({
  artifact,
  onRemoved,
  version,
}: {
  readonly artifact: Artifact;
  readonly onRemoved?: (removed: Artifact) => void;
  readonly version?: number;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [confirming, setConfirming] = useState(false);
  // The owner's list, which the delete's row waits on to take the file away.
  const listKey: QueryKey =
    artifact.issue_key === null
      ? ["project", artifact.project, "artifacts"]
      : ["artifacts", artifact.issue_key];
  const [unsettledOf, holdThrough] = useListReadBound(listKey);

  type RemoveVariables = { readonly artifact: Artifact; readonly version: number | undefined };

  const remove = useKeyedWrite({
    inline: true,
    label: ({ artifact: target, version: targetVersion }: RemoveVariables) =>
      targetVersion === undefined
        ? `Delete ${target.name}`
        : `Delete version ${targetVersion} of ${target.name}`,
    method: "DELETE",
    write: ({ artifact: target, version: targetVersion }, bounds) =>
      removedEvenIfGone(
        targetVersion === undefined
          ? api.deleteArtifact(target.id, bounds)
          : api.deleteArtifactVersion(target.id, targetVersion, bounds),
        isArtifactNotFound
      ),
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: (_result, { artifact: removed, version: removedVersion }, press: WritePress) => {
      if (removedVersion === undefined) {
        // A whole delete goes back to the owner's list, which from then on draws no file: a read
        // of it out now began before the delete and would put the file back as it lands, so it
        // is cancelled, and the file is taken out of what the list holds, where it holds any.
        void queryClient.cancelQueries({ exact: true, queryKey: listKey });
        queryClient.setQueryData<Artifact[]>(listKey, (items) =>
          items?.filter((item) => item.id !== removed.id)
        );
      }
      // The button waits on the owner's list, which takes the row away: a read of it begun after
      // the delete answered, which joins the fetch the refresh below begins rather than sending
      // another, or begins one where the refresh begins none - on the file's page, where nothing
      // draws the list and the refresh only marks it stale (`refetchJoining`).
      const list = refetchJoining(queryClient, listKey);
      // Every read the delete moves is read again as its `artifact.removed` reads it, whether or
      // not the live stream is up (`fileRemovalTargets`): the file's own reads and its owner's
      // list, the summary that lists it and the names reads of its address.
      refreshQueries(queryClient, fileRemovalTargets(removed, removedVersion));
      onRemoved?.(removed);
      return holdThrough(removed.id, list, press).finally(() => setConfirming(false));
    },
  });

  const unsettled = unsettledOf(artifact.id);
  const targetName = (remove.variables?.artifact ?? artifact).name;
  const targetVersion = remove.variables?.version ?? version;
  const actionLabel =
    targetVersion === undefined
      ? `the delete of “${targetName}”`
      : `the delete of version ${targetVersion} of “${targetName}”`;
  const problem = remove.isError
    ? endedStopped(remove)
      ? stoppedWriteNote(actionLabel, "made", {
          again: "Delete",
          method: remove.method,
          stopped: remove.error,
        })
      : apiErrorMessage(
          remove.error,
          targetVersion === undefined
            ? "Could not delete the file."
            : `Could not delete version ${targetVersion}.`
        )
    : unsettled === undefined
      ? undefined
      : `${ARTIFACTS_NOT_LOADED} ${unsettled}.`;

  const busy = remove.isPending ? "Deleting…" : undefined;
  const buttonLabel = version === undefined ? "Delete" : `Delete version ${version}`;
  const dialogTitle =
    version === undefined
      ? `Delete ${artifact.name}?`
      : `Delete version ${version} of ${artifact.name}?`;
  const dialogBody =
    version === undefined
      ? "Dispatch deletes every version of this file and its bytes. The history keeps a record of the delete. You cannot undo it."
      : "Dispatch deletes the bytes of this version. The other versions do not change. You cannot undo it.";

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <RefusableButton
        busy={busy}
        look="secondary-compact"
        onPress={() => setConfirming(true)}
        refusal={null}
      >
        {buttonLabel}
      </RefusableButton>
      {problem === undefined || confirming ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
      {confirming ? (
        <ConfirmDialog
          body={dialogBody}
          busyLabel={busy}
          confirmLabel="Delete"
          details={<LinkedItemsList artifactId={artifact.id} />}
          onCancel={() => setConfirming(false)}
          onConfirm={() =>
            submitGuard.guard(() =>
              remove.isError ? remove.retry() : remove.mutate({ artifact, version })
            )
          }
          problem={problem}
          title={dialogTitle}
        />
      ) : null}
    </div>
  );
}
