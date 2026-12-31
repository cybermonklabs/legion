import type { ReactNode } from "react";

import { Tabs } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import type { IssueTab } from "../refs/page-routes";
import { barTabOf, issueTabs } from "./issue-tab-list";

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
        activeTab={barTabOf(activeTab)}
        ariaLabel="Issue detail"
        compact
        idPrefix="issue"
        onBeforeTabChange={onBeforeTabChange}
        onSelect={onSelect}
        tabs={issueTabs(artifactCount, threads, waiting)}
      />
    </div>
  );
}
