import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useContext, useEffect, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { pageMutedText } from "../../../theme/shell-classes";
import type { IssueDocumentAddress } from "../../conversation/ConversationCards";
import { ConversationTab } from "../../conversation/ConversationTab";
import { useConversationPage } from "../../conversation-tree/conversation-switch";
import { treeRowOf } from "../../refs/page-routes";
import { PanelShown } from "../../shell/KeptPanel";
import { useOnRowFocus } from "../focused-node";
import { ANSWER_LINES, PRESET_NAMES } from "../page-words";
import { InShortSlot } from "./in-short";
import type { ViewSlotProps } from "./stage";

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
  const page = useConversationPage(
    issue.key,
    issue,
    { spec: primarySpec(issue), verification: roleDocument(issue, "verification") },
    search
  );
  const state = useQuery(userStateQuery()).data;
  const onRowFocus = useOnRowFocus();
  const artifacts = useMemo(() => documentAddresses(issue), [issue]);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  const isClosed = issue.closed_at !== null;
  const brief = <InShortSlot issue={issue} route={route} />;
  if (page.tree === undefined) {
    return (
      <p
        aria-busy="true"
        className={`py-4 text-sm ${pageMutedText}`}
        data-view-loading="conversation"
        role="status"
      >
        {PRESET_NAMES.conversation} · {ANSWER_LINES.loading_view}
      </p>
    );
  }
  if (page.tree) {
    return (
      <Suspense fallback={null}>
        <ConversationTreeTab
          brief={brief}
          isClosed={isClosed}
          issueKey={issue.key}
          onRowFocus={onRowFocus}
          target={treeRowOf(search)}
          visible={visible}
        />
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
