import { Button, FieldControl, Row } from "@legion/design";
import { EmptyState } from "@legion/design/components/EmptyState";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  borderDefault,
  borderStrong,
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { formatArtifactBytes, versionsNewestFirst } from "../artifacts/ArtifactHeader";
import {
  ArtifactDropZone,
  ArtifactUploadStatus,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import { CreateDocument } from "../artifacts/CreateDocument";
import { ApprovalChip } from "../doc/ApprovalChip";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { documentRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";

function documentUpdatedAt(document: Artifact): string {
  return document.versions?.at(-1)?.created_at ?? document.created_at;
}

/** One document of the project's list. Its groups, in this order: Name (the document's link, its
 *  copy-reference button and its approval chip), Kind (the kind and the latest version's size),
 *  Issue (the issue it belongs to, when it has one) and Updated. From `sm` they are the four
 *  columns of a grid whose first column shrinks, the name truncating with its whole text as its
 *  title; on a phone Name takes a line of its own and the other three share the line under it,
 *  each moving to the next line whole when that line is too narrow. */
function DocumentRow({ document }: { document: Artifact }): ReactNode {
  // The latest version's stored size (its markdown's bytes), so a document near the size cap
  // shows in the list without being opened.
  const size = versionsNewestFirst(document.versions)[0]?.size;
  return (
    <li aria-label={document.name} className={`border-t py-3 ${borderDefault}`}>
      {/* From `sm` a four-column grid; on a phone the name takes its own line and the kind, the
          issue and the time share the line under it; a two-column grid would stack the kind
          over a blank cell and put the time a line below both. */}
      <Row className="flex flex-wrap items-center gap-x-4 gap-y-2 sm:grid sm:grid-cols-[minmax(0,1fr)_auto_auto_auto]">
        <div className="min-w-0 basis-full">
          <div className="flex min-w-0 items-center gap-1">
            {document.issue_key === null ? (
              <Link
                className={`min-w-0 truncate font-medium ${linkText} ${linkHoverText}`}
                to={buildProjectPath({
                  kind: "document",
                  project: document.project,
                  slug: document.slug,
                })}
              >
                <TruncatedText title={document.name}>{document.name}</TruncatedText>
              </Link>
            ) : (
              <Link
                className={`min-w-0 truncate font-medium ${linkText} ${linkHoverText}`}
                to={buildIssuePath({
                  key: document.issue_key,
                  kind: "artifact",
                  slug: document.slug,
                })}
              >
                <TruncatedText title={document.name}>{document.name}</TruncatedText>
              </Link>
            )}
            <CopyRefButton route={documentRoute(document)} />
          </div>
          <ApprovalChip artifact={document} />
        </div>
        <span className={`type-meta ${textSecondaryOnCanvas}`}>
          {document.kind}
          {size === undefined ? null : ` · ${formatArtifactBytes(size)}`}
        </span>
        <span className="type-meta max-sm:empty:hidden">
          {document.issue_key === null ? null : (
            <Link
              className={`rounded-full border px-2 py-1 font-medium ${borderDefault} ${surfaceMutedBg} ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: document.issue_key, kind: "issue" })}
            >
              {document.issue_key}
            </Link>
          )}
        </span>
        <Timestamp at={documentUpdatedAt(document)} className={`type-meta ${textMutedOnCanvas}`} />
      </Row>
    </li>
  );
}

export function DocumentList({ project }: { project: string }): ReactNode {
  // Documents upload the moment a file is picked or dropped; there is no staging step here.
  const upload = useArtifactUpload({ project }, { immediate: true });
  const documents = useQuery({
    queryKey: ["project", project, "artifacts"],
    queryFn: () => api.listProjectArtifacts(project, true),
  });

  if (documents.isPending) {
    return <LoadingSkeleton label="Loading project documents" />;
  }
  if (documents.isError) {
    return <p className={dangerText}>Could not load documents.</p>;
  }

  return (
    <section aria-label="Project documents" className="space-y-4">
      <CreateDocument documents={documents.data ?? []} owner={{ project }} />
      <section className={`space-y-3 border-b py-3 ${borderDefault}`}>
        <label
          className={`block type-body font-medium ${textSecondaryOnSurface}`}
          htmlFor="artifact-summary"
        >
          Summary (optional)
          <FieldControl
            className={`mt-1 block w-full rounded-control px-3 py-2 font-normal outline-none ${inputClasses(true)}`}
            id="artifact-summary"
            onChange={(event) => upload.setSummary(event.target.value)}
            value={upload.summary}
          />
        </label>
        <ArtifactDropZone upload={upload}>
          <Button
            className={`flex w-full flex-col rounded-card border border-dashed p-4 text-center ${borderStrong} ${surfaceMutedBg}`}
            onClick={upload.openPicker}
            variant="ghost"
          >
            <span className={`block type-body ${textSecondaryOnSurface}`}>
              Drop a file here, or choose one to upload.
            </span>
            <span
              className={`mt-3 inline-block rounded-control border px-3 py-2 type-body font-medium ${borderStrong} ${surfaceBg} ${textSecondaryOnSurface}`}
            >
              Choose file
            </span>
          </Button>
        </ArtifactDropZone>
        <ArtifactUploadStatus upload={upload} />
      </section>
      {(documents.data ?? []).length === 0 ? (
        <EmptyState label="Project documents empty state" message="No documents yet." />
      ) : (
        <ul>
          {(documents.data ?? []).map((document) => (
            <DocumentRow document={document} key={document.id} />
          ))}
        </ul>
      )}
    </section>
  );
}
