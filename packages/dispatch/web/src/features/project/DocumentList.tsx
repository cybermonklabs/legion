import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { projectArtifactHolding, projectDocumentsQuery } from "../../api/project-documents";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { RowWindow, useWindowRow } from "../../components/RowWindow";
import { ONE_POPULATION, queryContinuation } from "../../components/row-paging";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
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
} from "../../theme/shell-classes";
import {
  ArtifactDropZone,
  ArtifactUploadStatus,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import { CreateDocument } from "../artifacts/CreateDocument";
import { formatArtifactBytes } from "../artifacts/file-words";
import { ApprovalChip } from "../doc/ApprovalChip";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { documentRoute } from "../refs/routes";

const DOCUMENT_ROW_PX = 64;

const MORE_DOCUMENTS = {
  loading: "Loading…",
  more: "Load more documents",
  refused: "Could not load more documents.",
  retry: "Retry",
};

function DocumentRow({ document }: { document: ArtifactV2 }): ReactNode {
  const size = document.latest_version_size ?? undefined;
  return (
    <li
      {...useWindowRow()}
      aria-label={document.name}
      className={`flex flex-wrap items-center gap-x-4 gap-y-2 border-t py-3 sm:grid sm:grid-cols-[minmax(0,1fr)_auto_auto_auto] ${borderDefault}`}
    >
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
      <span className={`text-xs ${textSecondaryOnCanvas}`}>
        {document.kind}
        {size === undefined ? null : ` · ${formatArtifactBytes(size)}`}
      </span>
      <span className="text-xs max-sm:empty:hidden">
        {document.issue_key === null ? null : (
          <Link
            className={`rounded-full border px-2 py-1 font-medium ${borderDefault} ${surfaceMutedBg} ${linkText} ${linkHoverText}`}
            to={buildIssuePath({ key: document.issue_key, kind: "issue" })}
          >
            {document.issue_key}
          </Link>
        )}
      </span>
      <Timestamp
        at={document.latest_version_at ?? document.created_at}
        className={`text-xs ${textMutedOnCanvas}`}
      />
    </li>
  );
}

export function DocumentList({ project }: { project: string }): ReactNode {
  const upload = useArtifactUpload({ project }, { immediate: true });
  const queryClient = useQueryClient();
  const query = projectDocumentsQuery(project);
  const documents = useInfiniteQuery(query);

  if (documents.isPending) {
    return <LoadingSkeleton label="Loading project documents" />;
  }
  const retry = (
    <button className="underline" onClick={() => void documents.refetch()} type="button">
      Retry
    </button>
  );
  if (documents.isError && documents.data === undefined) {
    return (
      <p className={dangerText} role="alert">
        Could not load documents. {retry}
      </p>
    );
  }
  const pages = documents.data?.pages ?? [];
  const rows = pages.flatMap((page) => page.items ?? []);
  const total = pages[0]?.total ?? rows.length;

  return (
    <section aria-label="Project documents" className="space-y-4">
      {documents.isError ? (
        <p className={dangerText} role="alert">
          Could not refresh the documents. What is below may be out of date. {retry}
        </p>
      ) : null}
      <CreateDocument
        check={(title) => projectArtifactHolding(project, title)}
        owner={{ project }}
      />
      <section className={`space-y-3 border-b py-3 ${borderDefault}`}>
        <label
          className={`block text-sm font-medium ${textSecondaryOnSurface}`}
          htmlFor="artifact-summary"
        >
          Summary (optional)
          <input
            className={`mt-1 block w-full rounded-lg px-3 py-2 font-normal outline-none ${inputClasses(true)}`}
            id="artifact-summary"
            onChange={(event) => upload.setSummary(event.target.value)}
            value={upload.summary}
          />
        </label>
        <ArtifactDropZone upload={upload}>
          <button
            className={`w-full rounded-xl border border-dashed p-4 text-center ${borderStrong} ${surfaceMutedBg}`}
            onClick={upload.openPicker}
            type="button"
          >
            <span className={`block text-sm ${textSecondaryOnSurface}`}>
              Drop a file here, or choose one to upload.
            </span>
            <span
              className={`mt-3 inline-block rounded-lg border px-3 py-2 text-sm font-medium ${borderStrong} ${surfaceBg} ${textSecondaryOnSurface}`}
            >
              Choose file
            </span>
          </button>
        </ArtifactDropZone>
        <ArtifactUploadStatus upload={upload} />
      </section>
      {rows.length === 0 ? (
        <EmptyState label="Project documents empty state" message="No documents yet." />
      ) : (
        <RowWindow
          after={queryContinuation(
            queryClient,
            query,
            (place) => place.after ?? String(place.offset),
            documents,
            ONE_POPULATION
          )}
          estimate={() => DOCUMENT_ROW_PX}
          label={`${total} project documents`}
          rowKey={(document) => document.id}
          rows={rows}
          total={total}
          words={MORE_DOCUMENTS}
        >
          {(document) => <DocumentRow document={document} />}
        </RowWindow>
      )}
    </section>
  );
}
