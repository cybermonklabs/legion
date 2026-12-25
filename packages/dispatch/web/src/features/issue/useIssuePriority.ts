import { useLayoutEffect, useMemo, useRef } from "react";

import type { IssuePriority } from "../../api/types";
import { pickLook } from "./issue-field-looks";
import { issuePriority, type PriorityView } from "./issue-priority";
import { type IssueFieldWrite, useIssueFieldWrite } from "./useIssueFieldWrite";

export interface IssuePriorityWrite
  extends Omit<IssueFieldWrite<IssuePriority | null>, "code" | "error" | "shown"> {
  readonly shown: PriorityView;
}

export function useIssuePriority(issueKey: string, host: PriorityView): IssuePriorityWrite {
  const write = useIssueFieldWrite(issueKey, "priority", host.own);
  const own = write.shown;
  const shown = useMemo(
    () =>
      own === host.own
        ? host
        : issuePriority({
            priority_from: host.from,
            resolved_priority: host.level,
            ...pickLook({ field: "priority", issueKey, value: own }).fields,
          }),
    [host, issueKey, own]
  );
  const latest = useRef(write);
  useLayoutEffect(() => {
    latest.current = write;
  });
  const retryable = write.retry !== undefined;
  const retry = useMemo(
    () => (retryable ? () => latest.current.retry?.() : undefined),
    [retryable]
  );
  const submit = useMemo(() => (value: IssuePriority | null) => latest.current.submit(value), []);
  const { failed, pending, stopped } = write;
  return useMemo(
    () => ({ failed, pending, retry, shown, stopped, submit }),
    [failed, pending, retry, shown, stopped, submit]
  );
}
