import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { IssueOutlinePage } from "./IssueOutlinePage";
import * as providers from "./slots/providers";

test("issue-outline-page-title: the browser title keeps the issue title's math as characters", async () => {
  document.title = "Before opening the outline";
  const issue = { ...issueDetails(), title: READING_MATH_LINE };
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const slots = spyOn(providers, "ProvidersSlot").mockImplementation(() => null);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${issue.key}`]}>
      <QueryClientProvider client={client}>
        <IssueOutlinePage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(document.head.querySelector("title")?.textContent).toBe(
      `CORE-1 · ${READING_MATH_LINE} · Dispatch`
    );
    expect(document.head.querySelector("title [data-math]")).toBeNull();
  } finally {
    view.unmount();
    slots.mockRestore();
    getIssue.mockRestore();
  }
});
