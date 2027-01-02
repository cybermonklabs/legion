import type { Artifact } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { usePageRead } from "../../api/page-error";
import { listAllProjectDocuments } from "../../api/queries";
import { exactTimeLabel } from "../../components/list/age";
import { RefreshFailed } from "../../components/RefreshFailed";
import { SectionError } from "../../components/SectionError";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import { card, textSecondaryOnSurface } from "../../theme/shell-classes";
import { UnsavedInput } from "../doc/UnsavedInput";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { AgentName } from "../refs/AgentName";
import { POST_MARK_WORDS, postDeletion } from "../refs/post-marks";

export type DeletedDocumentOwner = { readonly issue: string } | { readonly project: string };

const RESTORE_HELD = "This Dispatch does not restore documents yet.";

export function DeletedDocument({
  artifact,
}: {
  readonly artifact: Pick<Artifact, "id" | "name" | "deleted_at" | "deleted_by">;
}): ReactNode {
  const deleted = postDeletion(artifact);
  return (
    <section aria-label={artifact.name} className="space-y-4" data-testid="deleted-document">
      <header className={`space-y-1 rounded-lg p-3 ${card}`}>
        <h2
          className={`min-w-0 break-words text-xl font-semibold ${textPrimaryOnSurface}`}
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

export function DeletedDocumentRoute({
  children,
  owner,
  slug,
}: {
  readonly children: ReactNode;
  readonly owner: DeletedDocumentOwner;
  readonly slug: string;
}): ReactNode {
  const queryKey =
    "issue" in owner
      ? ["artifacts", owner.issue, "include_deleted"]
      : ["project", owner.project, "artifacts", "include_deleted"];
  const documents = useQuery<readonly (Artifact | ArtifactV2)[]>({
    queryKey,
    queryFn: () =>
      "issue" in owner
        ? api.listArtifacts(owner.issue, { include_deleted: true })
        : listAllProjectDocuments(owner.project, true),
  });
  const read = usePageRead(queryKey, documents);
  if (read.replaced) {
    return (
      <SectionError error={read.error} message="Could not load this document." reads={[read]} />
    );
  }
  if (documents.data === undefined) {
    return <p className={textMutedOnCanvas}>Loading document…</p>;
  }
  const artifact = artifactAtAddress(documents.data, slug);
  return (
    <>
      <RefreshFailed className="mb-4" reads={[read]} what="this document" />
      {artifact === undefined ? (
        children
      ) : artifact.deleted_at === undefined ? (
        <p className={textMutedOnCanvas}>Loading document…</p>
      ) : (
        <DeletedDocument artifact={artifact} />
      )}
    </>
  );
}
