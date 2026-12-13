import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Ask, IssueAskRow } from "../../api/types";
import { conversationCommentsQuery } from "../conversation/conversation-comments";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import { MarginProvider } from "./margin-context";
import { anchoredAsk, issue, marginCommentPages } from "./margin-fixture";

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
  /** The ask's card in the margin's Needs you, or null. */
  readonly needsYou: () => Element | null;
  /** Lands the answer and waits until the margin has handled its landing. */
  readonly land: () => Promise<void>;
  /** Whether the issue's asks were read again since the margin drew. */
  readonly listedAgain: () => boolean;
}

/**
 * Draws the margin of `issue`, whose one open ask is `unanchoredAsk`, answers it from Needs you
 * with Dispatch holding the answer back, and runs `body` while that answer is out. Each read of
 * the issue's asks after the first draw waits until the row ends, so the row sees what the margin
 * holds while that read is out.
 */
async function onAnswerOut(body: (out: AnswerOut) => Promise<void>) {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["asks", issue.key], [unanchoredAsk]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(conversationCommentsQuery(issue.key).queryKey, marginCommentPages([]));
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
  const listIssueAsks = spyOn(api, "listIssueAsks").mockReturnValue(listed.promise);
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
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalled());
    await body({
      land: async () => {
        held.resolve(answeredAsk);
        await waitFor(() => expect(queryClient.isMutating()).toBe(0));
      },
      listedAgain: () => listIssueAsks.mock.calls.length > 0,
      needsYou,
    });
  } finally {
    held.resolve(answeredAsk);
    listed.resolve([{ ...answeredAsk, last_reply: null }]);
    view.unmount();
    answerAsk.mockRestore();
    listIssueAsks.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
  }
}

// An issue-level ask answered from the margin's Needs you leaves that list as the answer goes
// out, before Dispatch answers, even with no RUM configured.
test("an unanchored margin ask leaves Needs you while its answer is still out", async () => {
  await onAnswerOut(async ({ needsYou }) => {
    await waitFor(() => expect(needsYou()).toBeNull(), { timeout: 2000 });
  });
});

// The landing reads the issue's asks again; until that read answers, the margin draws the ask as
// the answer's landing gave it, not as the open ask its list held before the press.
test("an answered margin ask stays out of Needs you while its issue's asks are read again", async () => {
  await onAnswerOut(async ({ land, listedAgain, needsYou }) => {
    await waitFor(() => expect(needsYou()).toBeNull(), { timeout: 2000 });
    await land();
    await waitFor(() => expect(listedAgain()).toBe(true));
    for (const _ of [0, 1, 2, 3]) await nextFrame();
    expect(needsYou()).toBeNull();
  });
});
