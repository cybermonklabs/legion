import type { IssuePriority } from "../../api/types";
import { pickLook } from "./issue-field-looks";
import { issuePriority, type PriorityView } from "./issue-priority";
import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export interface IssuePriorityWrite
  extends Omit<IssueFieldWrite<IssuePriority | null>, "code" | "shown" | "stopped"> {
  readonly shown: PriorityView;
  readonly stopped: string | undefined;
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
    stopped: write.stopped === undefined && write.retry !== undefined ? undefined : write.error,
    submit: write.submit,
  };
}
