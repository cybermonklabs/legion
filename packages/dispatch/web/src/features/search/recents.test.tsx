import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { briefIssue } from "../issue-page/view-reads-fixtures";
import { issue } from "../margin/margin-fixture";
import { useRecordRecents } from "./recents";

// What the shell's record of recent items reads of the issue the page is on (`useRecordRecents`):
// the page's own issue read, so it adds no request. The new issue page holds the brief read
// (dispatch://INFRA-6679 K2), so there it reads that one and never the whole issue; today's page
// holds the whole read, which it reads as on `main`.

/** The shell's record of recent items, mounted alone. */
function Recents(): null {
  useRecordRecents();
  return null;
}

/** The record at `path`, signed in as the reader the suite signs in as. */
function renderRecents(path: string) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <Recents />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("on the new issue page the recent items read the page's brief issue read and no whole one", async () => {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getIssueBrief = spyOn(api, "getIssueBrief").mockResolvedValue(briefIssue(issue));
  const view = renderRecents(`/issues/${issue.key}?issue_page=new`);
  try {
    await waitFor(() => expect(getIssueBrief).toHaveBeenCalledWith(issue.key));
    expect(getIssue, "the recent items read the whole issue").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssue.mockRestore();
    getIssueBrief.mockRestore();
  }
});

test("on today's issue page the recent items read the whole issue as on main", async () => {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getIssueBrief = spyOn(api, "getIssueBrief").mockResolvedValue(briefIssue(issue));
  const view = renderRecents(`/issues/${issue.key}`);
  try {
    await waitFor(() => expect(getIssue).toHaveBeenCalledWith(issue.key));
    expect(getIssueBrief, "today's page read the brief issue").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssue.mockRestore();
    getIssueBrief.mockRestore();
  }
});
