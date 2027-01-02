import type { Artifact, Version } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { comparedTexts, useVersionText } from "../../api/artifact-version";
import { type PageRead, usePageRead } from "../../api/page-error";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import {
  borderDefault,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ChangeView } from "../doc/ChangeView";
import { liveTextQueryOptions } from "../doc/live-text";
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

interface ComparedTexts {
  readonly reads: readonly PageRead[];
  readonly texts:
    | { after: string; before: string; version: number | null | undefined }
    | "failed"
    | "loading";
}

export function useComparedTexts(
  artifactId: string,
  before: number | undefined,
  after: ComparedVersion,
  enabled: boolean
): ComparedTexts {
  const ofCurrent = after === "current";
  const beforeRead = useVersionText(artifactId, before, { enabled });
  const afterRead = useVersionText(artifactId, ofCurrent ? undefined : after, { enabled });
  const currentText = useQuery({
    ...liveTextQueryOptions(artifactId),
    enabled: enabled && ofCurrent,
    staleTime: 0,
  });
  const currentRead = usePageRead(liveTextQueryOptions(artifactId).queryKey, currentText);
  const compared = comparedTexts(
    beforeRead,
    ofCurrent ? { data: currentText.data, replaced: currentRead.replaced } : afterRead
  );
  return {
    reads: [beforeRead, ofCurrent ? currentRead : afterRead],
    texts:
      typeof compared === "string"
        ? compared
        : { ...compared, version: ofCurrent ? currentText.data?.version : after },
  };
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
  const { reads, texts } = useComparedTexts(artifact.id, before, after, isDoc);

  if (!isDoc) {
    const beforeFile = versions.find(({ number }) => number === before);
    const afterFile = versions.find(({ number }) => number === after);
    return beforeFile !== undefined && afterFile !== undefined ? (
      <BlobVersionComparison after={afterFile} before={beforeFile} />
    ) : (
      <p className={`text-sm ${textMutedOnSurface}`}>Select two versions to compare.</p>
    );
  }
  if (texts === "failed") {
    return <PageError message="Could not load versions to compare." reads={reads} />;
  }
  return texts === "loading" ? (
    <p className={`text-sm ${textMutedOnSurface}`}>Loading versions to compare…</p>
  ) : (
    <>
      <RefreshFailed reads={reads} what="this comparison" />
      <ChangeView after={texts.after} before={texts.before} />
    </>
  );
}
