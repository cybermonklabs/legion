import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { comparedTexts } from "../../api/artifact-version";
import type { Artifact, Version } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import {
  borderDefault,
  dangerText,
  inputClasses,
  linkText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ChangeView } from "../doc/ChangeView";
import { liveTextQueryOptions, versionRead } from "../doc/live-text";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { versionsNewestFirst } from "./ArtifactHeader";
import { formatArtifactBytes } from "./file-words";
import { versionLabel } from "./VersionMenu";
import { artifactVersionUrl } from "./version-address";

function BlobVersionComparison({ after, before }: { after: Version; before: Version }): ReactNode {
  const identical = before.size === after.size && before.sha256 === after.sha256;

  return (
    <section aria-label="Blob version comparison" className="space-y-2">
      <div className="grid grid-cols-2 gap-2">
        <div className={`rounded-lg p-3 ${borderDefault} ${surfaceMutedBg}`}>
          <p className={`text-xs font-medium ${textMutedOnSurfaceMuted}`}>
            From · Version {before.number}
          </p>
          <p className={`mt-1 text-sm ${textSecondaryOnSurface}`}>
            {formatArtifactBytes(before.size)}
          </p>
          <p className={`mt-1 break-all text-xs ${textMutedOnSurfaceMuted}`}>
            SHA-256 {before.sha256}
          </p>
        </div>
        <div className={`rounded-lg p-3 ${borderDefault} ${surfaceMutedBg}`}>
          <p className={`text-xs font-medium ${textMutedOnSurfaceMuted}`}>
            To · Version {after.number}
          </p>
          <p className={`mt-1 text-sm ${textSecondaryOnSurface}`}>
            {formatArtifactBytes(after.size)}
          </p>
          <p className={`mt-1 break-all text-xs ${textMutedOnSurfaceMuted}`}>
            SHA-256 {after.sha256}
          </p>
        </div>
      </div>
      {identical ? <p className={`text-sm ${textMutedOnSurface}`}>Identical blobs.</p> : null}
    </section>
  );
}

