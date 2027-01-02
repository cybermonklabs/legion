import type { Artifact } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { PageRead } from "../../api/page-error";
import { ArtifactBlobView, ArtifactHeader } from "../artifacts/ArtifactHeader";
import { FilePageReads } from "../artifacts/FileView";
import { type Comparison, VersionComparison } from "../artifacts/VersionComparison";
import type { DocumentToolbar } from "../doc/ProofDocument";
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
  read,
  reads,
  toolbar,
  version,
  what,
}: FileProps & {
  readonly children: ReactNode;
  readonly read: QueryKey;
  readonly reads: readonly PageRead[];
  readonly toolbar?: DocumentToolbar | undefined;
  readonly what: string;
}): ReactNode {
  return (
    <section className="space-y-6">
      <FilePageReads reads={reads} what={what}>
        <ArtifactHeader
          artifact={artifact}
          comparison={comparison}
          highlight={false}
          read={read}
          showVersionPicker
          toolbar={toolbar}
          version={version}
        >
          {children}
        </ArtifactHeader>
        <ReferencedBy reference={buildDispatchReference(documentRoute(artifact))} />
      </FilePageReads>
    </section>
  );
}
