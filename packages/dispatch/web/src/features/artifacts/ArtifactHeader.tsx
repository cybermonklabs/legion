import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import type { Artifact, Version } from "../../api/types";
import { heldPress, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import { useAddressNavigate } from "../../lib/page-address";
import { highlightRing, textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  card,
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  pressClearance,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { ConnectionDot } from "../doc/ConnectionDot";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import {
  CLOSED_ISSUE_NAME_VERSION_REFUSAL,
  CLOSED_ISSUE_RENAME_REFUSAL,
  CorrectTitle,
  canDeleteDocument,
  correctionIsOffered,
  RemoveDocument,
} from "./DocumentWayBack";
import { FileView } from "./FileView";
import { formatArtifactBytes } from "./file-words";
import { useVersionPages } from "./useVersionPages";
import { artifactVersionUrl } from "./version-address";

export function versionLabel(version: Version): string {
  return `Version ${version.number}${version.summary === null ? "" : ` — ${version.summary}`}`;
}

export function versionsNewestFirst(versions: readonly Version[] | null): Version[] {
  return [...(versions ?? [])].sort((left, right) => right.number - left.number);
}

export function ArtifactHeader({
  artifact,
  children,
  highlight,
  keepDeleteMounted = false,
  nameTiming,
  isClosed = false,
  onDeleteHoldChange,
  onShowDiffChange,
  showDiff = false,
  showVersionPicker,
  toolbar,
  version,
}: {
  artifact: Artifact;
  children: ReactNode;
  highlight: boolean;
  keepDeleteMounted?: boolean;
  nameTiming?: string | undefined;
  isClosed?: boolean;
  onDeleteHoldChange?: (id: string, held: boolean) => void;
  onShowDiffChange?(next: boolean): void;
  showDiff?: boolean;
  showVersionPicker: boolean;
  toolbar?: DocumentToolbar;
  version: number | undefined;
}): ReactNode {
  const [highlighted, setHighlighted] = useState(highlight);
  const navigate = useAddressNavigate();
  const seed = useMemo(
    () => toolbar?.versions ?? versionsNewestFirst(artifact.versions),
    [toolbar?.versions, artifact.versions]
  );
  const [versionsOpen, setVersionsOpen] = useState(false);
  const { afterOptions, onScrollEnd, versions } = useVersionPages(
    artifact.id,
    toolbar?.versionCount,
    seed,
    versionsOpen
  );
  const versionLabels = new Map(versions.map((item) => [String(item.number), versionLabel(item)]));
  const shown = version === undefined ? "" : String(version);
  const agentRoute = documentRoute(artifact);
  const agentSession = agentRoute.kind === "agent-artifact" ? agentRoute.session : undefined;
  const documentDelete = toolbar?.artifactId === artifact.id ? toolbar.documentDelete : undefined;
  const drawn = useRef<string | undefined>(undefined);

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

  const nameVersion =
    toolbar === undefined ? null : (
      <Button
        onClick={heldPress(toolbar.isNamingVersion, toolbar.requestNamedVersion).onClick}
        pending={toolbar.isNamingVersion}
        {...refusedFor(isClosed ? CLOSED_ISSUE_NAME_VERSION_REFUSAL : undefined)}
        variant="secondary-compact"
      >
        {toolbar.isNamingVersion ? "Naming…" : "Name version"}
      </Button>
    );

  return (
    <section className="space-y-4">
      <header
        className={`flex flex-wrap items-center justify-between gap-3 rounded-lg p-3 ${card} ${
          highlighted ? highlightRing : ""
        }`}
        data-highlighted={highlighted ? "" : undefined}
        data-testid="artifact-header"
      >
        <div className="min-w-0">
          {agentSession !== undefined ? (
            <p
              className={`flex min-h-11 min-w-0 flex-wrap items-center gap-x-1 text-sm font-semibold ${textSecondaryOnSurface}`}
            >
              Agent
              <AgentName
                className="min-w-0 break-words"
                sessionId={agentSession}
                storedTitle={undefined}
              />
            </p>
          ) : artifact.issue_key === null ? (
            <Link
              to={buildProjectPath({ kind: "documents", project: artifact.project })}
              className={`inline-flex min-h-11 items-center text-sm font-semibold ${linkText} ${linkHoverText}`}
            >
              Project {artifact.project}
            </Link>
          ) : null}
          <div className="flex min-w-0 items-start gap-1">
            <h2
              className={`min-w-0 break-words text-lg font-semibold ${textPrimaryOnSurface}`}
              {...{ elementtiming: nameTiming }}
              key={nameTiming === undefined ? "unmarked" : "marked"}
            >
              {artifact.name}
            </h2>
            <CopyRefButton
              // biome-ignore lint/plugin/literal-style: header without a reviewed design keeps its spacing (INFRA-8370 R3)
              className="-my-2 md:-my-0.5"
              route={documentRoute(artifact, version)}
            />
          </div>
          {artifact.approval === undefined ? null : (
            <div className="mt-1 any-pointer-coarse:mt-2 xl:any-pointer-coarse:mt-4">
              <ApprovalChip
                artifact={artifact}
                key={artifact.id}
                pageVersion={version}
                variant="header"
              />
            </div>
          )}
        </div>
        {showVersionPicker || toolbar !== undefined || keepDeleteMounted ? (
          <div className="flex min-w-0 flex-wrap items-center gap-3">
            {showVersionPicker ? (
              <div
                className={`flex min-h-11 min-w-0 items-center gap-2 text-sm font-medium ${textSecondaryOnSurface}`}
              >
                <span aria-hidden="true">Version</span>
                <MultiSelect
                  afterOptions={afterOptions}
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
                          ? buildProjectPath({
                              kind: "document",
                              project: artifact.project,
                              slug: artifact.slug,
                              version: picked,
                            })
                          : buildIssuePath({
                              key: artifact.issue_key,
                              kind: "artifact",
                              slug: artifact.slug,
                              version: picked,
                            }),
                      { replace: false }
                    );
                  }}
                  onScrollEnd={onScrollEnd}
                  open={versionsOpen}
                  optionDetail={(value) =>
                    toolbar?.approvedVersion !== undefined &&
                    value === String(toolbar.approvedVersion)
                      ? "Approved"
                      : undefined
                  }
                  optionLabel={(value) =>
                    value === "" ? "Current" : (versionLabels.get(value) ?? `Version ${value}`)
                  }
                  options={["", ...versions.map((item) => String(item.number))]}
                  searchLabel="Search versions"
                  triggerClassName={`min-h-11 min-w-0 max-w-56 rounded-md border px-2 py-2 text-left font-normal ${inputClasses(true)}`}
                  value={shown}
                />
              </div>
            ) : null}
            {toolbar !== undefined || keepDeleteMounted ? (
              <div className={`flex flex-wrap items-center gap-3 ${pressClearance}`}>
                {toolbar !== undefined && !keepDeleteMounted && correctionIsOffered(artifact) ? (
                  <CorrectTitle
                    artifact={artifact}
                    key={`correction:${artifact.id}`}
                    refusal={isClosed ? CLOSED_ISSUE_RENAME_REFUSAL : null}
                  />
                ) : null}
                {!canDeleteDocument(artifact) ? null : (
                  <RemoveDocument
                    artifact={artifact}
                    documentDelete={documentDelete}
                    isClosed={isClosed}
                    key={artifact.id}
                    onDeleteHoldChange={
                      onDeleteHoldChange === undefined
                        ? undefined
                        : (held) => onDeleteHoldChange(artifact.id, held)
                    }
                    onRemoved={(removed) => {
                      if (drawn.current === removed.id) {
                        navigate(buildReferencePath(documentRoute(removed)), { replace: false });
                      }
                    }}
                  />
                )}
                {toolbar === undefined || keepDeleteMounted ? null : (
                  <>
                    {version === undefined ? null : nameVersion}
                    <div className="flex items-center gap-3">
                      {version === undefined ? (
                        nameVersion
                      ) : (
                        <Button
                          onClick={() => onShowDiffChange?.(!showDiff)}
                          variant="secondary-compact"
                        >
                          {showDiff ? "Show version" : "Diff vs current"}
                        </Button>
                      )}
                      <ConnectionDot
                        artifactId={artifact.id}
                        connection={toolbar.connection}
                        pending={toolbar.pending}
                      />
                    </div>
                  </>
                )}
              </div>
            ) : null}
          </div>
        ) : null}
      </header>
      {children}
    </section>
  );
}

