import { ASK_URGENCIES, ISSUE_STATUSES } from "../src/dispatch-tools-constants";

type GoValueList = {
  package: string;
  name: string;
  declaration?: { directory: string; name: string };
};

export const goValueLists: ReadonlyMap<readonly string[], GoValueList> = new Map<
  readonly string[],
  GoValueList
>([
  [ASK_URGENCIES, { package: "pmdoc", name: "AskUrgencyChoices" }],
  [
    ISSUE_STATUSES,
    {
      package: "model",
      name: "IssueStatuses",
      declaration: { directory: "contracts", name: "issueStatuses" },
    },
  ],
]);
