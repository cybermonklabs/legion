import { type ReactNode, useCallback, useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../../api/types";
import { ArtifactDocument } from "../../artifacts/ArtifactDocument";
import { ArtifactRouteBody, ArtifactsListLink } from "../../artifacts/ArtifactRoutePanel";
import type { DocumentToolbar } from "../../doc/ProofDocument";
import { PANEL_CONTENT } from "../../issue-documents/panel-content";
import { useRouteDocument } from "../../issue-documents/route-document";
import type { IssueRoute } from "../../refs/page-routes";
import { buildReferencePath, documentRoute } from "../../refs/routes";
import type { ViewSlotProps } from "./stage";

export function ViewArtifactsSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const navigate = useNavigate();
  const shown: IssueRoute =
    route.kind === "artifact" ? route : { key: route.key, kind: "artifacts" };
  const {
    artifactFailure,
    artifactMissing,
    artifactPending,
    artifactRoute,
    askId,
    commentId,
    drawn,
    highlightTerm,
    isPrimaryArtifactRoute,
  } = useRouteDocument(shown, issue);
  const [showDiff, setShowDiff] = useState(false);
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const [hasWords, setHasWords] = useState<boolean | undefined>(undefined);
  const toolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setToolbar(next);
    if (next === undefined) setShowDiff(false);
  }, []);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  const isClosed = issue.closed_at !== null;
  const artifact = artifactMissing ? undefined : drawn.artifacts;
  const chooseVersion = (chosen: Artifact, version: number | null) => {
    setShowDiff(false);
    navigate(buildReferencePath(documentRoute(chosen, version ?? undefined)));
  };
  return (
    <div className="space-y-3" data-view-artifacts="">
      {shown.kind === "artifact" && artifact !== undefined ? (
        <ArtifactsListLink issueKey={issue.key} />
      ) : null}
      <ArtifactRouteBody
        artifact={artifact}
        artifactFailure={artifactFailure}
        artifactPending={artifactPending}
        artifactRoute={artifactRoute}
        documentHasWords={hasWords}
        isClosed={isClosed}
        isPrimaryArtifactRoute={isPrimaryArtifactRoute}
        onShowDiffChange={setShowDiff}
        route={shown}
        showDiff={showDiff}
        toolbar={toolbar}
      >
        {artifact?.kind === "doc" ? (
          <ArtifactDocument
            artifact={artifact}
            askId={askId}
            commentId={commentId}
            firstTextTiming={PANEL_CONTENT}
            highlightTerm={highlightTerm}
            isClosed={isClosed}
            onFirstText={setHasWords}
            onToolbarChange={toolbarChange}
            onVersionChange={(version) => chooseVersion(artifact, version)}
            owner={{ key: issue.key, kind: "issue" }}
            showDiff={showDiff}
            version={artifactRoute?.version}
          />
        ) : null}
      </ArtifactRouteBody>
    </div>
  );
}