export function ArtifactBlobView({
  artifact,
  elementTiming,
  version,
}: {
  artifact: Artifact;
  elementTiming?: string;
  version: number | undefined;
}): ReactNode {
  const timing = { elementtiming: elementTiming };
  const latest = versionsNewestFirst(artifact.versions)[0];
  const selected =
    version === undefined
      ? latest
      : (artifact.versions ?? []).find((item) => item.number === version);

  if (selected === undefined) {
    return version === undefined ? (
      <p className={`text-sm ${textMutedOnCanvas}`} {...timing}>
        No versions have been uploaded.
      </p>
    ) : (
      <p className={`text-sm ${dangerText}`} {...timing}>
        Version {version} is not available for this artifact.
      </p>
    );
  }

  return (
    <section aria-label={`${artifact.name} version ${selected.number}`} className="space-y-3">
      <FileView artifact={artifact} elementTiming={elementTiming} version={selected} />
      <dl className="grid grid-cols-2 gap-3 text-sm">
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
      <p className={`text-sm ${textMutedOnCanvas}`}>
        Uploaded <Timestamp at={selected.created_at} />
      </p>
      <a
        className={`inline-flex min-h-11 items-center font-medium underline ${linkText} ${linkHoverText}`}
        download=""
        href={artifactVersionUrl(artifact.id, selected.number, { download: true })}
        {...(artifact.kind === "image" ? {} : timing)}
      >
        Download version {selected.number}
      </a>
    </section>
  );
}
