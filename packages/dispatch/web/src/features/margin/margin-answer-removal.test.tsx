import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask, IssueAskRow } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { nextFrame } from "../../__tests__/frames";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueDocumentAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import { MarginProvider } from "./margin-context";
import { anchoredAsk, issue } from "./margin-fixture";
import { issueMarginCommentsKey } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const unanchoredAsk: Ask = {
  ...anchoredAsk,
  anchor: null,
  id: "00000000-0000-4000-8000-0000000000b1",
  question: "Approve the release?",
};

const answeredAsk: Ask = {
  ...unanchoredAsk,
  answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
  state: "answered",
};

const staleRow: IssueAskRow = { ...unanchoredAsk, last_reply: null };
const otherRow: IssueAskRow = { ...anchoredAsk, last_reply: null };
const scopedCall: Parameters<typeof api.listIssueAsks> = [
  issue.key,
  "all",
  issue.primary_artifact_id,
  true,
];

function renderAnswerRemoval() {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const documentAsks = issueDocumentAsksQuery(issue.key, issue.primary_artifact_id).queryKey;
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(documentAsks, [staleRow, otherRow]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => {
    const ask = [unanchoredAsk, anchoredAsk].find((row) => row.id === id);
    if (ask === undefined) throw new Error(`no fixture ask ${id}`);
    return {
      answers: [],
      ask,
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    };
  });
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([otherRow]);
  const write = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(write.promise);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const margin = within(view.getByTestId("margin-sheet"));
  return {
    answerAsk,
    documentAsks,
    listIssueAsks,
    margin,
    queryClient,
    user,
    write,
    close: () => {
      view.unmount();
      write.resolve(answeredAsk);
      queryClient.clear();
      answerAsk.mockRestore();
      listIssueAsks.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
    },
  };
}

test("an unanchored margin ask leaves Needs you while its answer is still out", async () => {
  const { answerAsk, close, listIssueAsks, margin, queryClient, user } = renderAnswerRemoval();
  try {
    const card = await margin.findByTestId(`ask-${unanchoredAsk.id}`);
    expect(card).toBeVisible();
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(card).not.toBeInTheDocument());
    expect(margin.queryByTestId(`ask-${unanchoredAsk.id}`)).not.toBeInTheDocument();
    expect(queryClient.isMutating({ mutationKey: ["outstanding-answer"] })).toBe(1);
    expect(await margin.findByTestId(`ask-${anchoredAsk.id}`)).toBeVisible();
    expect(listIssueAsks).not.toHaveBeenCalled();
  } finally {
    close();
  }
});

test("a stale document read cannot restore an answered ask while its refresh fails or after its mutation expires", async () => {
  const { answerAsk, close, documentAsks, listIssueAsks, margin, queryClient, user, write } =
    renderAnswerRemoval();
  const earlier = Promise.withResolvers<IssueAskRow[]>();
  const refresh = Promise.withResolvers<IssueAskRow[]>();
  const earlierRows = [{ ...staleRow, question: "Approve the Friday release?" }, otherRow];
  listIssueAsks.mockReturnValueOnce(earlier.promise).mockReturnValueOnce(refresh.promise);
  const shownAsk = () => margin.queryByTestId(`ask-${unanchoredAsk.id}`);
  try {
    const card = await margin.findByTestId(`ask-${unanchoredAsk.id}`);
    expect(card).toBeVisible();
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    await act(async () => {
      void queryClient.refetchQueries({ exact: true, queryKey: documentAsks });
    });
    await waitFor(() => expect(listIssueAsks.mock.calls).toEqual([scopedCall]));

    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => write.resolve(answeredAsk));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(listIssueAsks.mock.calls).toEqual([scopedCall]);

    await act(async () => earlier.resolve(earlierRows));
    await waitFor(() => expect(listIssueAsks.mock.calls).toEqual([scopedCall, scopedCall]));
    await act(nextFrame);
    expect(queryClient.getQueryData<IssueAskRow[]>(documentAsks)).toEqual(earlierRows);
    expect(shownAsk()).toBeNull();

    await act(async () => refresh.reject(new Error("Ask lists unavailable")));
    const alert = await margin.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load this document's asks.");
    expect(queryClient.getQueryData<IssueAskRow[]>(documentAsks)).toEqual(earlierRows);
    expect(shownAsk()).toBeNull();

    const cache = queryClient.getMutationCache();
    const [answer] = cache.findAll({
      exact: true,
      mutationKey: ["outstanding-answer"],
      status: "success",
    });
    if (answer === undefined) throw new Error("The answer has not succeeded");
    await act(async () => {
      cache.remove(answer);
      await nextFrame();
    });
    expect(cache.getAll()).not.toContain(answer);
    expect(await margin.findByTestId(`ask-${anchoredAsk.id}`)).toBeVisible();
    expect(shownAsk()).toBeNull();

    await user.click(margin.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(alert).not.toBeInTheDocument());
    expect(listIssueAsks.mock.calls).toEqual([scopedCall, scopedCall, scopedCall]);
    expect(queryClient.getQueryData<IssueAskRow[]>(documentAsks)).toEqual([otherRow]);
    expect(shownAsk()).toBeNull();
  } finally {
    earlier.resolve(earlierRows);
    refresh.resolve([otherRow]);
    close();
  }
});
