import type { FetchStatus, QueryKey } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { QueryError, retryOver } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildIssuePath, type DispatchRoute } from "../refs/page-routes";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactsTab } from "./ArtifactsTab";
import { DeletedDocumentRoute } from "./DeletedDocument";

export function ArtifactRoutePanel({
  active,
  artifact,
  artifactFailure,
  artifactPending,
  artifactReadKey,
  artifactRoute,
  children,
  documentHasWords,
  isClosed,
  isPrimaryArtifactRoute,
  mounted,
  onShowDiffChange,
  route,
  showDiff,
  toolbar,
}: {
  active: boolean;
  artifact: Artifact | undefined;
  artifactFailure: { error: unknown; fetchStatus: FetchStatus; refetch: () => unknown } | undefined;
  artifactPending: boolean;
  artifactReadKey: QueryKey;
  artifactRoute: Extract<DispatchRoute, { kind: "artifact" }> | undefined;
  children: ReactNode;
  documentHasWords?: boolean;
  isClosed: boolean;
  isPrimaryArtifactRoute: boolean;
  mounted: boolean;
  onShowDiffChange(next: boolean): void;
  route: DispatchRoute;
  showDiff: boolean;
  toolbar: DocumentToolbar | undefined;
}): ReactNode {
  return (
    <div
      aria-hidden={!active}
      aria-labelledby="issue-artifacts-tab"
      hidden={!active}
      id="issue-artifacts-panel"
      role="tabpanel"
    >
      {mounted ? (
        route.kind === "artifacts" ? (
          <ArtifactsTab isClosed={isClosed} />
        ) : artifactRoute !== undefined && !isPrimaryArtifactRoute ? (
          artifactPending ? (
            <p className={textMutedOnCanvas} role="status">
              Loading artifact…
            </p>
          ) : artifactFailure !== undefined ? (
            <div {...{ elementtiming: "issue-panel-empty" }}>
              <QueryError
                error={artifactFailure.error}
                message="Could not load this artifact."
                onRetry={() => void artifactFailure.refetch()}
                {...retryOver([artifactFailure])}
              />
            </div>
          ) : artifact === undefined ? (
            <DeletedDocumentRoute
              missing={
                <section className="space-y-3">
                  <p className={dangerText} {...{ elementtiming: "issue-panel-empty" }}>
                    No artifact {artifactRoute.slug} on {artifactRoute.key}.
                  </p>
                  <Link
                    className={`font-medium underline ${linkText} ${linkHoverText}`}
                    to={buildIssuePath({ key: artifactRoute.key, kind: "artifacts" })}
                  >
                    View artifacts
                  </Link>
                  <KeptEditsNotFound
                    owner={{ issue: artifactRoute.key }}
                    slug={artifactRoute.slug}
                  />
                </section>
              }
              owner={{ issue: artifactRoute.key }}
              slug={artifactRoute.slug}
            />
          ) : (
            <div className="space-y-4">
              <ArtifactHeader
                artifact={artifact}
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
            </div>
          )
        ) : null
      ) : null}
    </div>
  );
}
