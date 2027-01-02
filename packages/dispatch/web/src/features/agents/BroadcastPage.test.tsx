import { beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Agent,
  AuthenticatedUser,
  CommentDelivery,
  Message,
  MessageDelivery,
  UserAgentStates,
} from "@legion/contracts";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";
import type { BroadcastExclusion, BroadcastRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { holdNotifications } from "../../__tests__/commits";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { answerAgentStates } from "../../__tests__/send-answers";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { retryGuidance } from "../conversation/delivery";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { BroadcastPage } from "./BroadcastPage";
import { messageDeliveryFields, momentOnPage } from "./delivery-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const agents: Agent[] = [
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/planner",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: "planner-session",
    state: "live",
    title: "Planner",
  },
];

function attempt(overrides: Partial<MessageDelivery>): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: new Date().toISOString(),
    delivery: "steer",
    envelope_id: null,
    error: null,
    message_id: "message-1",
    reply_id: null,
    session_id: "planner-session",
    state: "pending",
    ...overrides,
  };
}

function retried(state: CommentDelivery["state"]): CommentDelivery {
  return {
    attempt: 2,
    comment_id: "message-1",
    created_at: new Date().toISOString(),
    delivery: "steer",
    duplicate: false,
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: "planner-session",
    state,
    target: "session:planner-session",
  };
}

function broadcast(deliveries: MessageDelivery[]): BroadcastRead {
  return {
    author: { id: "alice", kind: "user" },
    body: "Report status.",
    created_at: new Date().toISOString(),
    delivery: "steer",
    id: "broadcast-1",
    recipients: [
      {
        message: {
          author: { id: "alice", kind: "user" },
          body: "Report status.",
          broadcast_id: "broadcast-1",
          created_at: new Date().toISOString(),
          deliveries,
          ...messageCorrectionFields(),
          id: "message-1",
          in_reply_to: null,
          issue_key: null,
          reply_block: null,
          target: "session:planner-session",
        },
        replies: [],
        session_id: "planner-session",
      },
    ],
  };
}

