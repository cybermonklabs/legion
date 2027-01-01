import { type ReactNode, useEffect } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../../api/types";
import { holdsSpecDocument } from "../../conversation-tree/tree-here";
import { RoleDocumentPanel } from "../../issue-documents/RoleDocumentPanel";
import { useRouteDocument } from "../../issue-documents/route-document";
import { buildReferencePath, documentRoute } from "../../refs/routes";
import { VerificationTab } from "../../verification/VerificationTab";
import type { ViewSlotProps } from "./stage";
import { TreeViewPart, useIssueConversationPage } from "./tree-view";

export function ViewVerificationSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const navigate = useNavigate();
  const page = useIssueConversationPage(issue);
  const { drawn } = useRouteDocument(route, issue);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  const views = page.views;
  const besideTree = views === "both";
  const withoutTree = views === "tree" && !page.works;
  const documentDrawn =
    views === "today" || (besideTree && holdsSpecDocument(drawn.verification));
  const chooseVersion = (artifact: Artifact, version: number | null) =>
    navigate(buildReferencePath(documentRoute(artifact, version ?? undefined)));
  return (
    <RoleDocumentPanel
      Tab={VerificationTab}
      activated={withoutTree || documentDrawn}
      active
      artifact={drawn.verification}
      isClosed={issue.closed_at !== null}
      issueKey={issue.key}
      onVersionChange={chooseVersion}
      tab="verification"
    >
      {withoutTree || !(views === "tree" || besideTree) ? null : (
        <TreeViewPart issue={issue} view="verification" />
      )}
    </RoleDocumentPanel>
  );
}
