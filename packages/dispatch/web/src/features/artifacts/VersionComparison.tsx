import type { Artifact, Version } from "@legion/contracts";
import { type ReactNode, useState } from "react";
import { versionsNewestFirst } from "../../api/artifact-version";
import { useAddressNavigate, usePageAddress } from "../../lib/page-address";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ComparedVersions, useComparedTexts } from "./ComparedVersions";
import type { OlderVersions } from "./useVersionPages";
import { VersionMenu } from "./VersionMenu";

interface ComparedPair {
  readonly from: number | undefined;
  readonly to: number | undefined;
}

export interface Comparison {
  readonly older: OlderVersions | undefined;
  readonly pair: ComparedPair | undefined;
  readonly pick: (picked: Partial<ComparedPair>) => void;
  readonly toggle: () => void;
  readonly toVersion: number | "failed" | "loading" | undefined;
  readonly versions: readonly Version[];
}

export function useComparison(
  artifact: Artifact | undefined,
  version: number | undefined,
  older?: OlderVersions
): Comparison {
  const { hash, pathname, search } = usePageAddress();
  const navigate = useAddressNavigate();
  const page = `${pathname}${search}`;
  const address = `${page}${hash}`;
  const [held, setHeld] = useState<{ address: string; pair: ComparedPair | undefined }>({
    address,
    pair: undefined,
  });
  if (held.address !== address) setHeld({ address, pair: undefined });
  const { pair } = held;
  const isDoc = artifact?.kind === "doc";
  const shown = useComparedTexts(artifact?.id ?? "", pair?.from, pair?.to ?? "current", false);
  const versions = versionsNewestFirst(artifact?.versions ?? null);
  const newest = versions[0]?.number;
  const shownOlder =
    version !== undefined && newest !== undefined && version < newest ? version : undefined;
  return {
    older,
    pair,
    pick: (picked) => {
      if (pair !== undefined) setHeld({ address, pair: { ...pair, ...picked } });
    },
    toggle: () => {
      if (pair !== undefined) {
        setHeld({ address, pair: undefined });
        return;
      }
      if (hash !== "") navigate(page);
      setHeld({
        address: page,
        pair: {
          from: shownOlder ?? versions[1]?.number,
          to: isDoc ? undefined : newest,
        },
      });
    },
    toVersion:
      pair === undefined || !isDoc
        ? pair?.to
        : typeof shown === "string"
          ? shown
          : (shown.version ?? "loading"),
    versions,
  };
}

function ComparedVersion({
  hasCurrent,
  label,
  name,
  older,
  onPick,
  value,
  versions,
}: {
  readonly hasCurrent: boolean;
  readonly label: "From" | "To";
  readonly name: string;
  readonly older: OlderVersions | undefined;
  readonly onPick: (version: number | undefined) => void;
  readonly value: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <div className={`flex min-w-0 items-center gap-2 text-sm font-medium ${textSecondaryOnCanvas}`}>
      <span aria-hidden="true">{label}</span>
      <div className="flex min-w-0 max-w-72">
        <VersionMenu
          hasCurrent={hasCurrent}
          label={`Compare ${name} ${label.toLowerCase()}`}
          older={older}
          onOpenChange={setOpen}
          onPick={onPick}
          open={open}
          value={value}
          versions={versions}
        />
      </div>
    </div>
  );
}

export function VersionComparison({
  artifact,
  older,
  pair: { from, to },
  pick,
  versions,
}: {
  readonly artifact: Artifact;
  readonly older: OlderVersions | undefined;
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
          older={older}
          onPick={(picked) => pick({ from: picked })}
          value={from}
          versions={versions}
        />
        <ComparedVersion
          hasCurrent={artifact.kind === "doc"}
          label="To"
          name={artifact.name}
          older={older}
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
