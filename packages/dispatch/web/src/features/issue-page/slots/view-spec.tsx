import { type ReactNode, useCallback, useEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import type { Artifact } from "../../../api/types";
import { dangerText } from "../../../theme/shell-classes";
import { holdsSpecDocument } from "../../conversation-tree/tree-here";
import type { DocumentToolbar } from "../../doc/ProofDocument";
import { SpecToolbar } from "../../issue/SpecToolbar";
import { useRouteDocument } from "../../issue-documents/route-document";
import { SpecDocument } from "../../issue-documents/SpecDocument";
import { buildReferencePath, documentRoute } from "../../refs/routes";
import { issueAddress } from "../issue-address";
import type { ViewSlotProps } from "./stage";
import { TreeViewPart, useIssueConversationPage } from "./tree-view";

export function ViewSpecSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const navigate = useNavigate();
  const { hash, search } = useLocation();
  const page = useIssueConversationPage(issue);
  const { artifactRoute, askId, commentId, drawn, highlightTerm, isPrimaryArtifactRoute } =
    useRouteDocument(route, issue);
  const [showDiff, setShowDiff] = useState(false);
  const [toolbar, setToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const toolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setToolbar(next);
    if (next === undefined) setShowDiff(false);
  }, []);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  const spec = drawn.spec;
  if (spec === undefined) {
    return <p className={dangerText}>Could not load this issue&apos;s primary document.</p>;
  }
  const views = page.views;
  const besideTree = views === "both";
  const version = isPrimaryArtifactRoute ? artifactRoute?.version : undefined;
  const chooseVersion = (artifact: Artifact, next: number | null) => {
    setShowDiff(false);
    navigate(buildReferencePath(documentRoute(artifact, next ?? undefined)));
  };
  const named = issueAddress(route, search, hash, spec.slug).document === spec.slug;
  const documentShown =
    (views === "today" || (besideTree && holdsSpecDocument(spec)) || named) &&
    !(artifactRoute !== undefined && !isPrimaryArtifactRoute);
  return (
    <div className="space-y-6" data-view-spec="">
      {views === "tree" || besideTree ? <TreeViewPart issue={issue} view="spec" /> : null}
      {documentShown ? (
        <div className="space-y-2">
          {toolbar === undefined ? null : (
            <div className="flex min-w-0 justify-end">
              <SpecToolbar
                isClosed={issue.closed_at !== null}
                onShowDiffChange={setShowDiff}
                onVersionChange={(next) => chooseVersion(spec, next)}
                reference={documentRoute(spec, version)}
                showDiff={showDiff}
                toolbar={toolbar}
                version={version}
              />
            </div>
          )}
          <SpecDocument
            artifact={spec}
            askId={askId}
            besideTree={besideTree}
            commentId={commentId}
            highlightTerm={highlightTerm}
            isClosed={issue.closed_at !== null}
            issueKey={issue.key}
            onToolbarChange={toolbarChange}
            onVersionChange={(next) => chooseVersion(spec, next)}
            owner={{ key: issue.key, kind: "issue" }}
            showDiff={showDiff}
            version={version}
          />
        </div>
      ) : null}
    </div>
  );
}
