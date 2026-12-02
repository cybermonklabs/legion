import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import {
  type ArtifactOwner,
  api,
  apiErrorMessage,
  isArtifactNotFound,
  removedEvenIfGone,
} from "../../api/client";
import { waitingForPausedReads } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import type {
  Artifact,
  ArtifactReferences,
  ArtifactScreenshot,
  ReferencedBy,
} from "../../api/types";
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
import { refreshOwnerArtifacts } from "./ArtifactUpload";
import { ARTIFACTS_NOT_LOADED } from "./DocumentWayBack";

/** Who holds `artifact`: its issue or its project. Conversation files are not deletable. */
function fileOwner(artifact: Artifact): ArtifactOwner {
  if (artifact.session_id !== null) {
    return { session: artifact.session_id };
  }
  return artifact.issue_key === null
    ? { project: artifact.project }
    : { issue: artifact.issue_key };
}

/**
 * Refreshes every read that shows the file or its versions, so a delete of the whole file or of
 * one earlier version lands on the open page with no reload.
 */
function refreshFile(queryClient: QueryClient, artifact: Artifact): Promise<void> {
  const list = refreshOwnerArtifacts(queryClient, fileOwner(artifact));
  void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
  void queryClient.invalidateQueries({
    queryKey: ["artifact-ref", `${artifact.project}/${artifact.slug}`],
  });
  return list;
}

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

/** Formats one incoming reference edge from `GET /api/v1/artifacts/{id}/references` into its
 *  `dispatch://` reference, or `<kind> <id>` when no owner or ref_key is present. */
function referencedByReference(item: ReferencedBy): string {
  if (item.kind === "artifact") {
    if (item.ref_key !== undefined && item.ref_key !== "") {
      if (item.ref_key.startsWith("agent/")) {
        const [, session, slug] = item.ref_key.split("/");
        if (session !== undefined && slug !== undefined) {
          return `dispatch://agent/${session}/artifact/${slug}`;
        }
      }
      const slash = item.ref_key.indexOf("/");
      if (slash > 0) {
        const owner = item.ref_key.slice(0, slash);
        const slug = item.ref_key.slice(slash + 1);
        if (item.issue_key !== null && item.issue_key !== "" && slug === "spec") {
          return `dispatch://${item.issue_key}/spec`;
        }
        return `dispatch://${owner}/artifact/${slug}`;
      }
    }
    return `artifact ${item.id}`;
  }
  if (item.kind === "issue") return `dispatch://${item.id}`;
  if (
    (item.kind === "comment" || item.kind === "ask" || item.kind === "message") &&
    item.issue_key !== null &&
    item.issue_key !== ""
  ) {
    return `dispatch://${item.issue_key}/${item.kind}/${item.id}`;
  }
  return `${item.kind} ${item.id}`;
}

/** Builds a linkable entry from a `dispatch://` reference string or plain fallback label. */
function linkedItemFromReference(key: string, reference: string): LinkedItem {
  const route = parseNodeReference(reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const label = route === undefined ? reference : shortForm(route);
  return { href, key, label };
}

/** Every item that links to the file from `GET /api/v1/artifacts/{id}/references`: each edge in
 *  `referenced_by` and each check result in `screenshots`. */
export function linkedItemsOf(references: ArtifactReferences): LinkedItem[] {
  const edges = (references.referenced_by ?? []).map((edge, index) =>
    linkedItemFromReference(`edge:${edge.kind}:${edge.id}:${index}`, referencedByReference(edge))
  );
  const screenshots = (references.screenshots ?? []).map((shot: ArtifactScreenshot, index) =>
    linkedItemFromReference(`screenshot:${shot.result_id}:${index}`, shot.ref)
  );
  return [...edges, ...screenshots];
}

/** The count line above the list of items that link to a file, matching `dispatch artifact-delete`. */
function linkedCountLine(count: number): string {
  return count === 1 ? "1 item links to this file:" : `${count} items link to this file:`;
}

/**
 * The list of items linking to `artifact`, read when the file delete confirmation dialog opens.
 * While the read is in flight it says so; when it fails it shows the error without blocking
 * Delete; when it answers empty it says "Nothing links to this file."; otherwise it shows the
 * count line and one link per item.
 */
function LinkedItemsList({ artifactId }: { readonly artifactId: string }): ReactNode {
  const query = useQuery({
    queryKey: ["artifact", artifactId, "references"],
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
    return <p className={`text-sm ${textSecondaryOnSurface}`}>Nothing links to this file.</p>;
  }
  return (
    <div className="space-y-1">
      <p className={`text-sm font-medium ${textSecondaryOnSurface}`}>
        {linkedCountLine(items.length)}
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
  readonly onRemoved?: (removed: Artifact, deletedVersion: number | undefined) => void;
  readonly version?: number;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [confirming, setConfirming] = useState(false);
  const [unsettledOf, holdThrough] = useListReadBound(
    artifact.issue_key === null
      ? ["project", artifact.project, "artifacts"]
      : ["artifacts", artifact.issue_key]
  );

  type RemoveVariables = { readonly artifact: Artifact; readonly version: number | undefined };

  const remove = useKeyedWrite({
    inline: true,
    label: ({ artifact: target, version: targetVersion }: RemoveVariables) =>
      targetVersion === undefined
        ? `Delete ${target.name}`
        : `Delete version ${targetVersion} of ${target.name}`,
    method: "DELETE",
    write: ({ artifact: target, version: targetVersion }, bounds) =>
      targetVersion === undefined
        ? removedEvenIfGone(api.deleteArtifact(target.id, bounds), isArtifactNotFound)
        : removedEvenIfGone(
            api.deleteArtifactVersion(target.id, targetVersion, bounds),
            isArtifactNotFound
          ),
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: (_result, { artifact: removed, version: deletedVersion }, press: WritePress) => {
      const list = waitingForPausedReads(queryClient, () => refreshFile(queryClient, removed));
      onRemoved?.(removed, deletedVersion);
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
