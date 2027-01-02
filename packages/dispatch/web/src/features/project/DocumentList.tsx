import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { Button, Field, Input, XL_CLEARANCE_FOR_28 } from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef } from "react";
import { Link } from "react-router-dom";
import { usePageRead } from "../../api/page-error";
import {
  documentPagesDisagree,
  documentsIn,
  projectDocumentHolding,
  projectDocumentsQuery,
} from "../../api/project-documents";
import { failedRead } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { EmptyState } from "../../components/EmptyState";
import { armAcceptedPress, focusableIn, focusNoScroll } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { RowWindow, useWindowRow, WINDOW_ROW_ATTRIBUTE } from "../../components/RowWindow";
import { ONE_POPULATION, queryContinuation } from "../../components/row-paging";
import { TruncatedText } from "../../components/TruncatedText";
import { nextPageRead, retryPages } from "../../hooks/read-button";
import { useNextPageFocus } from "../../hooks/useNextPageFocus";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  linkHoverText,
  linkText,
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

function DocumentRow({ document }: { document: ArtifactV2 }): ReactNode {
  const size = document.latest_version_size;
  return (
    <li
      {...useWindowRow()}
      aria-label={document.name}
      className={`flex flex-wrap items-center gap-x-4 gap-y-2 border-t py-3 sm:grid sm:grid-cols-[minmax(0,1fr)_auto_auto_auto] ${borderDefault}`}
    >
      <div className={`flex min-w-0 basis-full flex-col ${XL_CLEARANCE_FOR_28}`}>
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
        {size === null ? null : ` · ${formatArtifactBytes(size)}`}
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

const DOCUMENT_ROW_PX = 64;

const documentHeights = new WeakMap<ArtifactV2, number>();

const MORE_DOCUMENTS = {
  loading: "Loading…",
  more: "Load more documents",
  refused: "Could not load more documents.",
  retry: "Retry",
};

export function DocumentList({ project }: { project: string }): ReactNode {
  const upload = useArtifactUpload({ project }, { immediate: true });
  const queryClient = useQueryClient();
  const query = projectDocumentsQuery(project);
  const documents = useInfiniteQuery(query);
  const read = usePageRead(query.queryKey, {
    data: documents.data,
    error: documents.error,
    fetchStatus: documents.fetchStatus,
    refetch: retryPages(documents, queryClient, query.queryKey),
  });
  const choose = useRef<HTMLButtonElement>(null);
  const pages = documents.data?.pages;
  const rows = useMemo(() => documentsIn(pages ?? []), [pages]);
  const after = queryContinuation(queryClient, query, String, documents, ONE_POPULATION);
  const { onPagePress, pageControlRef, section } = useNextPageFocus({
    hasMore: after.cursor !== undefined,
    last: rows.at(-1)?.id,
    page: nextPageRead(documents),
    rowAttribute: WINDOW_ROW_ATTRIBUTE,
    stopIn: (row) => focusableIn(row)[0],
  });

  useEffect(() => {
    if (pages === undefined || !documentPagesDisagree(pages)) return;
    refreshQueries(queryClient, [
      { exact: true, queryKey: projectDocumentsQuery(project).queryKey },
    ]);
  }, [pages, project, queryClient]);

  if (read.replaced) {
    return <PageError message="Could not load documents." reads={[read]} />;
  }
  if (pages === undefined) {
    return <LoadingSkeleton label="Loading project documents" />;
  }
  const total = pages.at(-1)?.total ?? rows.length;

  return (
    <section aria-label="Project documents" className="space-y-4" ref={section}>
      <RefreshFailed
        drawn={failedRead(queryClient, query.queryKey)?.nextPage !== true}
        reads={[read]}
        what="the documents"
      />
      <CreateDocument
        check={(title) => projectDocumentHolding(project, title)}
        owner={{ project }}
      />
      <section className={`space-y-3 border-b py-3 ${borderDefault}`}>
        <Field label="Summary (optional)">
          <Input
            onChange={(event) => upload.setSummary(event.target.value)}
            value={upload.summary}
          />
        </Field>
        <ArtifactDropZone upload={upload}>
          {/* biome-ignore lint/a11y/noStaticElementInteractions: the whole dashed area stays pressable and gives the focus to Choose file, which is its only tab stop */}
          {/* biome-ignore lint/a11y/useKeyWithClickEvents: a keyboard reaches Choose file inside this area, and its press comes here */}
          <div
            className={`w-full rounded-lg border border-dashed p-4 text-center ${borderStrong} ${surfaceMutedBg}`}
            onClick={() => {
              if (choose.current !== null) {
                focusNoScroll(choose.current);
                armAcceptedPress(choose.current);
              }
              upload.openPicker();
            }}
          >
            <span className={`block text-sm ${textSecondaryOnSurface}`}>
              Drop a file here, or choose one to upload.
            </span>
            <span className="mt-3 inline-block">
              <Button data-acts-at-once="" ref={choose} variant="secondary">
                Choose file
              </Button>
            </span>
          </div>
        </ArtifactDropZone>
        <ArtifactUploadStatus upload={upload} />
      </section>
      {rows.length === 0 ? (
        <EmptyState label="Project documents empty state" message="No documents yet." />
      ) : (
        <RowWindow
          after={after}
          estimate={() => DOCUMENT_ROW_PX}
          label={`${total} project documents`}
          onPagePress={onPagePress}
          pageControlRef={pageControlRef}
          rowKey={({ id }) => id}
          rows={rows}
          sharedScroll={documentHeights}
          total={total}
          words={MORE_DOCUMENTS}
        >
          {(document) => <DocumentRow document={document} />}
        </RowWindow>
      )}
    </section>
  );
}
