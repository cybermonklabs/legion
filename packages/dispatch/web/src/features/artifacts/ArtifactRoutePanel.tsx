import type { Artifact } from "@legion/contracts";
import { type ReactNode, useEffect } from "react";
import { Link } from "react-router-dom";
import { KeptPanel } from "../../components/KeptPanel";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildIssuePath, type DispatchRoute } from "../refs/page-routes";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactsTab } from "./ArtifactsTab";
import { DeletedDocumentRoute } from "./DeletedDocument";
import { noteShownDocument } from "./fold-store";

export function ArtifactRoutePanel({
  active,
  artifact,
  artifactFailure,
  artifactPending,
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
  artifactFailure:
    | { error: unknown; isFetching: boolean; refetch: () => Promise<unknown> }
    | undefined;
  artifactPending: boolean;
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
  const listOf = (key: string) => `${buildIssuePath({ key, kind: "artifacts" })}${listSearch}`;
  const shownIssue = active && !isPrimaryArtifactRoute ? artifactRoute?.key : undefined;
  const shownDocument = shownIssue === undefined ? undefined : artifact?.id;
  useEffect(() => {
    if (shownIssue !== undefined && shownDocument !== undefined) {
      noteShownDocument(shownIssue, shownDocument);
    }
  }, [shownDocument, shownIssue]);
  return (
    <KeptPanel aria-labelledby="issue-artifacts-tab" id="issue-artifacts-panel" shown={active}>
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
                onRetry={() => artifactFailure.refetch()}
                retrying={artifactFailure.isFetching}
              />
            </div>
          ) : artifact === undefined ? (
            <DeletedDocumentRoute owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug}>
              <section className="space-y-3">
                <p className={dangerText} {...{ elementtiming: "issue-panel-empty" }}>
                  No artifact {artifactRoute.slug} on {artifactRoute.key}.
                </p>
                <Link
                  className={`font-medium underline ${linkText} ${linkHoverText}`}
                  to={listOf(artifactRoute.key)}
                >
                  View artifacts
                </Link>
                <KeptEditsNotFound owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug} />
              </section>
            </DeletedDocumentRoute>
          ) : (
            <div className="space-y-4">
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
    </KeptPanel>
  );
}
