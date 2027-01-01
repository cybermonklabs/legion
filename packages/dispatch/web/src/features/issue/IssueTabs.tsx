import type { ReactNode } from "react";
import { useNavigate } from "react-router-dom";

import { Tabs } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import { buildIssuePath, type IssueTab } from "../refs/page-routes";
import { issueTabs } from "./issue-tab-list";

export function IssueTabs({
  activeTab,
  artifactCount,
  issueKey,
  keptSearch = "",
  onBeforeTabChange,
  threads = false,
  toolbar,
}: {
  activeTab: IssueTab;
  artifactCount: number;
  issueKey: string;
  keptSearch?: string;
  onBeforeTabChange: (current: IssueTab) => void;
  threads?: boolean;
  toolbar?: ReactNode;
}): ReactNode {
  const navigate = useNavigate();
  const waiting = useThreadsWaiting(issueKey, threads);

  return (
    <div data-testid="issue-tabs">
      <Tabs
        activeTab={activeTab}
        ariaLabel="Issue detail"
        compact
        idPrefix="issue"
        onBeforeTabChange={onBeforeTabChange}
        onSelect={(tab) =>
          navigate(
            keptSearch === ""
              ? buildIssuePath({ key: issueKey, kind: tab })
              : { pathname: buildIssuePath({ key: issueKey, kind: tab }), search: keptSearch }
          )
        }
        tabs={issueTabs(artifactCount, threads, waiting)}
      >
        {toolbar}
      </Tabs>
    </div>
  );
}
