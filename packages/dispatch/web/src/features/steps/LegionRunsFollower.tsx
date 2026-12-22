import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { legionIssueQuery } from "../../api/legion-issue";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";

// Runs do not append issue events. The live view carries a revision of the local runs
// and, for bound workflows, of the source records shown by either page.
export function LegionRunsFollower({ issueKey }: { issueKey: string }): null {
  const queryClient = useQueryClient();
  const revision = useQuery({
    ...legionIssueQuery(issueKey),
    select: (answer) => `${answer.runs_revision}:${answer.bound_steps_revision ?? ""}`,
  }).data;
  const seen = useRef<{ readonly issue: string; readonly revision: string } | undefined>(undefined);
  useEffect(() => {
    if (revision === undefined) return;
    const last = seen.current;
    seen.current = { issue: issueKey, revision };
    if (last === undefined || last.issue !== issueKey || last.revision === revision) return;
    refreshQueries(queryClient, [{ exact: true, queryKey: issueStepsQuery(issueKey).queryKey }]);
  }, [issueKey, queryClient, revision]);
  return null;
}
