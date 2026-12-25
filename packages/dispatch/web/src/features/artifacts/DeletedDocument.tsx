import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import type { Artifact } from "../../api/types";
import { exactTimeLabel } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import { card, textSecondaryOnSurface } from "../../theme/shell-classes";
import { UnsavedInput } from "../doc/UnsavedInput";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { AgentName } from "../refs/AgentName";
import { POST_MARK_WORDS, postDeletion } from "../refs/post-marks";
import { RestoreDocument } from "./DocumentWayBack";

export type DeletedDocumentOwner = { readonly issue: string } | { readonly project: string };

/** The header groups the title and deletion mark before the Restore control. */
export function DeletedDocument({ artifact }: { readonly artifact: Artifact }): ReactNode {
  const deleted = postDeletion(artifact);
  return (
    <section aria-label={artifact.name} className="space-y-4" data-testid="deleted-document">
      <header
        className={`flex flex-wrap items-center justify-between gap-3 rounded-lg p-3 ${card}`}
      >
        <div className="min-w-0 space-y-1">
          <h2
            className={`min-w-0 break-words text-lg font-semibold ${textPrimaryOnSurface}`}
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
        </div>
        <RestoreDocument artifact={artifact} key={artifact.id} />
      </header>
      <UnsavedInput artifactId={artifact.id} />
      <KeptEditsPanel answer={{ kind: "deleted" }} artifactId={artifact.id} />
    </section>
  );
}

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
        retrying={documents.isFetching}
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
