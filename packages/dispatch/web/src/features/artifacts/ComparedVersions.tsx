import type { Artifact, Version } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { comparedTexts } from "../../api/artifact-version";
import {
  borderDefault,
  dangerText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ChangeView } from "../doc/ChangeView";
import { liveTextQueryOptions, versionRead } from "../doc/live-text";
import { formatArtifactBytes } from "./file-words";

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

type ComparedVersion = number | "current" | undefined;

export function useComparedTexts(
  artifactId: string,
  before: number | undefined,
  after: ComparedVersion,
  enabled: boolean
): { after: string; before: string; version: number | null | undefined } | "failed" | "loading" {
  const beforeRead = useQuery(versionRead(artifactId, before, enabled));
  const afterRead = useQuery(
    versionRead(artifactId, after === "current" ? undefined : after, enabled)
  );
  const currentText = useQuery({
    ...liveTextQueryOptions(artifactId),
    enabled: enabled && after === "current",
    staleTime: 0,
  });
  const ofCurrent = after === "current";
  const compared = comparedTexts(beforeRead, ofCurrent ? currentText : afterRead);
  return typeof compared === "string"
    ? compared
    : { ...compared, version: ofCurrent ? currentText.data?.version : after };
}

export function ComparedVersions({
  after,
  artifact,
  before,
  versions,
}: {
  readonly after: ComparedVersion;
  readonly artifact: Artifact;
  readonly before: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const isDoc = artifact.kind === "doc";
  const compared = useComparedTexts(artifact.id, before, after, isDoc);

  if (!isDoc) {
    const beforeFile = versions.find(({ number }) => number === before);
    const afterFile = versions.find(({ number }) => number === after);
    return beforeFile !== undefined && afterFile !== undefined ? (
      <BlobVersionComparison after={afterFile} before={beforeFile} />
    ) : (
      <p className={`text-sm ${textMutedOnSurface}`}>Select two versions to compare.</p>
    );
  }
  return compared === "failed" ? (
    <p className={`text-sm ${dangerText}`}>Could not load versions to compare.</p>
  ) : compared === "loading" ? (
    <p className={`text-sm ${textMutedOnSurface}`}>Loading versions to compare…</p>
  ) : (
    <ChangeView after={compared.after} before={compared.before} />
  );
}
