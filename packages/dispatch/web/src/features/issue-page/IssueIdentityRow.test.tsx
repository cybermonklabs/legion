import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { IssueIdentityRow } from "./IssueIdentityRow";

test("an issue of a project that goes private says so beside the project's name", async () => {
  answerRequests(
    http.get("/api/v2/projects/ACME/access", () =>
      Response.json({
        closing: { clicked_at: "2026-12-30T10:00:00Z", missing: [] },
        groups: [],
        not_signed_in: [],
        owner: "ada@example.com",
        people: [],
        project: "ACME",
        slack_channels: [],
        slack_channels_changed_at: null,
        visibility: "private",
      })
    )
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <IssueIdentityRow actions={[]} issueKey="ACME-12" parent={null} project="ACME" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const badge = await screen.findByText("Going private");
    expect(badge.previousElementSibling).toHaveTextContent(/^ACME$/);
  } finally {
    view.unmount();
  }
});
