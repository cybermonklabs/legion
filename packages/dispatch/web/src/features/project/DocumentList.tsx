import { Button, FieldControl, Row, RowActionFragment, RowFragment, RowGrid, Tooltip } from "@legion/design";
import { Link as ActionLink } from "@legion/design/components/forms/Link";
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
import { Link, useLinkClickHandler } from "react-router-dom";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { approvalPillClassName } from "../../components/approval-pill";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { formatArtifactBytes, versionsNewestFirst } from "../artifacts/ArtifactHeader";
import {
  ArtifactDropZone,
  ArtifactUploadStatus,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import { CreateDocument } from "../artifacts/CreateDocument";
import { ApprovalFeedback, useApprovalChip } from "../doc/ApprovalChip";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";

function documentUpdatedAt(document: Artifact): string {
  return document.versions?.at(-1)?.created_at ?? document.created_at;
}

function DocumentRow({ document }: { document: Artifact }): ReactNode {
  // The latest version's stored size (its markdown's bytes), so a document near the size cap
  // shows in the list without being opened.
  const size = versionsNewestFirst(document.versions)[0]?.size;
  const approval = useApprovalChip({ artifact: document });
  const ownerHref = document.issue_key === null ? undefined : buildIssuePath({ key: document.issue_key, kind: "issue" });
  const openOwner = useLinkClickHandler<HTMLAnchorElement>(ownerHref ?? "");
  return (
    <li aria-label={document.name} className={`border-t py-3 ${borderDefault}`}>
      <Row>
        <RowGrid composition="fragments">
          <RowFragment id="document" place="words">
            {document.issue_key === null ? (
              <Link
                className={`min-w-0 truncate font-medium ${linkText} ${linkHoverText}`}
                to={buildProjectPath({ kind: "document", project: document.project, slug: document.slug })}
              >
                <TruncatedText title={document.name}>{document.name}</TruncatedText>
              </Link>
            ) : (
              <Link
                className={`min-w-0 truncate font-medium ${linkText} ${linkHoverText}`}
                to={buildIssuePath({ key: document.issue_key, kind: "artifact", slug: document.slug })}
              >
                <TruncatedText title={document.name}>{document.name}</TruncatedText>
              </Link>
            )}
          </RowFragment>
          <RowActionFragment
            id="copy"
            action={{ kind: "copy", id: "copy", value: buildDispatchReference(documentRoute(document)), what: "reference" }}
            dataAttributes={{ "data-copy-ref": "" }}
          />
          {approval === null ? null : (
            <RowFragment id="approval" place="actions">
              <Tooltip keepTrigger content={approval.tooltip}>
                <Button
                  aria-describedby={approval.factsId}
                  aria-haspopup="dialog"
                  className={approvalPillClassName(approval.approval.state, approval.size)}
                  data-approval-artifact={approval.artifactMark}
                  onClick={approval.openReviews}
                  ref={approval.chipButton}
                  variant="ghost"
                >
                  {approval.label}
                </Button>
              </Tooltip>
            </RowFragment>
          )}
          {ownerHref === undefined ? null : (
            <RowFragment id="owner" place="actions">
              <ActionLink
                className={`rounded-full border px-2 py-1 type-meta ${borderDefault} ${surfaceMutedBg}`}
                href={ownerHref}
                onClick={openOwner}
              >
                {document.issue_key}
              </ActionLink>
            </RowFragment>
          )}
          <RowFragment id="facts" place="attribution">
            <span className={`type-meta ${textSecondaryOnCanvas}`}>
              {document.kind}
              {size === undefined ? null : ` · ${formatArtifactBytes(size)}`}
            </span>
            <Timestamp at={documentUpdatedAt(document)} className={`type-meta ${textMutedOnCanvas}`} ownStop />
          </RowFragment>
        </RowGrid>
      </Row>
      {approval === null ? null : <ApprovalFeedback controller={approval} />}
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
