import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import type { IssueDetails } from "../../api/types";

export function titleWrittenElsewhere(queryClient: QueryClient, title: string): void {
  act(() => {
    queryClient.setQueryData<IssueDetails>(
      ["issue", "CORE-1"],
      (current) => current && { ...current, title }
    );
  });
}
