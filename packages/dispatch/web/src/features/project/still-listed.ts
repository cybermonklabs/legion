import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { issueCountQuery } from "../../api/done-issues";
import { projectsQuery } from "../../api/queries";
import { readAfresh, useFailedRead } from "../../api/query-client";

export function useStillListed(
  project: string,
  emptyAnswer: object | undefined
): {
  readonly failed: boolean;
  readonly listed: boolean;
  readonly refetch: () => Promise<unknown>;
} {
  const client = useQueryClient();
  const { data, dataUpdatedAt, refetch } = useQuery({ ...projectsQuery(), enabled: false });
  const failed = useFailedRead(projectsQuery().queryKey) !== undefined;
  const [checked, setChecked] = useState<{ answer: object; readAfter: number }>();
  useEffect(() => {
    if (emptyAnswer === undefined) return;
    let waiting = true;
    const { queryKey } = projectsQuery();
    void readAfresh(client, queryKey).then((read) => {
      if (!waiting) return;
      const last = client.getQueryState(queryKey)?.dataUpdatedAt ?? 0;
      setChecked({ answer: emptyAnswer, readAfter: read ? 0 : last });
    });
    return () => {
      waiting = false;
    };
  }, [client, emptyAnswer]);
  const isRead =
    emptyAnswer !== undefined &&
    checked?.answer === emptyAnswer &&
    dataUpdatedAt > checked.readAfter;
  const listed = isRead && data?.some(({ key }) => key === project) === true;
  return { failed: emptyAnswer !== undefined && !listed && failed, listed, refetch };
}

export function useIssueCount(
  project: string,
  statuses: readonly string[],
  enabled: boolean
): number | undefined {
  const answer = useQuery({ ...issueCountQuery(project, statuses), enabled }).data;
  const none = answer?.total === 0 ? answer : undefined;
  const { listed } = useStillListed(project, none);
  return none === undefined || listed ? answer?.total : undefined;
}
