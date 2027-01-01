import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { comparedTexts } from "../../api/artifact-version";
import type { Artifact, Version } from "../../api/types";
import { usePageAddress } from "../../lib/page-address";
import {
  borderDefault,
  dangerText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ChangeView } from "../doc/ChangeView";
import { liveTextQueryOptions, versionRead } from "../doc/live-text";
import { versionsNewestFirst } from "./ArtifactHeader";
import { formatArtifactBytes } from "./file-words";
import { VersionMenu } from "./VersionMenu";

interface ComparedPair {
  readonly from: number | undefined;
  readonly to: number | undefined;
}

export interface Comparison {
  readonly pair: ComparedPair | undefined;
  readonly pick: (picked: Partial<ComparedPair>) => void;
  readonly toggle: () => void;
  readonly versions: readonly Version[];
}

export function useComparison(
  artifact: Artifact | undefined,
  version: number | undefined,
  versions: readonly Version[] = versionsNewestFirst(artifact?.versions ?? null)
): Comparison {
  const { pathname, search } = usePageAddress();
  const address = `${pathname}${search}`;
  const [held, setHeld] = useState<{ address: string; pair: ComparedPair | undefined }>({
    address,
    pair: undefined,
  });
  if (held.address !== address) setHeld({ address, pair: undefined });
  const { pair } = held;
  const newest = versions[0]?.number;
  const shownOlder = versions.find(({ number }) => number === version && number !== newest);
  return {
    pair,
    pick: (picked) => {
      if (pair !== undefined) setHeld({ address, pair: { ...pair, ...picked } });
    },
    toggle: () =>
      setHeld({
        address,
        pair:
          pair === undefined
            ? {
                from: (shownOlder ?? versions[1])?.number,
                to: artifact?.kind === "doc" ? undefined : newest,
              }
            : undefined,
      }),
    versions,
  };
}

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

function ComparedVersion({
  hasCurrent,
  label,
  name,
  onPick,
  value,
  versions,
}: {
  readonly hasCurrent: boolean;
  readonly label: "From" | "To";
  readonly name: string;
  readonly onPick: (version: number | undefined) => void;
  readonly value: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <div className={`flex min-w-0 items-center gap-2 text-sm font-medium ${textSecondaryOnCanvas}`}>
      <span aria-hidden="true">{label}</span>
      <VersionMenu
        hasCurrent={hasCurrent}
        label={`Compare ${name} ${label.toLowerCase()}`}
        onOpenChange={setOpen}
        onPick={onPick}
        open={open}
        triggerClassName="max-w-72"
        value={value}
        versions={versions}
      />
    </div>
  );
}

export function VersionComparison({
  artifact,
  pair: { from, to },
  pick,
  versions,
}: {
  readonly artifact: Artifact;
  readonly pair: ComparedPair;
  readonly pick: Comparison["pick"];
  readonly versions: readonly Version[];
}): ReactNode {
  return (
    <section aria-label={`Compare versions of ${artifact.name}`} className="space-y-4">
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <ComparedVersion
          hasCurrent={false}
          label="From"
          name={artifact.name}
          onPick={(picked) => pick({ from: picked })}
          value={from}
          versions={versions}
        />
        <ComparedVersion
          hasCurrent={artifact.kind === "doc"}
          label="To"
          name={artifact.name}
          onPick={(picked) => pick({ to: picked })}
          value={to}
          versions={versions}
        />
      </div>
      <ComparedVersions
        after={to ?? "current"}
        artifact={artifact}
        before={from}
        versions={versions}
      />
    </section>
  );
}
