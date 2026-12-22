import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import { card, textSecondaryOnSurface } from "../../theme/shell-classes";
import { UnsavedInput } from "../doc/UnsavedInput";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { AgentName } from "../refs/AgentName";
import { POST_MARK_WORDS, postDeletion } from "../refs/post-marks";
import { exactTimeLabel } from "../refs/Timestamp";

/** Who holds the deleted document a route names: an issue or a project. */
export type DeletedDocumentOwner = { readonly issue: string } | { readonly project: string };

/** What the deleted page says in place of a restore: this build restores no document. */
const RESTORE_HELD = "This Dispatch does not restore documents yet.";

/**
 * The page of a deleted document: its name, who deleted it and when - "Deleted by <who> at
 * <time>." - that this Dispatch does not restore documents yet, and none of its text, which no
 * read answers while it is deleted (`410 ARTIFACT_DELETED`). This build writes no delete mark; a
 * database that already holds one answers it. A person is named by their login and a session by
 * its name, as everywhere (`AgentName`). The time is the instant itself, which "at" reads.
 *
 * It is where the page learns the delete: the issue's document address draws it once the issue's
 * read leaves the document out, and the project's once the document's own read answers `410`.
 * Each address draws this page in place of the document's editor. The editor's teardown is its
 * effect's cleanup, which React runs after the commit that removes it and may run after this page
 * first paints; it closes the editor's live Yjs document, its socket and its pending sync. What
 * the browser still holds of the document is the rows of edits no room took: the page deletes none
 * of them and shows them (`KeptEditsPanel`), and only the person's Discard removes one. Edits the
 * browser could not keep in a row are shown as not saved, with their text (`UnsavedInput`).
 */
export function DeletedDocument({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const deleted = postDeletion(artifact);
  return (
    <section aria-label={artifact.name} className="space-y-4" data-testid="deleted-document">
      <header className={`space-y-1 rounded-lg p-3 ${card}`}>
        <h2
          className={`min-w-0 break-words text-lg font-semibold ${textPrimaryOnSurface}`}
          // The page a deleted document's address draws: its name is the tab's first screen.
          {...{ elementtiming: "issue-panel-content" }}
        >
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
        <p className={`text-sm ${textSecondaryOnSurface}`}>{RESTORE_HELD}</p>
      </header>
      <UnsavedInput artifactId={artifact.id} />
      <KeptEditsPanel answer={{ kind: "deleted" }} artifactId={artifact.id} />
    </section>
  );
}

/**
 * What the address of a document its owner's own read does not hold draws: the deleted page of
 * the document `slug` names among its owner's documents, deleted ones included
 * (`include_deleted`), and `missing` where none answers to it. A read of a deleted document by its
 * address answers `410 ARTIFACT_DELETED`, which names no version and no text, so the mark is read
 * from this list. This Dispatch writes no mark and restores no document; a database an earlier
 * Dispatch served can hold marks. The keys sit under the owner's list's own (`["artifacts", issue]`,
 * `["project", project, "artifacts"]`), so every refresh of that list - a delete, and the live
 * stream's `artifact.removed` and an earlier Dispatch's `artifact.restored` (`api/event-refresh.ts`)
 * - reads this one again too. A document the list answers live is one the owner's own read has not
 * caught up with yet: the page draws it once that read does, and until then it is loading.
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
