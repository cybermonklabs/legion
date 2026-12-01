import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import { card, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { POST_MARK_WORDS, postDeletion } from "../refs/post-marks";
import { exactTimeLabel } from "../refs/Timestamp";
import { RestoreDocument } from "./DocumentWayBack";

/** Who holds the deleted document a route names: an issue or a project. */
export type DeletedDocumentOwner = { readonly issue: string } | { readonly project: string };

/**
 * The page of a deleted document: its name, who deleted it and when - "Deleted by <who> at
 * <time>." - and Restore (`RestoreDocument`), and none of its text, which no read answers while
 * it is deleted (`410 ARTIFACT_DELETED`). A person is named by their login and a session by its
 * name, as everywhere (`AgentName`). The time is the instant itself, which "at" reads.
 */
export function DeletedDocument({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const deleted = postDeletion(artifact);
  return (
    <section aria-label={artifact.name} className="space-y-4" data-testid="deleted-document">
      <header
        className={`flex flex-wrap items-center justify-between gap-3 rounded-lg p-3 ${card}`}
      >
        <div className="min-w-0 space-y-1">
          <h2 className={`min-w-0 break-words text-lg font-semibold ${textPrimaryOnSurface}`}>
            {artifact.name}
          </h2>
          {deleted === null ? null : (
            <p className={`text-sm ${textSecondaryOnSurface}`}>
              {deleted.by === null ? (
                POST_MARK_WORDS.deleted
              ) : (
                <>
                  {POST_MARK_WORDS.deleted_by} <AgentName actor={deleted.by} inline />
                </>
              )}{" "}
              at <time dateTime={deleted.at}>{exactTimeLabel(new Date(deleted.at))}</time>.
            </p>
          )}
        </div>
        {/* Keyed by the document: the control holds its restore and what became of it, that
            document's alone, as the delete beside a live document's title is. */}
        <RestoreDocument artifact={artifact} key={artifact.id} />
      </header>
    </section>
  );
}

/**
 * What the address of a document its owner's own read does not hold draws: the deleted page of
 * the document `slug` names among its owner's documents, deleted ones included
 * (`include_deleted`), and `missing` where none answers to it. A read of a deleted document by its
 * address answers `410 ARTIFACT_DELETED`, which names no version and no text, so the mark is read
 * from this list. The keys sit under the owner's list's own (`["artifacts", issue]`,
 * `["project", project, "artifacts"]`), so every refresh of that list - a delete, a restore, the
 * live stream's `artifact.removed` and `artifact.restored` (`api/event-refresh.ts`) - reads this
 * one again too. A document that the list answers live is one a restore brought back before the
 * owner's own read answered it, which the page draws once it does: until then it is loading.
 */
export function DeletedDocumentRoute({
  missing,
  owner,
  slug,
}: {
  readonly missing: ReactNode;
  readonly owner: DeletedDocumentOwner;
  readonly slug: string;
}): ReactNode {
  const documents = useQuery({
    queryKey:
      "issue" in owner
        ? ["artifacts", owner.issue, "include_deleted"]
        : ["project", owner.project, "artifacts", "include_deleted"],
    // A project's list names its issues' documents too unless it is asked for the project's own
    // alone (`unlinked`), and one of those can hold the slug a project document's address names.
    queryFn: () =>
      "issue" in owner
        ? api.listArtifacts(owner.issue, { include_deleted: true })
        : api.listProjectArtifacts(owner.project, { include_deleted: true, unlinked: true }),
  });
  if (documents.isPending) {
    return <p className={textMutedOnCanvas}>Loading document…</p>;
  }
  if (documents.isError) {
    return (
      <QueryError
        error={documents.error}
        message="Could not load this document."
        onRetry={() => void documents.refetch()}
      />
    );
  }
  const artifact = artifactAtAddress(documents.data, slug);
  if (artifact === undefined) {
    return missing;
  }
  if (artifact.deleted_at === undefined) {
    return <p className={textMutedOnCanvas}>Loading document…</p>;
  }
  return <DeletedDocument artifact={artifact} />;
}
