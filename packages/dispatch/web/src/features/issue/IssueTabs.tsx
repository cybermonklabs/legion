import type { ReactNode } from "react";
import { useNavigate } from "react-router-dom";

import { Tabs } from "../../components/Tabs";
import { buildIssuePath, type IssueTab } from "../refs/page-routes";
import { issueTabs } from "./issue-tab-list";

export function IssueTabs({
  activeTab,
  artifactCount,
  issueKey,
  onBeforeTabChange,
  toolbar,
  waitingCount = 0,
}: {
  activeTab: IssueTab;
  artifactCount: number;
  issueKey: string;
  onBeforeTabChange: (current: IssueTab) => void;
  toolbar?: ReactNode;
  waitingCount?: number;
}): ReactNode {
  const navigate = useNavigate();

  return (
    <div data-testid="issue-tabs">
      <Tabs
        activeTab={activeTab}
        ariaLabel="Issue detail"
        compact
        idPrefix="issue"
        onBeforeTabChange={onBeforeTabChange}
        onSelect={(tab) => navigate(buildIssuePath({ key: issueKey, kind: tab }))}
        tabs={issueTabs(artifactCount, waitingCount)}
        trailing={toolbar}
      />
    </div>
  );
}
