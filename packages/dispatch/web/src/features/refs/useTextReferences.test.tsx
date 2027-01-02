import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { issueSummary } from "../../__tests__/document-rows";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { issueSummaryQuery } from "./reference-queries";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const laterAnswers = [
  { keeps: true, later: noAnswer, name: "a busy server" },
  {
    keeps: true,
    later: () => new NetworkError("Dispatch cannot be reached", "connection"),
    name: "no connection",
  },
  { keeps: false, later: refusal, name: "a refusal" },
  {
    keeps: false,
    later: () => new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "gone" }),
    name: "a missing issue",
  },
];

for (const { keeps, later, name } of laterAnswers) {
  test(`an issue key in a text ${keeps ? "keeps its link and the focus" : "loses its link"} when a later read of the issue ends with ${name}`, async () => {
    const read = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <MarkdownBody markdown="See CORE-1 for more." taskComments={WHOLE_TEXT} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      const link = await screen.findByRole("link");
      link.focus();
      const { queryKey } = issueSummaryQuery("CORE-1");
      read.mockRejectedValue(later());
      act(() => refreshQueries(client, [{ exact: true, queryKey }]));
      await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"));
      if (keeps) {
        expect(screen.getByRole("link")).toBe(link);
        expect(link).toHaveFocus();
      } else {
        await waitFor(() => expect(screen.queryByRole("link")).toBeNull());
      }
      expect(view.container).toHaveTextContent("See CORE-1 for more.");
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });
}

test("an issue key that Dispatch refused stays without its link when the read after that gets no answer, and has it again at an answer", async () => {
  const read = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <MarkdownBody markdown="See CORE-1 for more." taskComments={WHOLE_TEXT} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const readAgain = () =>
    act(() =>
      client.refetchQueries({ exact: true, queryKey: issueSummaryQuery("CORE-1").queryKey })
    );
  try {
    await screen.findByRole("link");
    for (const ending of [refusal, noAnswer]) {
      read.mockRejectedValue(ending());
      await readAgain();
      await waitFor(() => expect(screen.queryByRole("link")).toBeNull());
    }
    read.mockResolvedValue(issueSummary([]));
    await readAgain();
    expect(await screen.findByRole("link")).toBeInTheDocument();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
