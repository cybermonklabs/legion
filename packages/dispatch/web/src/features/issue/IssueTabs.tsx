import type { ReactNode } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { Tabs } from "../../components/Tabs";
import { buildIssuePath, type IssueTab, threadsTabOn } from "../refs/page-routes";
import { issueTabs } from "./issue-tab-list";

export function IssueTabs({
  activeTab,
  artifactCount,
  issueKey,
  keptSearch = "",
  onBeforeTabChange,
  toolbar,
}: {
  activeTab: IssueTab;
  artifactCount: number;
  issueKey: string;
  keptSearch?: string;
  onBeforeTabChange: (current: IssueTab) => void;
  toolbar?: ReactNode;
}): ReactNode {
  const navigate = useNavigate();
  const { search } = useLocation();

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
        tabs={issueTabs(artifactCount, threadsTabOn(search))}
        trailing={toolbar}
      />
    </div>
  );
}
