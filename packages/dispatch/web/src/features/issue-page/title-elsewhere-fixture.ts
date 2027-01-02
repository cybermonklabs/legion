import type { IssueDetails } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

export function titleWrittenElsewhere(queryClient: QueryClient, title: string): void {
  act(() => {
    queryClient.setQueriesData<IssueDetails>(
      { queryKey: ["issue", "CORE-1"] },
      (current) => current && { ...current, title }
    );
  });
}
