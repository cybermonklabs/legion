import type { ReactNode } from "react";

import { Tabs } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import type { IssueTab } from "../refs/page-routes";
import { issueTabs } from "./issue-tab-list";

export function IssueTabs({
  activeTab,
  artifactCount,
  issueKey,
  onBeforeTabChange,
  onSelect,
  threads = false,
}: {
  activeTab: IssueTab;
  artifactCount: number;
  issueKey: string;
  onBeforeTabChange: () => void;
  onSelect: (tab: IssueTab) => void;
  threads?: boolean;
}): ReactNode {
  const waiting = useThreadsWaiting(issueKey, threads);

  return (
    <div data-testid="issue-tabs">
      <Tabs
        activeTab={activeTab}
        ariaLabel="Issue detail"
        compact
        idPrefix="issue"
        onBeforeTabChange={onBeforeTabChange}
        onSelect={onSelect}
        oneLine
        subject={issueKey}
        tabs={issueTabs(artifactCount, threads, waiting)}
      />
    </div>
  );
}
