import { Button, COMPACT_SECONDARY } from "@legion/design/ui";
import type { QueryKey } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { currentTextKey, versionsNewestFirst } from "../../api/artifact-version";
import type { Artifact, Version } from "../../api/types";
import type { BarActionProps } from "../../components/BarAction";
import { CopyButton } from "../../components/CopyButton";
import { CONTROL, controlIn } from "../../components/control-names";
import { heldPress, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { MoreMenu } from "../../components/MoreMenu";
import { MultiSelect } from "../../components/MultiSelect";
import { useAddressNavigate } from "../../lib/page-address";
import { highlightRing, textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  card,
  dangerText,
  linkHoverText,
  linkText,
  pressClearance,
  textMutedOnSurface,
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
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import {
  CLOSED_ISSUE_DELETE_REFUSAL,
  CLOSED_ISSUE_NAME_VERSION_REFUSAL,
  CLOSED_ISSUE_RENAME_REFUSAL,
  CorrectTitle,
  correctionIsOffered,
  RemoveDocument,
  removalIsOffered,
} from "./DocumentWayBack";
import { FileView } from "./FileView";
import { formatArtifactBytes } from "./file-words";
import { useVersionPages } from "./useVersionPages";
import type { Comparison } from "./VersionComparison";
import { VersionMenu, versionLabel } from "./VersionMenu";
import { artifactVersionUrl } from "./version-address";

function versionShown(
  versions: readonly Version[],
  version: number | undefined
): Version | undefined {
  return version === undefined ? versions[0] : versions.find(({ number }) => number === version);
}

function download(href: string): void {
  const link = document.createElement("a");
  link.href = href;
  link.download = "";
  link.click();
}

function VersionFacts({
  artifact,
  version,
}: {
  readonly artifact: Artifact;
  readonly version: Version;
}): ReactNode {
  const { created_at: savedAt, number, sha256, size } = version;
  const fileHash = artifact.kind === "doc" ? undefined : sha256;
  return (
    <p
      className={`${fileHash === undefined ? "mt-2 md:mt-1" : "mt-4 md:mt-2"} flex min-w-0 flex-wrap items-center gap-x-1 text-sm ${textMutedOnSurface}`}
    >
      {size === undefined ? null : <span>{formatArtifactBytes(size)} · </span>}
      <span>
        Version {number} {artifact.kind === "doc" ? "saved" : "uploaded"} <Timestamp at={savedAt} />
        {fileHash === undefined ? null : " · "}
      </span>
      {fileHash === undefined ? null : (
        <span className="flex items-center" title={fileHash}>
          SHA-256 {fileHash.slice(0, 8)}…
          <CopyButton
            // biome-ignore lint/plugin/literal-style: the copy button's press area may not make this line taller
            className="-my-2 md:-my-1"
            label="Copy the whole SHA-256"
            value={fileHash}
            what="SHA-256"
          />
        </span>
      )}
    </p>
  );
}

// The quiet link at the top of the header that leads back to where the document lies.
const WAY_BACK = `inline-flex min-h-11 items-center text-sm font-semibold ${linkText} ${linkHoverText}`;

export function ArtifactHeader({
  artifact,
  artifactsList,
  children,
  comparison,
  highlight,
  nameTiming,
  isClosed = false,
  onShowDiffChange,
  read,
  showDiff = false,
  showVersionPicker,
  toolbar,
  version,
}: {
  artifact: Artifact;
  /** The address of the issue's list of artifacts, when the document is open in the issue's
   *  Artifacts tab: the header then leads back to that list, as a project's document leads
   *  back to the project. */
  artifactsList?: string;
  children: ReactNode;
  comparison?: Comparison;
  highlight: boolean;
  nameTiming?: string | undefined;
  isClosed?: boolean;
  onShowDiffChange?(next: boolean): void;
  read: QueryKey;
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
  const shownVersion = versionShown(versions, version);
  const downloadUrl =
    shownVersion === undefined
      ? undefined
      : artifactVersionUrl(artifact.id, shownVersion.number, { download: true });
  const agentRoute = documentRoute(artifact);
  const agentSession = agentRoute.kind === "agent-artifact" ? agentRoute.session : undefined;
  const drawn = useRef<string | undefined>(undefined);
  const inMenu = useMediaQuery(PHONE_VIEWPORT_QUERY) && comparison !== undefined && !isClosed;
  const [correction, setCorrection] = useState<{
    readonly artifactId: string;
    readonly title: string;
  }>();
  const titleDraft = correction?.artifactId === artifact.id ? correction.title : undefined;
  const correctTitleTo = (title: string | undefined) =>
    setCorrection((latest) =>
      title !== undefined
        ? { artifactId: artifact.id, title }
        : latest?.artifactId === artifact.id
          ? undefined
          : latest
    );
  const controls = useRef<HTMLDivElement>(null);

  useEffect(() => {
    drawn.current = artifact.id;
    return () => {
      drawn.current = undefined;
      setCorrection(undefined);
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

  const diffToggle =
    comparison !== undefined || version === undefined ? null : (
      <Button onClick={() => onShowDiffChange?.(!showDiff)} variant="secondary-compact">
        {showDiff ? "Show version" : "Diff vs current"}
      </Button>
    );

  const openVersion = (picked: number | undefined) => {
    if (picked === version) {
      if (comparison?.pair !== undefined) comparison.toggle();
      return;
    }
    navigate(
      agentSession === undefined && artifact.issue_key !== null
        ? buildIssuePath({
            key: artifact.issue_key,
            kind: "artifact",
            slug: artifact.slug,
            version: picked,
          })
        : buildReferencePath(documentRoute(artifact, picked)),
      { replace: false }
    );
  };

  const versionPicker = showVersionPicker ? (
    <div
      className={`flex min-h-11 min-w-0 items-center gap-2 text-sm font-medium ${textSecondaryOnSurface}`}
    >
      <span aria-hidden="true">Version</span>
      {comparison === undefined ? (
        <div className="flex min-w-0 max-w-56">
          <MultiSelect
            afterOptions={afterOptions}
            emptyMessage="No version matches that."
            label="Version"
            mode="single"
            onOpenChange={setVersionsOpen}
            onPick={(value) => openVersion(value === "" ? undefined : Number(value))}
            onScrollEnd={onScrollEnd}
            open={versionsOpen}
            optionDetail={(value) =>
              toolbar?.approvedVersion !== undefined && value === String(toolbar.approvedVersion)
                ? "Approved"
                : undefined
            }
            optionLabel={(value) =>
              value === "" ? "Current" : (versionLabels.get(value) ?? `Version ${value}`)
            }
            options={["", ...versions.map((item) => String(item.number))]}
            searchLabel="Search versions"
            value={shown}
          />
        </div>
      ) : (
        <div className="flex min-w-0 max-w-48">
          <VersionMenu
            approvedVersion={toolbar?.approvedVersion}
            hasCurrent
            label="Version"
            onOpenChange={setVersionsOpen}
            onPick={openVersion}
            open={versionsOpen}
            value={version}
            versions={versions}
          />
        </div>
      )}
    </div>
  ) : null;

  const connectionDot =
    toolbar === undefined ? null : (
      <ConnectionDot
        artifactId={artifact.id}
        connection={toolbar.connection}
        pending={toolbar.pending}
      />
    );

  const correctTitle =
    toolbar === undefined || !correctionIsOffered(artifact) ? null : (
      <CorrectTitle
        artifact={artifact}
        draft={titleDraft}
        key={`correction:${artifact.id}`}
        menuOpener={
          inMenu
            ? () =>
                controls.current === null ? null : controlIn(controls.current, CONTROL.moreMenu)
            : undefined
        }
        onDraftChange={correctTitleTo}
        refusal={isClosed ? CLOSED_ISSUE_RENAME_REFUSAL : null}
      />
    );

  const removeDocument =
    toolbar === undefined || !removalIsOffered(artifact) ? null : (
      <RemoveDocument
        artifact={artifact}
        key={artifact.id}
        onRemoved={(removed) => {
          if (drawn.current === removed.id) {
            navigate(buildReferencePath(documentRoute(removed)), { replace: false });
          }
        }}
        refusal={isClosed ? CLOSED_ISSUE_DELETE_REFUSAL : null}
      />
    );

  const besideCurrent =
    comparison === undefined
      ? showDiff && version !== undefined
      : artifact.kind === "doc" &&
        comparison.pair !== undefined &&
        comparison.pair.to === undefined;
  const comparisonAction =
    comparison === undefined || versions.length < 2
      ? undefined
      : {
          label: comparison.pair === undefined ? "Compare" : "Close comparison",
          onPress: comparison.toggle,
        };
  const menuActions: BarActionProps[] = [
    ...(downloadUrl === undefined
      ? []
      : [{ label: "Download", onPress: () => download(downloadUrl) }]),
    ...(comparisonAction === undefined ? [] : [comparisonAction]),
    ...(correctTitle === null || titleDraft !== undefined
      ? []
      : [{ label: "Correct title", onPress: () => correctTitleTo(artifact.name) }]),
    ...(toolbar === undefined
      ? []
      : [
          {
            label: toolbar.isNamingVersion ? "Naming…" : "Name version",
            onPress: () => toolbar.requestNamedVersion(),
          },
        ]),
  ];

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
              className={WAY_BACK}
            >
              Project {artifact.project}
            </Link>
          ) : artifactsList === undefined ? null : (
            <Link className={WAY_BACK} to={artifactsList}>
              All artifacts
            </Link>
          )}
          {}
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
          {comparison === undefined || shownVersion === undefined ? null : (
            <VersionFacts artifact={artifact} version={shownVersion} />
          )}
          {artifact.approval === undefined ? null : (
            <div className="mt-1 any-pointer-coarse:mt-2 xl:any-pointer-coarse:mt-4">
              {}
              <ApprovalChip
                alsoReads={besideCurrent ? [currentTextKey(artifact.id)] : undefined}
                artifact={artifact}
                key={artifact.id}
                pageVersion={comparison?.toVersion ?? version}
                read={read}
                variant="header"
              />
            </div>
          )}
        </div>
        {showVersionPicker || toolbar !== undefined ? (
          <div
            className={`flex min-w-0 flex-wrap items-center gap-3 ${inMenu ? "w-full" : ""}`}
            ref={controls}
          >
            {inMenu ? (
              <div className="flex w-full min-w-0 items-center gap-3">
                {versionPicker}
                {menuActions.length === 0 ? null : <MoreMenu actions={menuActions} />}
                {connectionDot}
              </div>
            ) : (
              versionPicker
            )}
            {inMenu || comparison === undefined ? null : (
              <div className={`flex flex-wrap items-center gap-3 ${pressClearance}`}>
                {downloadUrl === undefined ? null : (
                  <a
                    className={COMPACT_SECONDARY}
                    download=""
                    href={downloadUrl}
                    title={`Download version ${shownVersion?.number}`}
                  >
                    Download
                  </a>
                )}
                {comparisonAction === undefined ? null : (
                  <Button onClick={comparisonAction.onPress} variant="secondary-compact">
                    {comparisonAction.label}
                  </Button>
                )}
              </div>
            )}
            {toolbar === undefined ? null : (
              <div
                className={
                  inMenu ? "contents" : `flex flex-wrap items-center gap-3 ${pressClearance}`
                }
              >
                {correctTitle}
                {removeDocument}
                {inMenu || diffToggle === null ? null : nameVersion}
                {inMenu ? null : (
                  <div className="flex items-center gap-3">
                    {diffToggle ?? nameVersion}
                    {connectionDot}
                  </div>
                )}
              </div>
            )}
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
  factsInHeader = false,
  version,
}: {
  artifact: Artifact;
  elementTiming?: string;
  factsInHeader?: boolean;
  version: number | undefined;
}): ReactNode {
  const timing = { elementtiming: elementTiming };
  const selected = versionShown(versionsNewestFirst(artifact.versions), version);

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
      {factsInHeader ? null : (
        <>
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
        </>
      )}
    </section>
  );
}
