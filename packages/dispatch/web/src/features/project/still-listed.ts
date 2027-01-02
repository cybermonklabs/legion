import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { issueCountQuery } from "../../api/done-issues";
import { projectsQuery } from "../../api/queries";
import { readAfresh } from "../../api/query-client";

export function useStillListed(project: string, emptyAnswer: object | undefined): boolean {
  const client = useQueryClient();
  const [believed, setBelieved] = useState<object>();
  useEffect(() => {
    if (emptyAnswer === undefined) return;
    let waiting = true;
    const { queryKey } = projectsQuery();
    void readAfresh(client, queryKey).then((read) => {
      const listed = client.getQueryData(queryKey)?.some(({ key }) => key === project);
      if (waiting && read && listed === true) setBelieved(emptyAnswer);
    });
    return () => {
      waiting = false;
    };
  }, [client, emptyAnswer, project]);
  return emptyAnswer !== undefined && believed === emptyAnswer;
}

export function useIssueCount(
  project: string,
  statuses: readonly string[],
  enabled: boolean
): number | undefined {
  const answer = useQuery({ ...issueCountQuery(project, statuses), enabled }).data;
  const none = answer?.total === 0 ? answer : undefined;
  const listed = useStillListed(project, none);
  return none === undefined || listed ? answer?.total : undefined;
}
