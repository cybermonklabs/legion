import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { IssueClaim, IssueClaimHolderState, IssueDetails, Message } from "@legion/contracts";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { realClock } from "../../__tests__/fake-clock";
import { lateEndings } from "../../__tests__/late-endings";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { longFilesResponse } from "../../__tests__/search-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { messageDeliveryFields, momentOnPage } from "../agents/delivery-fixture";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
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
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly createMessage: Mock<typeof api.createMessage>;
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
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "sent" }],
  } as Message);
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as Message);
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
    createAgentMessage,
    createMessage,
    queryClient,
    restore: () => {
      for (const stub of [
        search,
        longFiles,
        getIssue,
        listAgentStates,
        createAgentMessage,
        createMessage,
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
    expect(bar.createAgentMessage).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test(`${offerLabel} hands the focus on at its press`, async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  const answer = Promise.withResolvers<Message>();
  bar.createAgentMessage.mockImplementation(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await typeWords(user);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("option", { name: offerLabel })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Search" }));
    await act(async () => {
      answer.resolve({ deliveries: [{ delivery: "aside", state: "sent" }] } as Message);
    });
    await screen.findByTestId("search-send-to-agent-said");
  } finally {
    stopFixup();
    bar.restore();
  }
});

test("approving sends one message naming the issue and the words, and the bar says it was sent", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalled());
    expect(bar.createAgentMessage.mock.calls[0]?.[0]).toBe(session);
    expect(bar.createAgentMessage.mock.calls[0]?.[1]).toEqual({
      body: `${issueKey}: ${words}`,
      delivery: "aside",
    });
    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toContain(
        `the agent on ${issueKey}`
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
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
      ...messageDeliveryFields(),
      attempt: 1,
      created_at: at,
      delivery: "aside",
      envelope_id: null,
      error: null,
      message_id: "message-one",
      reply_id: null,
      session_id: "",
      state: "pending",
    } as const;
    const message: Message = {
      ...messageCorrectionFields(),
      author: { id: "alice", kind: "user" },
      body: `${issueKey}: ${words}`,
      broadcast_id: null,
      created_at: at,
      deliveries: [pending],
      id: pending.message_id,
      in_reply_to: null,
      issue_key: null,
      reply_block: null,
      target: `session:${session}`,
    };
    const getMessage = spyOn(api, "getMessageThread").mockResolvedValue({ message, replies: [] });
    bar.createAgentMessage.mockResolvedValue(message);
    try {
      await typeWords(user);
      await user.click(await screen.findByText(offerLabel));

      const outcome = await screen.findByTestId("search-send-to-agent-said");
      expect(outcome.textContent).toContain("On its way");
      expect(screen.queryByText(offerLabel)).toBeNull();
      await waitFor(() => expect(getMessage).toHaveBeenCalledWith(message.id));
      getMessage.mockResolvedValue({
        message: {
          ...message,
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
              actor: message.author,
              created_at: at,
              id: 1,
              issue_key: null,
              notify: false,
              payload: {
                attempt: 1,
                delivery: "aside",
                ...(error === null ? {} : { error }),
                message_id: message.id,
                session_id: session,
                state,
                target: message.target ?? undefined,
                title: "Implementer",
              },
              seq: 0,
              type: "message.delivery",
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
      expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
    } finally {
      getMessage.mockRestore();
      bar.restore();
    }
  }
);

test("a send the listener queued for a session that has stopped says so, and is not offered again", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  bar.createAgentMessage.mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "queued" }],
  } as Message);
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toMatch(
        /^Queued: .+ is stopped; it gets the message if it runs again within 72 hours$/
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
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
    expect(bar.createAgentMessage).not.toHaveBeenCalled();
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

    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalled());
    expect(bar.createAgentMessage.mock.calls[0]?.[1]).toEqual({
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
      bar.createAgentMessage.mockRejectedValue(
        new NetworkError("/api/v1/agents/session-one/messages", new TypeError("Failed to fetch"))
      );
      await typeWords(user);
      const row = await waitFor(() => screen.getByText(offerLabel));
      jest.useFakeTimers();
      await userOnFakeClock().click(row);
      await end(bar.queryClient, bar.createAgentMessage);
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
      issueMessages: bar.createMessage.mock.calls.length,
      offered,
      sent: bar.createAgentMessage.mock.calls.map((call) => [call[0], call[1]]),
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
