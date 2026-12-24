import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { issueDetailKeys } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";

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
