import type { IssuePriority } from "@legion/contracts";
import { issuePriority, type PriorityView } from "../../components/list/issue-priority";
import { pickLook } from "./issue-field-looks";
import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export interface IssuePriorityWrite
  extends Omit<IssueFieldWrite<IssuePriority | null>, "code" | "shown" | "stopped"> {
  readonly shown: PriorityView;
}

export function useIssuePriority(issueKey: string, host: PriorityView): IssuePriorityWrite {
  const write = useIssueFieldWrite(issueKey, "priority", host.own);
  const own = write.shown;
  const shown =
    own === host.own
      ? host
      : issuePriority({
          priority_from: host.from,
          resolved_priority: host.level,
          ...pickLook({ field: "priority", issueKey, value: own }).fields,
        });
  return {
    discard: write.discard,
    error: write.error,
    failed: write.failed,
    pending: write.pending,
    retry: write.retry,
    shown,
    submit: write.submit,
  };
}
