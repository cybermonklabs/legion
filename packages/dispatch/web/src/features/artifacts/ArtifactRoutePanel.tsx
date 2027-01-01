import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { KeptEditsNotFound } from "../kept-edits/KeptEdits";
import { buildIssuePath, type DispatchRoute } from "../refs/page-routes";
import { KeptPanel } from "../shell/KeptPanel";
import { ArtifactDetails } from "./ArtifactDetails";
import { ArtifactBlobView, ArtifactHeader } from "./ArtifactHeader";
import { ArtifactsTab } from "./ArtifactsTab";
import { DeletedDocumentRoute } from "./DeletedDocument";

type ArtifactRouteProps = {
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
  onShowDiffChange(next: boolean): void;
  route: DispatchRoute;
  showDiff: boolean;
  toolbar: DocumentToolbar | undefined;
};

export function ArtifactRoutePanel({
  active,
  mounted,
  ...body
}: ArtifactRouteProps & { active: boolean; mounted: boolean }): ReactNode {
  return (
    <KeptPanel aria-labelledby="issue-artifacts-tab" id="issue-artifacts-panel" shown={active}>
      {mounted ? <ArtifactRouteBody {...body} /> : null}
    </KeptPanel>
  );
}

export function ArtifactRouteBody({
  artifact,
  artifactFailure,
  artifactPending,
  artifactRoute,
  children,
  documentHasWords,
  isClosed,
  isPrimaryArtifactRoute,
  onShowDiffChange,
  route,
  showDiff,
  toolbar,
}: ArtifactRouteProps): ReactNode {
  if (route.kind === "artifacts") return <ArtifactsTab isClosed={isClosed} />;
  if (artifactRoute === undefined || isPrimaryArtifactRoute) return null;
  if (artifactPending) {
    return (
      <p className={textMutedOnCanvas} role="status">
        Loading artifact…
      </p>
    );
  }
  if (artifactFailure !== undefined) {
    return (
      <div {...{ elementtiming: "issue-panel-empty" }}>
        <QueryError
          error={artifactFailure.error}
          message="Could not load this artifact."
          onRetry={() => artifactFailure.refetch()}
          retrying={artifactFailure.isFetching}
        />
      </div>
    );
  }
  if (artifact === undefined) {
    return (
      <DeletedDocumentRoute owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug}>
        <section className="space-y-3">
          <p className={dangerText} {...{ elementtiming: "issue-panel-empty" }}>
            No artifact {artifactRoute.slug} on {artifactRoute.key}.
          </p>
          <ArtifactsListLink issueKey={artifactRoute.key} />
          <KeptEditsNotFound owner={{ issue: artifactRoute.key }} slug={artifactRoute.slug} />
        </section>
      </DeletedDocumentRoute>
    );
  }
  return (
    <div className="space-y-4">
      <ArtifactHeader
        artifact={artifact}
        highlight
        isClosed={isClosed}
        nameTiming={
          artifact.kind === "doc" && documentHasWords === false ? "issue-panel-content" : undefined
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
  );
}

export function ArtifactsListLink({ issueKey }: { issueKey: string }): ReactNode {
  return (
    <Link
      className={`font-medium underline ${linkText} ${linkHoverText}`}
      to={buildIssuePath({ key: issueKey, kind: "artifacts" })}
    >
      View artifacts
    </Link>
  );
}
