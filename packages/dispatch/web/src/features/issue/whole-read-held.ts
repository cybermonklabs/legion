import type { IssueDetails } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";

import { documentsRead, issueQuery } from "../../api/queries";

export function useWholeReadHeld(
  key: string | undefined,
  whole: boolean
): (() => IssueDetails | undefined) | undefined {
  const client = useQueryClient();
  if (whole) return undefined;
  return () => {
    const held = client.getQueryData<IssueDetails>(issueQuery(key, true).queryKey);
    return held === undefined ? undefined : documentsRead(held);
  };
}
