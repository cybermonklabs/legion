import type { Artifact } from "@legion/contracts";
import type { ReactNode } from "react";
import { ArtifactBlobView, ArtifactHeader } from "../artifacts/ArtifactHeader";
import { type Comparison, VersionComparison } from "../artifacts/VersionComparison";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { PlannedDocument } from "../refs/Planned";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference, documentRoute } from "../refs/routes";

interface FileProps {
  readonly artifact: Artifact;
  readonly comparison: Comparison;
  readonly version: number | undefined;
}

export function FileContent({
  artifact,
  children,
  comparison: { pair, pick, versions },
  version,
}: FileProps & { readonly children?: ReactNode }): ReactNode {
  const comparing = pair !== undefined;
  return (
    <>
      {comparing ? (
        <VersionComparison artifact={artifact} pair={pair} pick={pick} versions={versions} />
      ) : null}
      {children !== undefined ? (
        <div hidden={comparing}>{children}</div>
      ) : comparing ? null : (
        <ArtifactBlobView artifact={artifact} factsInHeader version={version} />
      )}
    </>
  );
}

export function FilePage({
  artifact,
  children,
  comparison,
  plannedArtifact,
  toolbar,
  version,
}: FileProps & {
  readonly children: ReactNode;
  readonly plannedArtifact?: string;
  readonly toolbar?: DocumentToolbar | undefined;
}): ReactNode {
  return (
    <section className="space-y-6">
      {plannedArtifact === undefined ? null : <PlannedDocument artifact={plannedArtifact} />}
      <ArtifactHeader
        artifact={artifact}
        comparison={comparison}
        highlight={false}
        showVersionPicker
        toolbar={toolbar}
        version={version}
      >
        {children}
      </ArtifactHeader>
      <ReferencedBy reference={buildDispatchReference(documentRoute(artifact))} />
    </section>
  );
}
