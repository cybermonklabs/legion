import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { documentsRead, issueQuery } from "../../api/queries";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { useWholeReadHeld } from "./whole-read-held";

function held(client: QueryClient, whole: boolean) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(() => useWholeReadHeld(issueDetails().key, whole), { wrapper }).result.current;
}

test("today's read of an issue starts from the one page's whole read of it, and the whole read starts from nothing", () => {
  const client = new QueryClient();
  const issue = issueDetails();
  expect(held(client, false)?.()).toBeUndefined();
  client.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  expect(held(client, false)?.()).toEqual(documentsRead(issue));
  expect(held(client, true)).toBeUndefined();
});
