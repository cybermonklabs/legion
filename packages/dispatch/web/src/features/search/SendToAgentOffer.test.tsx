import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  CommentWithTrees,
  IssueClaim,
  IssueClaimHolderState,
  IssueDetails,
} from "@legion/contracts";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { lateEndings } from "../../__tests__/late-endings";
import { longFilesResponse } from "../../__tests__/search-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { momentOnPage } from "../agents/delivery-fixture";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ShellSearch } from "../shell/ShellDialogs";
import { stoppedWriteNote } from "../writes/keyed-write";
import { SEND_TO_AGENT_OPTION_ID } from "./SendToAgentOffer";
import { searchAnswer } from "./search-fixture";
import { optionId } from "./search-model";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const words = "find out why the rota is empty and write it up";
const session = "session-one";
const issueKey = "CORE-7";

function oneHit() {
  return searchAnswer([
    {
      href: `/issues/${issueKey}`,
      id: issueKey,
      kind: "issue",
      owner: { key: issueKey, kind: "issue", status: "in_progress", title: "The rota" },
      rank: 1,
      snippet: "The <mark>rota</mark> is empty.",
    },
  ]);
}

const sessionClaim: IssueClaim = {
  actor: { id: session, kind: "session", origin: { session_title: "Implementer" } },
  at: "2026-11-07T06:00:00Z",
};

function issueDetails(
  claim: IssueClaim | null,
  holderState: IssueClaimHolderState | null
): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-07T05:00:00Z",
    created_by: { id: "alice", kind: "user" },
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: holderState,
    key: issueKey,
    labels: [],
    last_seen: null,
    last_seq: 1,
    number: 7,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: "artifact-1",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: null,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "in_progress",
    takeable_at: null,
    title: "The rota",
    updated_at: "2026-11-07T06:00:00Z",
    verification_artifact_id: "",
  };
}

const ANSWER_CARD_KEY = userPreferenceStorageKey("alice", "search.answer-card");

interface Stubs {
  readonly createComment: Mock<typeof api.createComment>;
  readonly createDirectPost: Mock<typeof api.createDirectPost>;
  readonly queryClient: QueryClient;
  readonly restore: () => void;
  readonly search: Mock<typeof api.search>;
}

interface BarOptions {
  readonly answerCard?: "off" | "on";
  readonly issueCached?: boolean;
}

