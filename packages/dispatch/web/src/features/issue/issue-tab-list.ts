import type { IssueDetails } from "@legion/contracts";
import { useMemo } from "react";
import type { TabDefinition } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import type { IssueTab } from "../refs/page-routes";
import type { ConversationPage } from "./conversation-switch";

export interface IssueTabRowProps {
  readonly activeTab: IssueTab;
  readonly issue: IssueDetails;
  readonly onBeforeTabChange: () => void;
  readonly onSelect: (tab: IssueTab) => void;
  readonly page: ConversationPage;
}

export type TabCounts = { readonly [Tab in IssueTab]?: number | undefined };

const TABS: readonly TabDefinition<IssueTab>[] = [
  { id: "dashboard", label: "Dashboard" },
  { id: "conversation", label: "Conversation" },
  { counted: true, id: "spec", label: "Spec" },
  { counted: true, id: "verification", label: "Verification" },
  { counted: true, id: "decisions", label: "Decisions" },
  { counted: true, id: "plan", label: "Plan" },
  { counted: true, id: "threads", label: "Threads" },
  { counted: true, id: "artifacts", label: "Artifacts" },
  { id: "children", label: "Children" },
  { id: "activity", label: "Activity" },
  { id: "collaborators", label: "Collaborators" },
];

export function issueTabs(
  threads: boolean,
  counts: TabCounts = {}
): readonly TabDefinition<IssueTab>[] {
  return TABS.filter(({ id }) => threads || id !== "threads").map((tab) => {
    const count = counts[tab.id] ?? 0;
    return count === 0 ? tab : { ...tab, count };
  });
}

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