export function ComparedVersions({
  after,
  artifact,
  before,
  versions,
}: {
  readonly after: number | "current" | undefined;
  readonly artifact: Artifact;
  readonly before: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const isDoc = artifact.kind === "doc";
  const beforeRead = useQuery(versionRead(artifact.id, before, isDoc));
  const afterRead = useQuery(
    versionRead(artifact.id, after === "current" ? undefined : after, isDoc)
  );
  const currentText = useQuery({
    ...liveTextQueryOptions(artifact.id),
    enabled: isDoc && after === "current",
    staleTime: 0,
  });

  if (!isDoc) {
    const beforeFile = versions.find(({ number }) => number === before);
    const afterFile = versions.find(({ number }) => number === after);
    return beforeFile !== undefined && afterFile !== undefined ? (
      <BlobVersionComparison after={afterFile} before={beforeFile} />
    ) : (
      <p className={`text-sm ${textMutedOnSurface}`}>Select two versions to compare.</p>
    );
  }
  const compared = comparedTexts(beforeRead, after === "current" ? currentText : afterRead);
  return compared === "failed" ? (
    <p className={`text-sm ${dangerText}`}>Could not load versions to compare.</p>
  ) : compared === "loading" ? (
    <p className={`text-sm ${textMutedOnSurface}`}>Loading versions to compare…</p>
  ) : (
    <ChangeView after={compared.after} before={compared.before} />
  );
}

function CompareVersionSelect({
  ariaLabel,
  label,
  onChange,
  value,
  versions,
}: {
  ariaLabel: string;
  label: string;
  onChange: (version: number) => void;
  value: number | undefined;
  versions: readonly Version[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const labels = new Map(
    versions.map((version) => [String(version.number), versionLabel(version)])
  );
  return (
    <div className={`text-xs font-medium ${textSecondaryOnSurface}`}>
      <span aria-hidden="true">{label}</span>
      <MultiSelect
        emptyMessage="No version matches that."
        label={ariaLabel}
        mode="single"
        onOpenChange={setOpen}
        onPick={(number) => onChange(Number(number))}
        open={open}
        optionLabel={(number) => labels.get(number) ?? `Version ${number}`}
        options={versions.map((version) => String(version.number))}
        searchLabel="Search versions"
        triggerClassName={`mt-1 block min-h-11 w-full rounded-md border px-2 py-2 text-left text-sm ${inputClasses(true)}`}
        value={value === undefined ? undefined : String(value)}
      />
    </div>
  );
}

export function ArtifactDetails({ artifact }: { artifact: Artifact }): ReactNode {
  const [showAllVersions, setShowAllVersions] = useState(false);
  const [compareOpen, setCompareOpen] = useState(false);
  const versions = versionsNewestFirst(artifact.versions);
  const namedVersions = versions.filter((version) => version.named);
  const displayedVersions = showAllVersions ? versions : namedVersions;
  const beforeDefault = versions[1]?.number;
  const afterDefault = versions[0]?.number;
  const [before, setBefore] = useState<number | undefined>();
  const [after, setAfter] = useState<number | undefined>();
  const beforeVersion = before ?? beforeDefault;
  const afterVersion = after ?? afterDefault;

  return (
    <div className="space-y-4">
      <section aria-label={`Versions for ${artifact.name}`} className="space-y-2">
        <div className="flex items-center justify-between gap-3 xl:any-pointer-coarse:min-h-11">
          <h3 className={`text-sm font-semibold ${textSecondaryOnSurface}`}>Versions</h3>
          {versions.length > namedVersions.length ? (
            <Button onClick={() => setShowAllVersions((current) => !current)} variant="link">
              {showAllVersions ? "Show named versions" : "Show all versions"}
            </Button>
          ) : null}
        </div>
        {displayedVersions.length === 0 ? (
          <p className={`text-sm ${textMutedOnSurface}`}>No named versions yet.</p>
        ) : (
          <ul className="space-y-1">
            {displayedVersions.map((version) => (
              <li
                className="flex flex-wrap items-center justify-between gap-2 text-sm"
                key={version.number}
              >
                <span className={textSecondaryOnSurface}>{versionLabel(version)}</span>
                <a
                  className={`inline-flex min-h-11 items-center font-medium ${linkText}`}
                  download=""
                  href={artifactVersionUrl(artifact.id, version.number, { download: true })}
                >
                  Download version {version.number}
                </a>
                <span className={`w-full break-all text-xs ${textMutedOnSurface}`}>
                  <Timestamp at={version.created_at} />
                  {version.size === undefined ? null : ` · ${formatArtifactBytes(version.size)}`}
                  {artifact.kind === "doc" ? null : ` · SHA-256 ${version.sha256 ?? "unavailable"}`}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>

      {versions.length >= 2 ? (
        <section aria-label={`Compare versions for ${artifact.name}`} className="space-y-2">
          <div className="flex items-center justify-between gap-3">
            <h3 className={`text-sm font-semibold ${textSecondaryOnSurface}`}>Compare versions</h3>
            <Button
              aria-expanded={compareOpen}
              onClick={() => setCompareOpen((current) => !current)}
              variant="link"
            >
              {compareOpen ? "Hide comparison" : "Show comparison"}
            </Button>
          </div>
          {compareOpen ? (
            <>
              <div className="grid grid-cols-2 gap-2">
                <CompareVersionSelect
                  ariaLabel={`Compare ${artifact.name} from`}
                  label="From"
                  onChange={setBefore}
                  value={beforeVersion}
                  versions={versions}
                />
                <CompareVersionSelect
                  ariaLabel={`Compare ${artifact.name} to`}
                  label="To"
                  onChange={setAfter}
                  value={afterVersion}
                  versions={versions}
                />
              </div>
              <ComparedVersions
                after={afterVersion}
                artifact={artifact}
                before={beforeVersion}
                versions={versions}
              />
            </>
          ) : null}
        </section>
      ) : null}

      <ReferencedBy reference={buildDispatchReference(documentRoute(artifact))} />
    </div>
  );
}
