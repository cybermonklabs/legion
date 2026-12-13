import { Button, Row, RowActionFragment, RowFragment, RowGrid, Tooltip } from "@legion/design";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { useTooltips } from "@legion/design/components/surface";
import {
  highlightRing,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import type { ComponentType, ReactNode } from "react";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import type { Artifact, Version } from "../../api/types";
import { approvalPillClassName } from "../../components/approval-pill";
import { useAddressNavigate } from "../../lib/page-address";
import { ApprovalFeedback, useApprovalChip } from "../doc/ApprovalChip";
import { ConnectionDot } from "../doc/ConnectionDot";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { buildDispatchReference, buildReferencePath, documentRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import {
  CLOSED_ISSUE_REMOVE_REFUSAL,
  CLOSED_ISSUE_RENAME_REFUSAL,
  CorrectionForm,
  correctionIsOffered,
  RemovalNotice,
  removalIsOffered,
  useCorrectTitle,
  useRemoveDocument,
} from "./DocumentWayBack";

export function artifactVersionUrl(
  artifactID: string,
  version: number,
  // Links only: the server answers no-cache there, and a document as its Markdown file;
  // pictures keep the year-long cache.
  options: { download?: boolean } = {}
): string {
  const url = `/api/v1/artifacts/${encodeURIComponent(artifactID)}/versions/${version}`;
  return options.download === true ? `${url}?download=true` : url;
}

export function formatArtifactBytes(bytes: number | undefined): string {
  if (bytes === undefined) {
    return "Size unavailable";
  }
  if (bytes < 1024) {
    return `${bytes} B`;
  }
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(1)} KB`;
  }
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function versionLabel(version: Version): string {
  // A version's summary, as its writer gave it: the reading list's `artifact-version-summary`.
  return `Version ${version.number}${version.summary === null ? "" : ` — ${version.summary}`}`;
}

/** A copy of `versions` ordered latest first, the order every version list and picker shows. */
export function versionsNewestFirst(versions: readonly Version[] | null): Version[] {
  return [...(versions ?? [])].sort((left, right) => right.number - left.number);
}

interface ArtifactHeaderProps {
  readonly artifact: Artifact;
  readonly children: ReactNode;
  readonly highlight: boolean;
  readonly isClosed?: boolean;
  readonly onShowDiffChange?: (next: boolean) => void;
  readonly showDiff?: boolean;
  readonly showVersionPicker: boolean;
  readonly toolbar?: DocumentToolbar;
  readonly version: number | undefined;
}

function forDocument(Header: ComponentType<ArtifactHeaderProps>) {
  return function DocumentHeader(props: ArtifactHeaderProps): ReactNode {
    // The issue route reuses this position for different documents, whose drafts and writes must not mix.
    return <Header {...props} key={props.artifact.id} />;
  };
}

export const ArtifactHeader = forDocument(function ArtifactHeader({
  artifact,
  children,
  highlight,
  isClosed = false,
  onShowDiffChange,
  showDiff = false,
  showVersionPicker,
  toolbar,
  version,
}: ArtifactHeaderProps): ReactNode {
  const [highlighted, setHighlighted] = useState(highlight);
  const navigate = useAddressNavigate();
  const tooltips = useTooltips();
  const versions = versionsNewestFirst(toolbar?.versions ?? artifact.versions);
  const versionLabels = new Map(versions.map((item) => [String(item.number), versionLabel(item)]));
  const shown = version === undefined ? "" : String(version);
  const [versionsOpen, setVersionsOpen] = useState(false);
  const agentRoute = documentRoute(artifact);
  const agentSession = agentRoute.kind === "agent-artifact" ? agentRoute.session : undefined;
  const issueKey = artifact.issue_key;
  const drawn = useRef<string | undefined>(undefined);
  const approval = useApprovalChip({ artifact, variant: "header" });
  const correction = useCorrectTitle({
    artifact,
    refusal: isClosed ? CLOSED_ISSUE_RENAME_REFUSAL : null,
  });
  const removal = useRemoveDocument({
    artifact,
    refusal: isClosed ? CLOSED_ISSUE_REMOVE_REFUSAL : null,
    onRemoved(removed) {
      // A late removal must not navigate away from the document the reader opened meanwhile.
      if (issueKey !== null && drawn.current === removed.id) {
        navigate(buildIssuePath({ key: issueKey, kind: "artifact", slug: removed.slug }), {
          replace: false,
        });
      }
    },
  });

  useEffect(() => {
    drawn.current = artifact.id;
    return () => {
      drawn.current = undefined;
    };
  }, [artifact.id]);

  useEffect(() => {
    if (!highlight) {
      setHighlighted(false);
      return;
    }
    setHighlighted(true);
    const timeout = window.setTimeout(() => setHighlighted(false), 2000);
    return () => window.clearTimeout(timeout);
  }, [highlight]);

  return (
    <section className="space-y-4">
      <header
        className={`rounded-card p-3 ${card} ${highlighted ? highlightRing : ""}`}
        data-highlighted={highlighted ? "" : undefined}
        data-testid="artifact-header"
      >
        <Row>
          <RowGrid composition="fragments">
            <RowFragment id="document" place="words">
              {artifact.issue_key === null && agentSession === undefined ? (
                <Link
                  to={buildProjectPath({ kind: "documents", project: artifact.project })}
                  className={`inline-flex min-h-11 items-center type-body font-semibold ${linkText} ${linkHoverText}`}
                >
                  Project {artifact.project}
                </Link>
              ) : null}
              <h2 className={`min-w-0 break-words type-title ${textPrimaryOnSurface}`}>
                {artifact.name}
              </h2>
            </RowFragment>
            {agentSession === undefined ? null : (
              <RowFragment id="agent" place="attribution">
                <p className={`min-w-0 type-body font-semibold ${textSecondaryOnSurface}`}>
                  Agent{" "}
                  <AgentName className="min-w-0 break-words" sessionId={agentSession} storedTitle={undefined} />
                </p>
              </RowFragment>
            )}
            <RowActionFragment
              id="copy"
              action={{ kind: "copy", id: "copy", value: buildDispatchReference(documentRoute(artifact, version)), what: "reference" }}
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
                {approval.showApprove ? (
                  <Button
                    aria-label={approval.actionNames?.approve}
                    held={approval.pending}
                    onPress={approval.approve}
                    ref={approval.approveButton}
                    variant="primary"
                  >
                    {approval.approveLabel}
                  </Button>
                ) : null}
                {approval.drawsActions ? (
                  <Button
                    aria-label={approval.actionNames?.requestChanges}
                    held={approval.pending}
                    onClick={approval.openChanges}
                    ref={approval.requestChangesButton}
                  >
                    Request changes
                  </Button>
                ) : null}
              </RowFragment>
            )}
            {showVersionPicker || toolbar !== undefined ? (
              <RowFragment id="document-controls" place="actions">
                {showVersionPicker ? (
                  <MultiSelect
                    emptyMessage="No version matches that."
                    label="Version"
                    mode="single"
                    onOpenChange={setVersionsOpen}
                    onPick={(value) => {
                      if (value === shown) return;
                      const picked = value === "" ? undefined : Number(value);
                      navigate(
                        agentSession !== undefined
                          ? buildReferencePath(documentRoute(artifact, picked))
                          : artifact.issue_key === null
                            ? buildProjectPath({ kind: "document", project: artifact.project, slug: artifact.slug, version: picked })
                            : buildIssuePath({ key: artifact.issue_key, kind: "artifact", slug: artifact.slug, version: picked }),
                        { replace: false }
                      );
                    }}
                    open={versionsOpen}
                    optionLabel={(value) => value === "" ? "Current" : (versionLabels.get(value) ?? `Version ${value}`)}
                    options={["", ...versions.map((item) => String(item.number))]}
                    searchLabel="Search versions"
                    // The visible Version word already contributes to the trigger's accessible name.
                    triggerAriaLabel=""
                    triggerClassName={`min-h-11 min-w-0 max-w-56 rounded-control border px-2 py-2 text-left font-normal ${inputClasses(true)}`}
                    value={shown}
                  >
                    Version {shown === "" ? "Current" : (versionLabels.get(shown) ?? `Version ${shown}`)}
                  </MultiSelect>
                ) : null}
                {toolbar === undefined || !correctionIsOffered(artifact) || correction.open ? null : (
                  <Button
                    onPress={correction.onPress}
                    ref={correction.buttonRef}
                    refused={correction.refusal ?? false}
                    title={tooltips ? (correction.refusal ?? undefined) : undefined}
                  >
                    Correct title
                  </Button>
                )}
                {toolbar === undefined || !removalIsOffered(artifact) ? null : (
                  <Button
                    held={removal.pending}
                    onPress={removal.onPress}
                    refused={removal.refusal ?? false}
                    title={tooltips ? (removal.refusal ?? undefined) : undefined}
                  >
                    {removal.pending ? "Removing…" : "Remove"}
                  </Button>
                )}
                {toolbar === undefined ? null : (
                  <Button
                    disabled={isClosed}
                    held={toolbar.isNamingVersion}
                    onPress={toolbar.requestNamedVersion}
                  >
                    Name version
                  </Button>
                )}
                {toolbar === undefined || version === undefined ? null : (
                  <Button onPress={() => onShowDiffChange?.(!showDiff)}>
                    {showDiff ? "Show version" : "Diff vs current"}
                  </Button>
                )}
              </RowFragment>
            ) : null}
            {toolbar === undefined ? null : (
              <RowFragment id="connection" place="status">
                <ConnectionDot connection={toolbar.connection} pending={toolbar.pending} />
              </RowFragment>
            )}
          </RowGrid>
        </Row>
        {approval === null ? null : <ApprovalFeedback controller={approval} />}
        {toolbar === undefined || !correctionIsOffered(artifact) ? null : <CorrectionForm correction={correction} />}
        {toolbar === undefined || !removalIsOffered(artifact) ? null : <RemovalNotice removal={removal} />}
      </header>
      {children}
    </section>
  );
});

export function ArtifactBlobView({
  artifact,
  version,
}: {
  artifact: Artifact;
  version: number | undefined;
}): ReactNode {
  const latest = versionsNewestFirst(artifact.versions)[0];
  const selected =
    version === undefined
      ? latest
      : (artifact.versions ?? []).find((item) => item.number === version);

  if (selected === undefined) {
    return version === undefined ? (
      <p className={`type-body ${textMutedOnCanvas}`}>No versions have been uploaded.</p>
    ) : (
      <p className={`type-body ${dangerText}`}>
        Version {version} is not available for this artifact.
      </p>
    );
  }

  return (
    <section aria-label={`${artifact.name} version ${selected.number}`} className="space-y-3">
      {artifact.kind === "image" ? (
        <img
          alt={`${artifact.name} version ${selected.number}`}
          className={`h-auto w-full rounded-card border ${borderDefault}`}
          src={artifactVersionUrl(artifact.id, selected.number)}
        />
      ) : null}
      <dl className="grid grid-cols-2 gap-3 type-body">
        <div>
          <dt className={textMutedOnCanvas}>Version</dt>
          <dd className={`font-medium ${textPrimaryOnCanvas}`}>{selected.number}</dd>
        </div>
        <div>
          <dt className={textMutedOnCanvas}>Size</dt>
          <dd className={`font-medium ${textPrimaryOnCanvas}`}>
            {formatArtifactBytes(selected.size)}
          </dd>
        </div>
      </dl>
      <p className={`type-body ${textMutedOnCanvas}`}>
        Uploaded <Timestamp at={selected.created_at} ownStop />
      </p>
      <a
        className={`inline-flex min-h-11 items-center font-medium underline ${linkText} ${linkHoverText}`}
        download=""
        href={artifactVersionUrl(artifact.id, selected.number, { download: true })}
      >
        Download version {selected.number}
      </a>
    </section>
  );
}
