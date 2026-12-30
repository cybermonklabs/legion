import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask, IssueAskRow } from "../../api/types";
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

interface AnswerOut {
  readonly needsYou: () => Element | null;
  readonly landOldIssueAsks: () => Promise<void>;
  readonly editOldIssueAsks: () => Promise<void>;
  readonly land: () => Promise<void>;
  readonly landDocumentAsks: () => Promise<void>;
  readonly failAskRefreshes: () => Promise<void>;
  readonly expireAnswer: () => Promise<void>;
  readonly issueReadOut: () => boolean;
}

async function onAnswerOut(
  body: (out: AnswerOut) => Promise<void>,
  { holdIssueReadBeforeAnswer = false } = {}
) {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  const issueAsks = issueAsksQuery(issue.key).queryKey;
  const staleRow: IssueAskRow = { ...unanchoredAsk, last_reply: null };
  queryClient.setQueryData(issueAsks, [staleRow]);
  await queryClient.invalidateQueries({ exact: true, queryKey: issueAsks, refetchType: "none" });
  const documentAsks = issueDocumentAsksQuery(issue.key, issue.primary_artifact_id).queryKey;
  queryClient.setQueryData(documentAsks, [staleRow]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: unanchoredAsk,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  });
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listed = Promise.withResolvers<IssueAskRow[]>();
  const listedForDocument = Promise.withResolvers<IssueAskRow[]>();
  const freshIssueAsks = Promise.withResolvers<IssueAskRow[]>();
  let issueReads = 0;
  const listIssueAsks = spyOn(api, "listIssueAsks").mockImplementation((_key, _state, document) => {
    if (document !== undefined) return listedForDocument.promise;
    issueReads += 1;
    return issueReads === 1 ? listed.promise : freshIssueAsks.promise;
  });
  const held = Promise.withResolvers<Ask>();
  const answerAsk = spyOn(api, "answerAsk").mockReturnValue(held.promise);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const needsYou = () =>
    document.querySelector(
      `[data-margin-item="${unanchoredAsk.id}"][data-margin-section="needs-you"]`
    );
  try {
    const card = await waitFor(() => {
      const found = needsYou();
      if (!(found instanceof HTMLElement)) throw new Error("no Needs you card");
      return found;
    });
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    if (holdIssueReadBeforeAnswer) {
      await user.click(within(view.container).getByRole("tab", { name: "Comments" }));
      await waitFor(() => expect(issueReads).toBe(1));
    }
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalled());
    await body({
      land: async () => {
        held.resolve(answeredAsk);
        await waitFor(() => expect(queryClient.isMutating()).toBe(0));
      },
      landOldIssueAsks: async () => {
        const updates = queryClient.getQueryState(issueAsks)?.dataUpdateCount ?? 0;
        listed.resolve([staleRow]);
        await waitFor(() =>
          expect(queryClient.getQueryState(issueAsks)?.dataUpdateCount).toBeGreaterThan(updates)
        );
        expect(queryClient.getQueryData<IssueAskRow[]>(issueAsks)).toEqual([staleRow]);
      },
      editOldIssueAsks: async () => {
        await act(async () => {
          queryClient.setQueryData(issueAsks, [{ ...staleRow, question: "Release on Friday?" }]);
          await nextFrame();
        });
      },
      landDocumentAsks: async () => {
        listedForDocument.resolve([]);
        await waitFor(() => expect(queryClient.getQueryData<Ask[]>(documentAsks)).toEqual([]));
      },
      failAskRefreshes: async () => {
        await waitFor(() => expect(issueReads).toBeGreaterThan(1));
        const error = new Error("Ask lists unavailable");
        listIssueAsks.mockRejectedValue(error);
        await act(async () => {
          freshIssueAsks.reject(error);
          await queryClient.refetchQueries({ exact: true, queryKey: documentAsks });
          await nextFrame();
        });
        expect(queryClient.getQueryState(issueAsks)?.error).toBe(error);
        expect(queryClient.getQueryState(documentAsks)?.error).toBe(error);
        expect(queryClient.getQueryData<IssueAskRow[]>(issueAsks)).toEqual([staleRow]);
        expect(queryClient.getQueryData<IssueAskRow[]>(documentAsks)).toEqual([]);
      },
      expireAnswer: async () => {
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
      },
      issueReadOut: () => issueReads > 0,
      needsYou,
    });
  } finally {
    held.resolve(answeredAsk);
    listed.resolve([{ ...answeredAsk, last_reply: null }]);
    freshIssueAsks.resolve([{ ...answeredAsk, last_reply: null }]);
    listedForDocument.resolve([]);
    view.unmount();
    queryClient.clear();
    answerAsk.mockRestore();
    listIssueAsks.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
  }
}

test("an unanchored margin ask leaves Needs you while its answer is still out", async () => {
  await onAnswerOut(async ({ needsYou }) => {
    await waitFor(() => expect(needsYou()).toBeNull(), { timeout: 2000 });
  });
});

test("an answered margin ask stays out of Needs you while its issue's asks are read again", async () => {
  await onAnswerOut(
    async ({ land, issueReadOut, needsYou }) => {
      await waitFor(() => expect(needsYou()).toBeNull(), { timeout: 2000 });
      await land();
      await waitFor(() => expect(issueReadOut()).toBe(true));
      for (const _ of [0, 1, 2, 3]) await nextFrame();
      expect(needsYou()).toBeNull();
    },
    { holdIssueReadBeforeAnswer: true }
  );
});

test("an answered margin ask stays out of Needs you when only the older read of every ask still holds it open", async () => {
  await onAnswerOut(
    async ({
      editOldIssueAsks,
      issueReadOut,
      land,
      landDocumentAsks,
      landOldIssueAsks,
      needsYou,
    }) => {
      await waitFor(() => expect(needsYou()).toBeNull());
      await waitFor(() => expect(issueReadOut()).toBe(true));
      await land();
      await nextFrame();
      await landDocumentAsks();
      for (const _ of [0, 1, 2, 3]) await nextFrame();
      expect(needsYou()).toBeNull();
      await landOldIssueAsks();
      for (const _ of [0, 1, 2, 3]) await nextFrame();
      expect(needsYou()).toBeNull();
      await editOldIssueAsks();
      expect(needsYou()).toBeNull();
    },
    { holdIssueReadBeforeAnswer: true }
  );
});

test("an old issue list cannot restore an answered card after refreshes fail and the answer mutation expires", async () => {
  await onAnswerOut(
    async ({
      expireAnswer,
      failAskRefreshes,
      land,
      landDocumentAsks,
      landOldIssueAsks,
      needsYou,
    }) => {
      await land();
      await landDocumentAsks();
      await landOldIssueAsks();
      await failAskRefreshes();
      expect(needsYou()).toBeNull();
      await expireAnswer();
      expect(needsYou()).toBeNull();
    },
    { holdIssueReadBeforeAnswer: true }
  );
});
