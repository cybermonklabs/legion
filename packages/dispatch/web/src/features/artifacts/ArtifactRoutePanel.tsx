import type { Artifact } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { ApiError, isArtifactDeleted } from "../../api/client";
import { useFilePageReads } from "../../api/file-bytes";
import type { PageRead } from "../../api/page-error";
import { KeptPanel } from "../../components/KeptPanel";
import { PageError, useErrorControl } from "../../components/PageError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildIssuePath, type DispatchRoute } from "../refs/page-routes";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactsTab } from "./ArtifactsTab";
import { DeletedDocumentRoute } from "./DeletedDocument";
import { FilePageReads } from "./FileView";

export function ArtifactRoutePanel({
  active,
  artifact,
  artifactRead,
  artifactReadKey,
  artifactRoute,
  children,
  documentHasWords,
  isClosed,
  isPrimaryArtifactRoute,
  listSearch,
  mounted,
  onShowDiffChange,
  route,
  showDiff,
  toolbar,
}: {
  active: boolean;
  artifact: Artifact | undefined;
  artifactRead: PageRead | undefined;
  artifactReadKey: QueryKey;
  artifactRoute: Extract<DispatchRoute, { kind: "artifact" }> | undefined;
  children: ReactNode;
  documentHasWords?: boolean;
  isClosed: boolean;
  isPrimaryArtifactRoute: boolean;
  listSearch: string;
  mounted: boolean;
  onShowDiffChange(next: boolean): void;
  route: DispatchRoute;
  showDiff: boolean;
  toolbar: DocumentToolbar | undefined;
}): ReactNode {
  const wayBack = useErrorControl(artifactRead === undefined ? [] : [artifactRead]);
  const reads = useFilePageReads(artifact, artifactRoute?.version, artifactRead);
  const error = artifactRead?.error;
  const gone = (error instanceof ApiError && error.status === 404) || isArtifactDeleted(error);
  const listOf = (key: string) => `${buildIssuePath({ key, kind: "artifacts" })}${listSearch}`;
  return (
    <KeptPanel aria-labelledby="issue-artifacts-tab" id="issue-artifacts-panel" shown={active}>
      {mounted ? (
        route.kind === "artifacts" ? (
          <ArtifactsTab isClosed={isClosed} />
        ) : artifactRoute !== undefined && !isPrimaryArtifactRoute ? (
          artifactRead?.kind === "loading" ? (
            <p className={textMutedOnCanvas} role="status">
              Loading artifact…
            </p>
          ) : artifactRead?.replaced === true && !gone ? (
            <div {...{ elementtiming: "issue-panel-empty" }}>
              <PageError
                error={error}
                message="Could not load this artifact."
                reads={[artifactRead]}
              />
            </div>
          ) : gone || artifact === undefined ? (
            <DeletedDocumentRoute owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug}>
              <section className="space-y-3">
                <p className={dangerText} {...{ elementtiming: "issue-panel-empty" }}>
                  No artifact {artifactRoute.slug} on {artifactRoute.key}.
                </p>
                <Link
                  className={`font-medium underline ${linkText} ${linkHoverText}`}
                  ref={wayBack}
                  to={listOf(artifactRoute.key)}
                >
                  View artifacts
                </Link>
                <KeptEditsNotFound owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug} />
              </section>
            </DeletedDocumentRoute>
          ) : (
            <div className="space-y-4">
              <FilePageReads reads={reads} what="this artifact">
                <ArtifactHeader
                  artifact={artifact}
                  artifactsList={listOf(artifactRoute.key)}
                  highlight
                  isClosed={isClosed}
                  nameTiming={
                    artifact.kind === "doc" && documentHasWords === false
                      ? "issue-panel-content"
                      : undefined
                  }
                  onShowDiffChange={onShowDiffChange}
                  read={artifactReadKey}
                  showDiff={showDiff}
                  showVersionPicker
                  toolbar={artifact.kind === "doc" ? toolbar : undefined}
                  version={artifactRoute.version}
                >
                  {artifact.kind === "doc" ? (
                    children
                  ) : (
                    <ArtifactBlobView
                      artifact={artifact}
                      elementTiming="issue-panel-content"
                      version={artifactRoute.version}
                    />
                  )}
                </ArtifactHeader>
                <ArtifactDetails artifact={artifact} />
              </FilePageReads>
            </div>
          )
        ) : null
      ) : null}
    </KeptPanel>
  );
}
