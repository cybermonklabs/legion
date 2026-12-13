import { dangerText, linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Artifact } from "../../api/types";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { buildIssuePath, type DispatchRoute } from "../refs/page-routes";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactsTab } from "./ArtifactsTab";
import { DeletedDocumentRoute } from "./DeletedDocument";

/**
 * The issue's Artifacts panel: the issue's document list, or the page of the one document the
 * route names. A document the issue read does not hold is a deleted one, whose page says who
 * deleted it and when and offers Restore (`DeletedDocumentRoute`), or one the issue never held.
 */
export function ArtifactRoutePanel({
  active,
  artifact,
  artifactRoute,
  children,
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
  artifactRoute: Extract<DispatchRoute, { kind: "artifact" }> | undefined;
  children: ReactNode;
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
          artifact === undefined ? (
            <DeletedDocumentRoute
              missing={
                <section className="space-y-3">
                  <p className={dangerText}>
                    No artifact {artifactRoute.slug} on {artifactRoute.key}.
                  </p>
                  <Link
                    className={`font-medium underline ${linkText} ${linkHoverText}`}
                    to={buildIssuePath({ key: artifactRoute.key, kind: "artifacts" })}
                  >
                    View artifacts
                  </Link>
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
                onShowDiffChange={onShowDiffChange}
                showDiff={showDiff}
                showVersionPicker
                toolbar={artifact.kind === "doc" ? toolbar : undefined}
                version={artifactRoute.version}
              >
                {artifact.kind === "doc" ? (
                  children
                ) : (
                  <ArtifactBlobView artifact={artifact} version={artifactRoute.version} />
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
