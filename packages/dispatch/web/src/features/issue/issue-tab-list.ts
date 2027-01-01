import { useMemo } from "react";

import type { IssueDetails } from "../../api/types";
import type { TabDefinition } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import type { IssueTab } from "../refs/page-routes";
import type { ConversationPage } from "./conversation-switch";

export interface IssueTabRowProps {
  readonly activeTab: IssueTab;
  readonly issue: IssueDetails;
  readonly onBeforeTabChange: () => void;
  readonly onOpenTabPress?: (tab: IssueTab) => void;
  readonly onSelect: (tab: IssueTab) => void;
  readonly page: ConversationPage;
}

export type TabCounts = { readonly [Tab in IssueTab]?: number | undefined };

const TABS: readonly TabDefinition<IssueTab>[] = [
  { id: "dashboard", label: "Dashboard" },
  { id: "conversation", label: "Conversation" },
  { id: "spec", label: "Spec" },
  { id: "verification", label: "Verification" },
  { id: "decisions", label: "Decisions" },
  { id: "plan", label: "Plan" },
  { id: "threads", label: "Threads" },
  { id: "artifacts", label: "Artifacts" },
  { id: "children", label: "Children" },
  { id: "activity", label: "Activity" },
  { id: "collaborators", label: "Collaborators" },
];

export const ISSUE_TAB_LABELS: readonly string[] = issueTabs(false).map((tab) => tab.label);

/** The one list of the issue's tabs, whatever row the frame draws them in. */
export function issueTabs(
  threads: boolean,
  counts: TabCounts = {}
): readonly TabDefinition<IssueTab>[] {
  return TABS.filter(({ id }) => threads || id !== "threads").map((tab) => {
    const count = counts[tab.id] ?? 0;
    return count === 0 ? tab : { ...tab, count };
  });
}

/** `views` must be held by its caller from one draw to the next. */
export function useIssueTabs(
  { issue, page }: Pick<IssueTabRowProps, "issue" | "page">,
  views?: TabCounts
): readonly TabDefinition<IssueTab>[] {
  const shown = page.threads === true;
  const threads = useThreadsWaiting(issue.key, shown);
  const artifacts = issue.artifact_count ?? issue.artifacts?.length;
  return useMemo(
    () => issueTabs(shown, { ...views, artifacts, threads }),
    [artifacts, shown, threads, views]
  );
}
