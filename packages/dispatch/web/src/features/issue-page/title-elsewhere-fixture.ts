import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { issueDetailKeys } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";

/** Another reader's write of the title of CORE-1, the issue the page's cases open, which reaches
 *  the page as an event's refresh does. */
export function titleWrittenElsewhere(queryClient: QueryClient, title: string): void {
  act(() => {
    for (const queryKey of issueDetailKeys("CORE-1")) {
      queryClient.setQueryData<IssueDetails>(
        queryKey,
        (current) => current && { ...current, title }
      );
    }
  });
}
