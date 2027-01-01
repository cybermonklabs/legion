import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useContext, useEffect, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { userStateQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import type { IssueDocumentAddress } from "../../conversation/ConversationCards";
import { ConversationTab } from "../../conversation/ConversationTab";
import { treeRowOf } from "../../refs/page-routes";
import { PanelShown } from "../../shell/KeptPanel";
import { InShortSlot } from "./in-short";
import type { ViewSlotProps } from "./stage";
import { useIssueConversationPage } from "./tree-view";
import { ViewLoadingLine } from "./view-loading";

const ConversationTreeTab = lazy(() => import("../../conversation-tree/ConversationTreeTab"));

function documentAddresses(issue: IssueDetails): ReadonlyMap<string, IssueDocumentAddress> {
  return new Map(
    (issue.artifacts ?? []).map(({ id, issue_key, kind, primary, project, session_id, slug }) => [
      id,
      { id, issue_key, kind, primary, project, session_id, slug },
    ])
  );
}

export function ViewConversationSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  const { search } = useLocation();
  const visible = useContext(PanelShown);
  const page = useIssueConversationPage(issue);
  const state = useQuery(userStateQuery()).data;
  const artifacts = useMemo(() => documentAddresses(issue), [issue]);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  const isClosed = issue.closed_at !== null;
  const brief = <InShortSlot issue={issue} route={route} />;
  if (page.tree === undefined) return <ViewLoadingLine preset="conversation" />;
  if (page.tree) {
    return (
      <Suspense fallback={null}>
        <ConversationTreeTab
          isClosed={isClosed}
          issueKey={issue.key}
          target={treeRowOf(search)}
          visible={visible}
        >
          {brief}
        </ConversationTreeTab>
      </Suspense>
    );
  }
  return (
    <div className="mx-auto w-full max-w-[1000px] min-w-0">
      {brief}
      <ConversationTab
        isClosed={isClosed}
        issueArtifacts={artifacts}
        issueKey={issue.key}
        state={state}
        visible={visible}
      />
    </div>
  );
}
