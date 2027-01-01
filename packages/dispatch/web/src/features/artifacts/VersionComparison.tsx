import { type ReactNode, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ComparedVersions } from "./ArtifactDetails";
import { VersionMenu } from "./VersionMenu";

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
  version,
  versions,
}: {
  readonly artifact: Artifact;
  readonly version: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const hasCurrent = artifact.kind === "doc";
  const newest = versions[0]?.number;
  const shownOlder = versions.find(({ number }) => number === version && number !== newest);
  const [from, setFrom] = useState<number | undefined>((shownOlder ?? versions[1])?.number);
  const [to, setTo] = useState<number | undefined>(hasCurrent ? undefined : newest);

  return (
    <section aria-label={`Compare versions of ${artifact.name}`} className="space-y-4">
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <ComparedVersion
          hasCurrent={false}
          label="From"
          name={artifact.name}
          onPick={setFrom}
          value={from}
          versions={versions}
        />
        <ComparedVersion
          hasCurrent={hasCurrent}
          label="To"
          name={artifact.name}
          onPick={setTo}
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
