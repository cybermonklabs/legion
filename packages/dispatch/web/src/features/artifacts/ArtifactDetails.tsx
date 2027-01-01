import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { comparedTexts } from "../../api/artifact-version";
import { api } from "../../api/client";
import { artifactVersionsQuery } from "../../api/queries";
import type { ShownArtifact, Version } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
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
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { versionLabel, versionsNewestFirst } from "./ArtifactHeader";
import { formatArtifactBytes } from "./file-words";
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

export function ArtifactDetails({ artifact }: { artifact: ShownArtifact }): ReactNode {
  const [showAllVersions, setShowAllVersions] = useState(false);
  const [compareOpen, setCompareOpen] = useState(false);
  const history = useQuery(artifactVersionsQuery(artifact.id));
  const versions = versionsNewestFirst(history.data);
  const namedVersions = versions.filter((version) => version.named);
  const displayedVersions = showAllVersions ? versions : namedVersions;
  const beforeDefault = versions[1]?.number;
  const afterDefault = versions[0]?.number;
  const [before, setBefore] = useState<number | undefined>();
  const [after, setAfter] = useState<number | undefined>();
  const beforeVersion = before ?? beforeDefault;
  const afterVersion = after ?? afterDefault;
  const beforeContent = useQuery({
    enabled: compareOpen && artifact.kind === "doc" && beforeVersion !== undefined,
    queryKey: ["artifact", artifact.id, "version", beforeVersion],
    queryFn: () => api.getArtifactVersion(artifact.id, beforeVersion ?? 0),
  });
  const afterContent = useQuery({
    enabled: compareOpen && artifact.kind === "doc" && afterVersion !== undefined,
    queryKey: ["artifact", artifact.id, "version", afterVersion],
    queryFn: () => api.getArtifactVersion(artifact.id, afterVersion ?? 0),
  });
  const beforeBlob = versions.find((version) => version.number === beforeVersion);
  const afterBlob = versions.find((version) => version.number === afterVersion);
  const compared = comparedTexts(beforeContent, afterContent);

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
        {history.isPending ? (
          <p className={`text-sm ${textMutedOnSurface}`} role="status">
            Loading versions…
          </p>
        ) : history.data === undefined ? (
          <QueryError
            error={history.error}
            message="Could not load the versions."
            onRetry={() => void history.refetch()}
            retrying={history.isFetching}
          />
        ) : displayedVersions.length === 0 ? (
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
              {artifact.kind === "doc" ? (
                compared === "failed" ? (
                  <p className={`text-sm ${dangerText}`}>Could not load versions to compare.</p>
                ) : compared === "loading" ? (
                  <p className={`text-sm ${textMutedOnSurface}`}>Loading versions to compare…</p>
                ) : (
                  <ChangeView after={compared.after} before={compared.before} />
                )
              ) : beforeBlob !== undefined && afterBlob !== undefined ? (
                <BlobVersionComparison after={afterBlob} before={beforeBlob} />
              ) : (
                <p className={`text-sm ${textMutedOnSurface}`}>Select two versions to compare.</p>
              )}
            </>
          ) : null}
        </section>
      ) : null}

      <ReferencedBy reference={buildDispatchReference(documentRoute(artifact))} />
    </div>
  );
}
