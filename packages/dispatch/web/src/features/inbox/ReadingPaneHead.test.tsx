import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { replyRow } from "../threads/replies-fixture";
import { ThreadFrameHead } from "./ReadingPaneHead";

// A Reply thread card's head draws the issue's status once, as the one compact icon before the
// key that the owner line draws from the row (dispatch://INFRA-6758 R2). The issue's own read
// is in the cache, as the column's other bodies leave it, so a head that read and drew the
// status itself as well would draw a second icon beside the owner line's.
test("a Reply thread card's head whose row carries a status draws one status icon", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery("CORE-12").queryKey, {
    key: "CORE-12",
    status: "in_progress",
  } as unknown as IssueDetails);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ThreadFrameHead
          thread={replyRow("t1", {
            issue: { key: "CORE-12", status: "in_progress", title: "Fix the thing" },
          })}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const icons = view.container.querySelectorAll("[data-ask-card-head] [data-status-icon]");
    expect([...icons].map((icon) => icon.getAttribute("data-status-icon"))).toEqual([
      "in_progress",
    ]);
  } finally {
    view.unmount();
    client.clear();
  }
});
