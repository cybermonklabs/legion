import { queryOptions } from "@tanstack/react-query";

import { LIVE, subscribeLive } from "./queries";

export const legionIssueQuery = (key: string) =>
  queryOptions({
    ...LIVE,
    queryKey: ["legion-issue", key],
    queryFn: (context) => subscribeLive(context, { kind: "legion_issue", issue: key }),
  });
