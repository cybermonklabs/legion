import type { Artifact, Version } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type ReactNode, useState } from "react";
import { versionsNewestFirst } from "../../api/artifact-version";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import {
  inputClasses,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { ComparedVersions } from "./ComparedVersions";
import { formatArtifactBytes } from "./file-words";
import { versionLabel } from "./VersionMenu";
import { artifactVersionUrl } from "./version-address";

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
