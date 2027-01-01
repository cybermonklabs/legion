import { useMemo } from "react";

import type { TabDefinition } from "../../components/Tabs";
import { useThreadsWaiting } from "../issue-threads/waiting";
import type { IssueTab } from "../refs/page-routes";

export interface IssueTabRowProps {
  readonly activeTab: IssueTab;
  readonly artifactCount: number;
  readonly issueKey: string;
  readonly onBeforeTabChange: () => void;
  readonly onSelect: (tab: IssueTab) => void;
  readonly threads?: boolean;
}

/** The one list of the issue's tabs, whatever row the frame draws them in. */
export function useIssueTabs({
  artifactCount,
  issueKey,
  threads = false,
}: Pick<
  IssueTabRowProps,
  "artifactCount" | "issueKey" | "threads"
>): readonly TabDefinition<IssueTab>[] {
  const waiting = useThreadsWaiting(issueKey, threads);
  return useMemo(
    () => issueTabs(artifactCount, threads, waiting),
    [artifactCount, threads, waiting]
  );
}

export function issueTabs(
  artifactCount: number,
  threads = false,
  waiting = 0
): readonly TabDefinition<IssueTab>[] {
  return [
    { id: "dashboard", label: "Dashboard" },
    { id: "conversation", label: "Conversation" },
    { id: "spec", label: "Spec" },
    { id: "verification", label: "Verification" },
    { id: "decisions", label: "Decisions" },
    { id: "plan", label: "Plan" },
    ...(threads
      ? [
          waiting === 0
            ? ({ id: "threads", label: "Threads" } as const)
            : ({ count: waiting, id: "threads", label: "Threads" } as const),
        ]
      : []),
    artifactCount === 0
      ? { id: "artifacts", label: "Artifacts" }
      : { id: "artifacts", label: "Artifacts", count: artifactCount },
    { id: "children", label: "Children" },
    { id: "activity", label: "Activity" },
    { id: "collaborators", label: "Collaborators" },
  ];
}

export const ISSUE_TAB_LABELS: readonly string[] = issueTabs(0).map((tab) => tab.label);
