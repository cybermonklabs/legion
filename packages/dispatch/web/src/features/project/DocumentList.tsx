import { Button, CLEARANCE_FOR_28, Field, Input } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import { usePageRead } from "../../api/page-error";
import { projectDocumentsQuery } from "../../api/queries";
import type { ArtifactV2 } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { armAcceptedPress, focusNoScroll } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { TruncatedText } from "../../components/TruncatedText";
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
      aria-label={document.name}
      className={`flex flex-wrap items-center gap-x-4 gap-y-2 border-t py-3 sm:grid sm:grid-cols-[minmax(0,1fr)_auto_auto_auto] ${borderDefault}`}
    >
      <div className={`flex min-w-0 basis-full flex-col ${CLEARANCE_FOR_28}`}>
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

export function DocumentList({ project }: { project: string }): ReactNode {
  const upload = useArtifactUpload({ project }, { immediate: true });
  const options = projectDocumentsQuery(project);
  const documents = useQuery(options);
  const read = usePageRead(options.queryKey, documents);
  const choose = useRef<HTMLButtonElement>(null);

  if (read.replaced) {
    return <PageError message="Could not load documents." reads={[read]} />;
  }
  if (documents.data === undefined) {
    return <LoadingSkeleton label="Loading project documents" />;
  }

  return (
    <section aria-label="Project documents" className="space-y-4">
      <RefreshFailed reads={[read]} what="the documents" />
      <CreateDocument documents={documents.data} owner={{ project }} />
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
      {documents.data.length === 0 ? (
        <EmptyState label="Project documents empty state" message="No documents yet." />
      ) : (
        <ul>
          {documents.data.map((document) => (
            <DocumentRow document={document} key={document.id} />
          ))}
        </ul>
      )}
    </section>
  );
}
