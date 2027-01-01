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
  onOpenTabPress,
  onSelect,
  threads = false,
}: {
  activeTab: IssueTab;
  artifactCount: number;
  issueKey: string;
  onBeforeTabChange: () => void;
  onOpenTabPress?: (tab: IssueTab) => void;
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
        onOpenTabPress={onOpenTabPress}
        onSelect={onSelect}
        oneLine
        subject={issueKey}
        tabs={issueTabs(artifactCount, threads, waiting)}
      />
    </div>
  );
}
