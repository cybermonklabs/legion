import type { TabDefinition } from "../../components/Tabs";
import type { IssueTab } from "../refs/page-routes";

export const CONVERSATION_VIEWS = [
  { label: "All", value: "conversation" },
  { label: "Spec", value: "spec" },
  { label: "Verification", value: "verification" },
  { label: "Plan", value: "plan" },
  { label: "Decisions", value: "decisions" },
] as const satisfies readonly { readonly label: string; readonly value: IssueTab }[];

export type ConversationView = (typeof CONVERSATION_VIEWS)[number]["value"];
export type BarTab = Exclude<IssueTab, Exclude<ConversationView, "conversation">>;

export function isConversationView(tab: IssueTab): tab is ConversationView {
  return CONVERSATION_VIEWS.some(({ value }) => value === tab);
}

export function barTabOf(tab: IssueTab): BarTab {
  return isConversationView(tab) ? "conversation" : tab;
}

export function issueTabs(
  artifactCount: number,
  threads = false,
  waiting = 0
): readonly TabDefinition<BarTab>[] {
  return [
    { id: "dashboard", label: "Dashboard" },
    { id: "conversation", label: "Conversation" },
    ...(threads
      ? [
          waiting === 0
            ? ({ id: "threads", label: "Threads" } as const)
            : ({ count: waiting, id: "threads", label: "Threads" } as const),
        ]
      : []),
    { id: "children", label: "Children" },
    artifactCount === 0
      ? { id: "artifacts", label: "Artifacts" }
      : { id: "artifacts", label: "Artifacts", count: artifactCount },
    { id: "activity", label: "Activity" },
    { id: "collaborators", label: "Collaborators" },
  ];
}

export const ISSUE_TAB_LABELS: readonly string[] = issueTabs(0).map((tab) => tab.label);