function openBar(
  claim: IssueClaim | null,
  holderState: IssueClaimHolderState | null,
  { answerCard, issueCached = false }: BarOptions = {}
): Stubs {
  const search = spyOn(api, "search").mockResolvedValue(oneHit());
  const longFiles = spyOn(api, "searchLongFiles").mockResolvedValue(longFilesResponse());
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueDetails(claim, holderState));
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(new Error("no registry"));
  const createDirectPost = spyOn(api, "createDirectPost").mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "sent" }],
  } as CommentWithTrees);
  const createComment = spyOn(api, "createComment").mockResolvedValue({} as CommentWithTrees);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_change: false,
    model_configured: false,
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (answerCard !== undefined) {
    window.localStorage.setItem(ANSWER_CARD_KEY, answerCard);
    queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
    queryClient.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
  }
  if (issueCached) {
    queryClient.setQueryData(issueQuery(issueKey).queryKey, issueDetails(claim, holderState));
  }
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${issueKey}`]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ShellSearch onClose={() => {}} open />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    createComment,
    createDirectPost,
    queryClient,
    restore: () => {
      for (const stub of [
        search,
        longFiles,
        getIssue,
        listAgentStates,
        createComment,
        createDirectPost,
        capability,
      ]) {
        stub.mockRestore();
      }
      view.unmount();
      queryClient.clear();
      if (answerCard !== undefined) window.localStorage.removeItem(ANSWER_CARD_KEY);
    },
    search,
  };
}

async function typeWords(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.paste(words);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
}

function placeCaretInBlock(text: string): { readonly chip: string; readonly remove: () => void } {
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "b-1");
  block.textContent = text;
  editable.append(block);
  document.body.append(editable);
  editable.focus();
  const range = document.createRange();
  range.setStart(block.firstChild ?? block, 0);
  range.collapse(true);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  return { chip: `the block “${text}”`, remove: () => editable.remove() };
}

async function pressOnBox(user: UserEvent, key: string): Promise<void> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.keyboard(`{${key}}`);
}

const offerLabel = `Send this to the agent on ${issueKey}`;

test("offers the words to the agent holding the claim, and sends nothing until the row is pressed", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await typeWords(user);
    await waitFor(() => expect(screen.getByText(offerLabel)).toBeDefined());
    expect(bar.createDirectPost).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test(`${offerLabel} hands the focus on at its press`, async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  const answer = Promise.withResolvers<CommentWithTrees>();
  bar.createDirectPost.mockImplementation(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await typeWords(user);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await waitFor(() => expect(bar.createDirectPost).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("option", { name: offerLabel })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Search" }));
    await act(async () => {
      answer.resolve({ deliveries: [{ delivery: "aside", state: "sent" }] } as CommentWithTrees);
    });
    await screen.findByTestId("search-send-to-agent-said");
  } finally {
    stopFixup();
    bar.restore();
  }
});

test("approving sends one direct post naming the issue and the words, and the bar says it was sent", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() => expect(bar.createDirectPost).toHaveBeenCalled());
    expect(bar.createDirectPost.mock.calls[0]?.[0]).toBe(session);
    expect(bar.createDirectPost.mock.calls[0]?.[1]).toEqual({
      body: `${issueKey}: ${words}`,
      delivery: "aside",
    });
    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toContain(
        `the agent on ${issueKey}`
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createDirectPost).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test.each([
  ["sent", "Sent to", null],
  ["queued", "Queued:", null],
  ["failed", "Could not send it", "The session no longer accepts Aside."],
] as const)(
  "a pending send shows its %s settlement when the delivery event arrives",
  async (state, text, error) => {
    const user = userEvent.setup();
    const bar = openBar(sessionClaim, "live");
    const at = new Date().toISOString();
    const pending = {
      attempt: 1,
      comment_id: "comment-one",
      created_at: at,
      delivery: "aside",
      duplicate: false,
      envelope_id: null,
      error: null,
      reply_id: null,
      resolve_error: null,
      session_id: "",
      state: "pending",
      target: `session:${session}`,
    } as const;
    const comment: CommentWithTrees = {
      ...commentDeliveryFields(),
      anchor: null,
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: `${issueKey}: ${words}`,
      created_at: at,
      deliveries: [pending],
      direct_session_id: session,
      edited_at: null,
      id: pending.comment_id,
      issue_key: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    };
    const getComment = spyOn(api, "getComment").mockResolvedValue({ comment, replies: [] });
    bar.createDirectPost.mockResolvedValue(comment);
    try {
      await typeWords(user);
      await user.click(await screen.findByText(offerLabel));

      const outcome = await screen.findByTestId("search-send-to-agent-said");
      expect(outcome.textContent).toContain("On its way");
      expect(screen.queryByText(offerLabel)).toBeNull();
      await waitFor(() => expect(getComment).toHaveBeenCalledWith(comment.id));
      getComment.mockResolvedValue({
        comment: {
          ...comment,
          deliveries: [
            {
              ...pending,
              envelope_id: state === "failed" ? null : "envelope-one",
              error,
              ...(error === null
                ? {}
                : { first_tried_at: "2026-12-27T10:02:30Z", stopped_at: "2026-12-27T10:02:42Z" }),
              session_id: session,
              state,
            },
          ],
        },
        replies: [],
      });
      act(() => {
        refreshQueries(
          bar.queryClient,
          eventRefreshTargets(
            {
              actor: comment.author,
              created_at: at,
              id: 1,
              issue_key: null,
              notify: false,
              payload: {
                attempt: 1,
                delivery: "aside",
                ...(error === null ? {} : { error }),
                comment_id: comment.id,
                session_id: session,
                state,
                target: pending.target,
                reply_id: null,
              },
              seq: 0,
              type: "comment.delivery",
            },
            "alice"
          )
        );
      });
      await waitFor(() =>
        expect(screen.getByTestId("search-send-to-agent-said").textContent).toContain(text)
      );
      if (error !== null) {
        expect(screen.getByRole("alert").textContent).toEndWith(
          `: ${error} Dispatch tried at ${momentOnPage("2026-12-27T10:02:30Z")} and gave up within a minute.`
        );
      }
      expect(bar.createDirectPost).toHaveBeenCalledTimes(1);
    } finally {
      getComment.mockRestore();
      bar.restore();
    }
  }
);

test("a send the listener queued for a session that has stopped says so, and is not offered again", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  bar.createDirectPost.mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "queued" }],
  } as CommentWithTrees);
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toMatch(
        /^Queued: .+ is stopped; it gets the message if it runs again within 72 hours$/
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createDirectPost).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test("the row is absent with no claim, a person's claim, a holder that stopped, or no registry", async () => {
  const user = userEvent.setup();
  const absent: [string, IssueClaim | null, IssueClaimHolderState | null][] = [
    ["no claim at all", null, null],
    [
      "a person's claim",
      { actor: { id: "alice", kind: "user" }, at: "2026-11-07T06:00:00Z" },
      null,
    ],
    ["a holder that stopped", sessionClaim, "gone"],
    ["a holder that stopped answering", sessionClaim, "unresponsive"],
    ["a registry nothing could read", sessionClaim, null],
  ];
  for (const [what, claim, holderState] of absent) {
    const bar = openBar(claim, holderState);
    try {
      await typeWords(user);
      expect(screen.queryByText(offerLabel), what).toBeNull();
    } finally {
      bar.restore();
    }
  }
});

test("Backspace widens the chip to the project, which no agent holds, so the row goes with it", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await pressOnBox(user, "Backspace");
    await typeWords(user);

    expect(screen.getByTestId("search-scope").textContent).toContain("the project CORE");
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createDirectPost).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Tab narrows the chip to the block, and the message names that block before the words", async () => {
  const block = placeCaretInBlock("The sextant sights the horizon.");
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await pressOnBox(user, "Tab");
    await typeWords(user);

    expect(screen.getByTestId("search-scope").textContent).toContain(block.chip);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() => expect(bar.createDirectPost).toHaveBeenCalled());
    expect(bar.createDirectPost.mock.calls[0]?.[1]).toEqual({
      body: `${issueKey}, ${block.chip}: ${words}`,
      delivery: "aside",
    });
  } finally {
    bar.restore();
    block.remove();
  }
});

test.each(lateEndings)(
  "a send %s says it may have been sent, not that it could not be",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const bar = openBar(sessionClaim, "live");
    try {
      bar.createDirectPost.mockRejectedValue(
        new NetworkError("/api/v2/agents/session-one/comments", new TypeError("Failed to fetch"))
      );
      await typeWords(user);
      const row = await waitFor(() => screen.getByText(offerLabel));
      jest.useFakeTimers();
      await userOnFakeClock().click(row);
      await end(bar.queryClient, bar.createDirectPost);
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toBe(
        stoppedWriteNote(`your message to the agent on ${issueKey}`, "sent", {
          anew: "Pressing Send this to the agent again sends it as a new message.",
          stopped,
        })
      );
    } finally {
      realClock();
      bar.restore();
    }
  }
);

const hitOption = optionId(oneHit().items?.[0] as SearchResult);

async function pressTheLastRow(answerCard: "off" | "on") {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live", { answerCard, issueCached: true });
  try {
    await typeWords(user);
    await waitFor(() => {
      expect(bar.search.mock.calls.length).toBeGreaterThanOrEqual(2);
      expect(screen.getAllByRole("option").map((option) => option.id)).toContain(hitOption);
    });
    const offered = screen
      .getAllByRole("option")
      .some((option) => option.id === SEND_TO_AGENT_OPTION_ID);
    await user.keyboard("{ArrowUp}");
    const chosen = screen
      .getByRole("combobox", { name: "Search" })
      .getAttribute("aria-activedescendant");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(screen.queryByText(`Sending to the agent on ${issueKey}…`)).toBeNull()
    );
    return {
      chosen,
      issueMessages: bar.createComment.mock.calls.length,
      offered,
      sent: bar.createDirectPost.mock.calls.map((call) => [call[0], call[1]]),
    };
  } finally {
    bar.restore();
  }
}

test("with the answer card preview off, the bar offers the row, and ArrowUp then Enter sends the words, as on main", async () => {
  expect(await pressTheLastRow("off")).toEqual({
    chosen: SEND_TO_AGENT_OPTION_ID,
    issueMessages: 0,
    offered: true,
    sent: [[session, { body: `${issueKey}: ${words}`, delivery: "aside" }]],
  });
});

test("with the answer card preview on, the bar offers no row that sends the words to the agent, and ArrowUp then Enter sends no message", async () => {
  expect(await pressTheLastRow("on")).toEqual({
    chosen: hitOption,
    issueMessages: 0,
    offered: false,
    sent: [],
  });
});
