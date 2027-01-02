import { expect, spyOn, test } from "bun:test";
import type { IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { issueDetails } from "./issue-read-fixtures";
import type { IssuePageChoice } from "./stored-choice";
import { useTodaysReadFirst } from "./todays-read-first";

function Page({ drawn }: { drawn: IssuePageChoice }): ReactNode {
  useTodaysReadFirst(drawn);
  return <p>{drawn}</p>;
}

test("today's page waits for its issue read once the one page was drawn, draws at once on a first load, and its read failing ends the wait", async () => {
  const issue = issueDetails();
  const answer = Promise.withResolvers<IssueDetails>();
  const read = spyOn(api, "getIssue").mockImplementation(() => answer.promise);
  try {
    const drawAt = (client: QueryClient, drawn: IssuePageChoice) => (
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/issues/${issue.key}/spec`]}>
          <Suspense fallback={<p>waits</p>}>
            <Page drawn={drawn} />
          </Suspense>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const first = render(drawAt(new QueryClient(), "tabs"));
    expect(screen.getByText("tabs")).toBeTruthy();
    expect(read).not.toHaveBeenCalled();
    first.unmount();

    const client = new QueryClient();
    const swapped = render(drawAt(client, "outline"));
    await act(async () => swapped.rerender(drawAt(client, "tabs")));
    expect(screen.getByText("waits")).toBeTruthy();
    await act(async () => {
      answer.resolve(issue);
      await client.ensureQueryData(issueQuery(issue.key));
    });
    expect(screen.getByText("tabs")).toBeTruthy();
    swapped.unmount();

    const refused = new QueryClient();
    read.mockRejectedValue(new Error("refused"));
    const failed = render(drawAt(refused, "outline"));
    await act(async () => failed.rerender(drawAt(refused, "tabs")));
    expect(await screen.findByText("tabs", undefined, { timeout: 10_000 })).toBeTruthy();
    const asked = read.mock.calls.length;
    await act(() => Bun.sleep(50));
    expect(screen.getByText("tabs")).toBeTruthy();
    expect(read).toHaveBeenCalledTimes(asked);
    failed.unmount();
  } finally {
    read.mockRestore();
  }
});
