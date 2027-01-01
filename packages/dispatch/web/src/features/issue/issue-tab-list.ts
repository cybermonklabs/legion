import type { TabDefinition } from "../../components/Tabs";
import type { IssueTab } from "../refs/page-routes";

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