function renderBroadcast(
  read: BroadcastRead,
  state?: { excluded: readonly BroadcastExclusion[] },
  agentState: UserAgentStates = {},
  listed: Agent[] = agents,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const alice: AuthenticatedUser = { event_head: "0", kind: "user", login: "alice" };
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue(alice);
  queryClient.setQueryData(whoAmIQuery().queryKey, alice);
  const getBroadcast = spyOn(api, "getBroadcast").mockResolvedValue(read);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue(listed);
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockResolvedValue(
    retried("sent")
  );
  const getMyAgentState = spyOn(api, "getMyAgentState").mockResolvedValue(agentState);
  const putAgentState = answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  const view = render(
    <MemoryRouter initialEntries={[{ pathname: "/agents/broadcasts/broadcast-1", state }]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          {}
          <Route
            element={
              <main>
                <BroadcastPage />
              </main>
            }
            path="/agents/broadcasts/:id"
          />
        </Routes>
        <Link to="/agents/broadcasts/broadcast-2">Another broadcast</Link>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    createCommentDelivery,
    getBroadcast,
    putAgentState,
    queryClient,
    restore: () => {
      putAgentState.mockRestore();
      getMyAgentState.mockRestore();
      createCommentDelivery.mockRestore();
      listAgents.mockRestore();
      getBroadcast.mockRestore();
      whoAmI.mockRestore();
    },
    view,
  };
}

function threadMessage(id: string, author: Message["author"], body: string): Message {
  return {
    author,
    body,
    broadcast_id: null,
    created_at: new Date().toISOString(),
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: "message-1",
    issue_key: null,
    reply_block: null,
    target: null,
  };
}

function answeredBroadcast(): BroadcastRead {
  const read = broadcast([attempt({ envelope_id: "e1", state: "sent" })]);
  const [recipient] = read.recipients ?? [];
  if (recipient === undefined) throw new Error("the fixture has no recipient");
  const session = { id: "planner-session", kind: "session" } as const;
  return {
    ...read,
    recipients: [
      {
        ...recipient,
        replies: [
          threadMessage("answer-1", session, "Standing down."),
          threadMessage("follow-up", { id: "alice", kind: "user" }, "And the build?"),
          threadMessage("answer-2", session, "Green."),
        ],
      },
    ],
  };
}

test("opening a broadcast marks the recipient's answers read by id, and only the session's own", async () => {
  const page = renderBroadcast(answeredBroadcast(), undefined, {
    "planner-session": { unread_replies: 2 },
  });
  try {
    await waitFor(() =>
      expect(page.putAgentState).toHaveBeenCalledWith(
        "planner-session",
        { read_replies: ["answer-1", "answer-2"] },
        expect.objectContaining({ key: expect.any(String) })
      )
    );
    expect(page.putAgentState).toHaveBeenCalledTimes(1);
  } finally {
    page.view.unmount();
    page.restore();
  }
});

const reviewerLeftOut = {
  excluded: [
    { reason: "does not advertise btw", session_id: "reviewer-session", title: "Reviewer" },
  ],
} satisfies { excluded: BroadcastExclusion[] };

const leftOutLine = (_: string, element: Element | null) =>
  element?.textContent === "Excluded: Reviewer (does not advertise btw). Nothing was sent to them.";

test("a broadcast page keeps the server exclusion reason as written", async () => {
  const page = renderBroadcast(broadcast([attempt({ state: "sent" })]), reviewerLeftOut);
  try {
    expect(await screen.findByText(leftOutLine)).toBeTruthy();
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a broadcast page does not tell another person whom its sender's broadcast left out", async () => {
  const sentByCarol = {
    ...broadcast([attempt({ state: "sent" })]),
    author: { id: "carol", kind: "user" },
  } satisfies BroadcastRead;
  const page = renderBroadcast(sentByCarol, reviewerLeftOut);
  try {
    await screen.findByRole("heading", { name: "Broadcast to 1 agent" });
    expect(screen.queryByText(leftOutLine)).toBeNull();
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a recipient whose send is still outstanding offers no retry at all", async () => {
  const page = renderBroadcast(broadcast([attempt({})]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(within(row).getByText(wholeText("Sending to Planner (Send)"))).toBeTruthy();
    expect(
      within(row)
        .queryAllByRole("button")
        .map((button) => button.textContent)
    ).toEqual([]);
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a pending attempt nobody is carrying offers a same-mode retry and no mode change", async () => {
  const stranded = attempt({ created_at: new Date(Date.now() - 5 * 60_000).toISOString() });
  const page = renderBroadcast(broadcast([stranded]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    const buttons = within(row)
      .getAllByRole("button")
      .map((button) => button.textContent);
    expect(buttons).toEqual(["Retry"]);
    expect(
      within(row).getByText(
        (_, element) =>
          element?.textContent ===
          `Nobody is carrying this send. Retry uses Send again. ${retryGuidance}`
      )
    ).toBeTruthy();
    const user = userEvent.setup();
    await user.click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(page.createCommentDelivery).toHaveBeenCalledWith(
        "message-1",
        "session:planner-session",
        "steer",
        keyedAttempt
      )
    );
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a stranded recipient's Retry says so and keeps the keyboard focus while its retry is out, a second press sends nothing, and a refusal gives its words back", async () => {
  const user = userEvent.setup();
  const stranded = attempt({ created_at: new Date(Date.now() - 5 * 60_000).toISOString() });
  const page = renderBroadcast(broadcast([stranded]));
  const refused = Promise.withResolvers<CommentDelivery>();
  const delivered = Promise.withResolvers<CommentDelivery>();
  page.createCommentDelivery
    .mockImplementationOnce(() => refused.promise)
    .mockImplementation(() => delivered.promise);
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    const retry = within(row).getByRole("button", { name: "Retry" });
    await pressHeld(user, retry, {
      busy: { words: "Retrying…" },
      name: "Retry",
      sent: () => page.createCommentDelivery.mock.calls.length,
    });
    expect(retry).toBeEnabled();
    expect(retry).toHaveAttribute("aria-busy", "true");
    await act(async () => refused.reject(new ApiError(409, { error: "Planner is gone." })));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
    expectWords(retry, { words: "Retry" });

    await user.click(retry);
    await waitFor(() => expect(page.createCommentDelivery).toHaveBeenCalledTimes(2));
    expect(retry).toHaveAttribute("aria-disabled", "true");
    await act(async () => delivered.resolve(retried("sent")));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a failed attempt offers the same-mode retry and the mode changes", async () => {
  const failed = attempt({
    error: NO_LIVE_SESSION,
    first_tried_at: "2026-12-27T10:02:30Z",
    state: "failed",
    stopped_at: "2026-12-27T10:02:42Z",
  });
  const page = renderBroadcast(broadcast([failed]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(row.textContent).toContain(
      `Failed: ${NO_LIVE_SESSION}. Dispatch tried at ${momentOnPage("2026-12-27T10:02:30Z")} and gave up within a minute.`
    );
    const buttons = within(row)
      .getAllByRole("button")
      .map((button) => button.textContent);
    expect(buttons).toEqual(["Retry", "Use Aside instead", "Use BTW instead"]);
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a recipient that took the message as its turn is offered no retry once its attempt failed", async () => {
  const taken = attempt({
    accepted_as: "user_turn",
    created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    envelope_id: null,
    error: "listener closed",
    state: "failed",
  });
  const page = renderBroadcast(broadcast([taken]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(row.textContent).toContain(
      "Accepted as a turn of the live conversation. The attempt failed: listener closed"
    );
    expect(within(row).queryByText(/deliver it twice/)).not.toBeInTheDocument();
    expect(within(row).queryAllByRole("button")).toHaveLength(0);
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test.each([
  ["Retry", "steer", "failed"],
  ["Use Aside instead", "steer", "failed"],
  ["Use BTW instead", "steer", "failed"],
  ["Use Send instead", "btw", "failed"],
  ["Retry", "steer", "pending"],
] as const)("%s: %s %s hands the focus on once its write lands", async (label, delivery, state) => {
  const user = userEvent.setup();
  const first = attempt({
    created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    delivery,
    error: state === "failed" ? "no live session" : null,
    state,
  });
  const page = renderBroadcast(broadcast([first]));
  const read = Promise.withResolvers<BroadcastRead>();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const button = await screen.findByRole("button", { name: label });
    page.getBroadcast.mockImplementation(() => read.promise);
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(page.getBroadcast).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(button);

    const refresh = holdNotifications();
    try {
      await act(async () => {
        read.resolve(broadcast([first, attempt({ attempt: 2, envelope_id: "e2", state: "sent" })]));
      });
      await afterFrameAndTasks();
      refresh.tell();
      await waitFor(() => expect(button).not.toBeInTheDocument());
    } finally {
      refresh.tell();
    }
    await afterFrameAndTasks();
    expect(screen.getAllByRole("link", { name: "Planner" }).at(-1)).toHaveFocus();
  } finally {
    stopFixup();
    page.view.unmount();
    page.restore();
  }
});

test("Retry hands the focus on when an earlier read of the broadcast was paused at its landing", async () => {
  const user = userEvent.setup();
  const first = attempt({ error: "no live session", state: "failed" });
  const page = renderBroadcast(
    broadcast([first]),
    undefined,
    {},
    agents,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const button = await screen.findByRole("button", { name: "Retry" });
    act(() => button.focus());
    await pauseRead(page.queryClient, ["broadcast", "broadcast-1"]);
    page.getBroadcast.mockResolvedValue(
      broadcast([first, attempt({ attempt: 2, envelope_id: "e2", state: "sent" })])
    );
    await user.keyboard("{Enter}");
    await waitFor(() => expect(page.createCommentDelivery).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(button).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(button).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getAllByRole("link", { name: "Planner" }).at(-1)).toHaveFocus();
  } finally {
    resumeReads();
    stopFixup();
    page.view.unmount();
    page.restore();
  }
});

test("a failed attempt's retry row holds a mode the recipient does not take, and says why", async () => {
  const failed = attempt({ error: NO_LIVE_SESSION, state: "failed" });
  const page = renderBroadcast(broadcast([failed]), undefined, {}, [
    { ...(agents[0] as Agent), capabilities: ["aside", "steer"] },
  ]);
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    const reason = "Planner does not support BTW.";
    const refused = within(row).getByRole<HTMLButtonElement>("button", { name: "Use BTW instead" });
    await waitFor(() => expect(heldNotDisabled(refused, "Use BTW instead")).toBe(true));
    expect(refused).toHaveAccessibleDescription(reason);
    expect(within(row).getByText(wholeText(reason))).toBeTruthy();
    expect(within(row).getByRole("button", { name: "Retry" })).not.toHaveAttribute("aria-disabled");
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("a delivered recipient offers nothing", async () => {
  const page = renderBroadcast(broadcast([attempt({ envelope_id: "e1", state: "sent" })]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(within(row).getByText(wholeText("Sent to Planner (Send)"))).toBeTruthy();
    const heading = within(row).getByRole("heading", { level: 3 });
    const recipient = heading.querySelector('[data-agent-name="planner-session"]');
    expect(recipient?.getAttribute("data-agent-state")).toBe("running");
    expect(within(heading).getByRole("link", { name: "Planner" })).toHaveAttribute(
      "href",
      "/agents/planner-session/live"
    );
    expect(
      within(row)
        .queryAllByRole("button")
        .map((button) => button.textContent)
    ).toEqual([]);
  } finally {
    page.view.unmount();
    page.restore();
  }
});

// If this test fails because it is brittle, delete it.
test("the broadcast's body and a recipient's answer render as Markdown blocks, lists included", async () => {
  const read = answeredBroadcast();
  const session = { id: "planner-session", kind: "session" } as const;
  const listed: BroadcastRead = {
    ...read,
    body: "Three things:\n\n1. **Stop** the deploy\n2. Check `deploy.yml`",
    recipients: (read.recipients ?? []).map((recipient) => ({
      ...recipient,
      replies: [threadMessage("answer-1", session, "Done:\n\n- stopped\n- *green*")],
    })),
  };
  const page = renderBroadcast(listed);
  try {
    const heading = await screen.findByRole("heading", { name: "Broadcast to 1 agent" });
    const header = heading.closest("header");
    if (header === null) throw new Error("the broadcast has no header");
    await waitFor(() =>
      expect(Array.from(header.querySelectorAll("ol > li"), (item) => item.textContent)).toEqual([
        "Stop the deploy",
        "Check deploy.yml",
      ])
    );
    expect(header.querySelector("ol > li > strong")?.textContent).toBe("Stop");
    expect(header.querySelector("ol > li > code")?.textContent).toBe("deploy.yml");
    expect(header.textContent).not.toContain("**");

    const row = await screen.findByRole("article", { name: "Planner" });
    await waitFor(() =>
      expect(Array.from(row.querySelectorAll("ul > li"), (item) => item.textContent)).toEqual([
        "stopped",
        "green",
      ])
    );
    expect(row.querySelector("ul > li > em")?.textContent).toBe("green");
    expect(row.textContent).not.toContain("- stopped");
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test.each([
  ["its own read", 1],
  ["a later read", 2],
] as const)(
  "Retry of a delivery hands the focus to the place of the broadcast's error when Dispatch refuses %s after it",
  async (_which, refused) => {
    const user = userEvent.setup();
    const first = attempt({ error: "no live session", state: "failed" });
    const page = renderBroadcast(
      broadcast([first]),
      undefined,
      {},
      agents,
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const retry = await screen.findByRole("button", { name: "Retry" });
      act(() => retry.focus());
      if (refused === 1) page.getBroadcast.mockRejectedValue(refusal());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(page.getBroadcast).toHaveBeenCalledTimes(2));
      if (refused === 2) {
        await afterFrameAndTasks();
        page.getBroadcast.mockRejectedValue(refusal());
        await act(() => page.queryClient.invalidateQueries({ queryKey: ["broadcast"] }));
      }
      const words = "Could not load this broadcast: You cannot read this";
      await screen.findByText(words);
      await waitFor(() => expectReplaced(words));
    } finally {
      stopFixup();
      page.view.unmount();
      page.restore();
    }
  }
);

test("Retry of a broadcast that never loaded stays, held and with the focus, while its read is out", async () => {
  const user = userEvent.setup();
  const page = renderBroadcast(
    broadcast([attempt({ state: "sent" })]),
    undefined,
    {},
    agents,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    page.getBroadcast.mockRejectedValue(noAnswer());
    await act(() => page.queryClient.resetQueries({ queryKey: ["broadcast"] }));
    const retry = within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" });
    page.getBroadcast.mockImplementation(() => new Promise<never>(() => {}));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();
    expect(retry).toHaveAttribute("aria-disabled", "true");
  } finally {
    page.view.unmount();
    page.restore();
  }
});

test("Retry of a delivery holds no Retry of the same agent in another broadcast", async () => {
  const user = userEvent.setup();
  const stranded = attempt({ created_at: new Date(Date.now() - 5 * 60_000).toISOString() });
  const first = broadcast([stranded]);
  const second: BroadcastRead = {
    ...first,
    id: "broadcast-2",
    recipients: (first.recipients ?? []).map((recipient) => ({
      ...recipient,
      message: { ...recipient.message, broadcast_id: "broadcast-2", id: "message-2" },
    })),
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["broadcast", first.id], first);
  client.setQueryData(["broadcast", second.id], second);
  const page = renderBroadcast(first, undefined, {}, agents, client);
  page.getBroadcast.mockImplementation(async (id) => (id === second.id ? second : first));
  page.createCommentDelivery.mockReturnValue(new Promise(() => {}));
  const retryOf = async (words: string) =>
    within(await screen.findByRole("article", { name: "Planner" })).findByRole("button", {
      name: words,
    });
  try {
    await user.click(await retryOf("Retry"));
    await retryOf("Retrying…");
    await user.click(screen.getByRole("link", { name: "Another broadcast" }));
    expect(await retryOf("Retry")).not.toHaveAttribute("aria-disabled");
  } finally {
    page.view.unmount();
    page.restore();
  }
});
