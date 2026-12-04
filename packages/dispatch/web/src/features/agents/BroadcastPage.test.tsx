import { beforeAll, expect, spyOn, test } from "bun:test";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { agentsPage } from "../../__tests__/fake-answers/agents";
import { asksPage } from "../../__tests__/fake-answers/asks";
import {
  type ReceivedRequest,
  received,
  serve,
  serveError,
  serveHeld,
} from "../../__tests__/fake-server";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { emptyPage } from "../../__tests__/network";
import { wholeText } from "../../__tests__/whole-text";
import { api } from "../../api/client";
import type {
  Agent,
  BroadcastExclusion,
  BroadcastRead,
  Message,
  MessageDelivery,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Sidebar } from "../sidebar/Sidebar";
import { writesOf } from "../writes/write-store";
import { BroadcastPage } from "./BroadcastPage";
import { messageDeliveryFields } from "./delivery-fixture";
import { type MarkFields, markOf, marksOf } from "./marks-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

function renderBroadcast(read: BroadcastRead, state?: { excluded: readonly BroadcastExclusion[] }) {
  const getBroadcast = spyOn(api, "getBroadcast").mockResolvedValue(read);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue(agents);
  const createMessageDelivery = spyOn(api, "createMessageDelivery").mockResolvedValue(
    attempt({ attempt: 2, state: "sent" })
  );
  const getMyAgentState = spyOn(api, "getMyAgentState").mockResolvedValue({});
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[{ pathname: "/agents/broadcasts/broadcast-1", state }]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<BroadcastPage />} path="/agents/broadcasts/:id" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    createMessageDelivery,
    restore: () => {
      getMyAgentState.mockRestore();
      createMessageDelivery.mockRestore();
      listAgents.mockRestore();
      getBroadcast.mockRestore();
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

/** A broadcast whose one recipient's thread holds two answers from the session and the viewer's
 *  own follow-up between them, its one attempt sent with `delivered` beside. */
function answeredBroadcast(delivered: Partial<MessageDelivery> = {}): BroadcastRead {
  const read = broadcast([attempt({ envelope_id: "e1", state: "sent", ...delivered })]);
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

/** Serves alice's marks of the sessions, `GET /api/v2/me/marks?kind=agent`: the fields each mark
 *  holds, by session. */
function serveAgentMarks(agentState: Readonly<Record<string, MarkFields>>): void {
  const items = Object.values(marksOf("agent", agentState));
  serve(
    "get",
    "/api/v2/me/marks",
    { ...emptyPage, items, total: items.length },
    { when: ({ query }) => query.kind === "agent" }
  );
}

/**
 * `read` at broadcast-1 beside the navigation, whose Agents entry counts the replies alice has
 * not read, as the app lays them out, with every answer Dispatch's own: the broadcast, the live
 * sessions, alice's marks of them (`agentState`) and the navigation's reads of her asks and
 * pinned issues.
 */
function renderServedBroadcast(
  read: BroadcastRead,
  agentState: Readonly<Record<string, MarkFields>>
) {
  serve("get", "/api/v2/broadcasts/{id}", read);
  serve("get", "/api/v2/agents", agentsPage({ items: agents, total: agents.length }));
  serveAgentMarks(agentState);
  serve("get", "/api/v2/asks", asksPage());
  serve("get", "/api/v2/issues", emptyPage);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/agents/broadcasts/broadcast-1"]}>
      <QueryClientProvider client={queryClient}>
        <Sidebar user={{ event_head: "0", kind: "user", login: "alice" }} />
        <Routes>
          <Route element={<BroadcastPage />} path="/agents/broadcasts/:id" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, view };
}

/** The navigation's Agents entry, which wears the badge of the replies alice has not read. */
function agentsLink(): HTMLElement {
  return screen.getByRole("link", { name: /^Agents/ });
}

/** The marks of the Planner's replies Dispatch received, each attempt one, in order. */
function plannerMarks(): ReceivedRequest[] {
  return received({ method: "patch", route: "/api/v2/me/marks/{kind}/{id}" });
}

/** The one mark the row's answers make: the session's two answers by id, and not the viewer's
 *  follow-up between them. */
const answersMark = expect.objectContaining({
  body: { read_replies: ["answer-1", "answer-2"] },
  idempotencyKey: expect.any(String),
  params: { id: "planner-session", kind: "agent" },
});

// The page shows a recipient's whole thread, which holds the viewer's own follow-ups beside the
// session's answers. The read marks the session's messages alone: the server refuses an id the
// session did not write, and one such id in the list would leave every answer on the page unread.
test("opening a broadcast marks the recipient's answers read by id, and only the session's own", async () => {
  const mark = serveHeld("patch", "/api/v2/me/marks/{kind}/{id}");
  const page = renderServedBroadcast(answeredBroadcast(), {
    "planner-session": { unread_replies: 2 },
  });
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(await within(row).findByText("Standing down.")).toBeInTheDocument();
    expect(within(row).getByText("Green.")).toBeInTheDocument();
    // While the mark is out, both answers are still unread.
    await waitFor(() => expect(agentsLink()).toHaveTextContent("New replies 2"));
    await mark.arrived();

    // Dispatch takes the mark: its answer, and every read of the marks after it, count no reply
    // of the Planner's unread.
    serveAgentMarks({ "planner-session": { unread_replies: 0 } });
    await act(async () => mark.release(markOf("agent", "planner-session", { unread_replies: 0 })));
    await waitFor(() => expect(agentsLink().textContent).toBe("Agents"));
    expect(plannerMarks()).toEqual([answersMark]);
  } finally {
    page.view.unmount();
  }
});

// A mark Dispatch refuses - an old server's 400 during a rolling deploy - is sent once and then
// the row waits for the unread count or the replies it shows to change. A refetch of the broadcast
// renders the same replies in a new array, as every render does, and sends nothing more.
test("a refused mark is sent once and then left alone, however often the row re-renders", async () => {
  serveError("patch", "/api/v2/me/marks/{kind}/{id}", 400, {
    code: "INVALID_STATE",
    error: "an old server's refusal",
  });
  const page = renderServedBroadcast(answeredBroadcast(), {
    "planner-session": { unread_replies: 2 },
  });
  /** Whether the page holds no write: a refused mark is let go, never shown. */
  const noWriteOut = () => expect(writesOf(page.queryClient).rows()).toEqual([]);
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(await within(row).findByText("Green.")).toBeInTheDocument();
    await waitFor(() => expect(plannerMarks()).toHaveLength(1));
    await waitFor(noWriteOut);

    // The session's receipt lands: the broadcast read again says it took the message as its own
    // turn, so the row draws again, with the same replies in a new array. The refused mark is not
    // sent again, and the answers stay unread.
    serve(
      "get",
      "/api/v2/broadcasts/{id}",
      answeredBroadcast({ accepted_as: "user_turn", accepted_at: new Date().toISOString() })
    );
    await act(() => page.queryClient.invalidateQueries({ queryKey: ["broadcast"] }));
    expect(received({ method: "get", route: "/api/v2/broadcasts/{id}" })).toHaveLength(2);
    await waitFor(noWriteOut);
    expect(within(row).getByText("Green.")).toBeInTheDocument();
    expect(agentsLink()).toHaveTextContent("New replies 2");
    expect(plannerMarks()).toEqual([answersMark]);
  } finally {
    page.view.unmount();
  }
});

test("a broadcast page keeps the server exclusion reason as written", async () => {
  const serverExcluded = [
    {
      reason: "does not advertise btw",
      session_id: "reviewer-session",
      title: "Reviewer",
    },
  ] satisfies BroadcastExclusion[];
  const page = renderBroadcast(broadcast([attempt({ state: "sent" })]), {
    excluded: serverExcluded,
  });

  try {
    expect(
      await screen.findByText(
        (_, element) =>
          element?.textContent ===
          "Excluded: Reviewer (does not advertise btw). Nothing was sent to them."
      )
    ).toBeTruthy();
  } finally {
    page.view.unmount();
    page.restore();
  }
});

// LEGION-233 review, P2. A send a worker is still carrying must offer nothing: the mode-change
// buttons are a genuine second frame, and taking one while the worker was sending delivered the
// message twice.
test("a recipient whose send is still outstanding offers no retry at all", async () => {
  const page = renderBroadcast(broadcast([attempt({})]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(within(row).getByText(wholeText("Sending to Planner (Send)"))).toBeTruthy();
    // textContent, never the elements: a failed toEqual on DOM nodes serialises the whole tree
    // and can take minutes to report.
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

// The other half: a process that died mid-delivery leaves a pending attempt nobody holds. Moving
// that recipient only by a delivery in a DIFFERENT mode would put a second frame wherever the
// first landed, so its own mode is the only one offered, and it is offered.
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
          "Nobody is carrying this send. Retry uses Send again, which cannot deliver it twice unless the session restarted since it was sent."
      )
    ).toBeTruthy();
    const user = userEvent.setup();
    await user.click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(page.createMessageDelivery).toHaveBeenCalledWith("message-1", "steer", keyedAttempt)
    );
  } finally {
    page.view.unmount();
    page.restore();
  }
});

// A stranded recipient's Retry is held while its retry is out: by `aria-disabled`, not
// `disabled`, which Chromium answers by taking the focus off the button (`pressHeld`). So the
// keyboard reader who pressed it stays on it, and a press of it then, by key or by pointer, sends
// nothing.
test("a stranded recipient's Retry keeps the keyboard focus while its retry is out, and a second press sends nothing", async () => {
  const stranded = attempt({ created_at: new Date(Date.now() - 5 * 60_000).toISOString() });
  const page = renderBroadcast(broadcast([stranded]));
  // Dispatch answers the retry only once the case lets it.
  const delivered = Promise.withResolvers<MessageDelivery>();
  page.createMessageDelivery.mockImplementation(() => delivered.promise);
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    const retry = within(row).getByRole("button", { name: "Retry" });
    await pressHeld(userEvent.setup(), retry, {
      name: "Retry",
      sent: () => page.createMessageDelivery.mock.calls.length,
    });
    expect(retry).toBeEnabled();
    await act(async () => delivered.resolve(attempt({ attempt: 2, state: "sent" })));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
  } finally {
    page.view.unmount();
    page.restore();
  }
});

// The row's promise is the dashboard's one promise, and it expires with the same window: past it
// nothing recognises the resumed frame as a repeat (`DELIVERY_DUPLICATE_WINDOW_MS`).
test("a stranded send older than the duplicate window is not promised a single delivery", async () => {
  const aged = attempt({
    created_at: new Date(Date.now() - DELIVERY_DUPLICATE_WINDOW_MS - 60_000).toISOString(),
  });
  const page = renderBroadcast(broadcast([aged]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    expect(within(row).queryByText(/cannot deliver it twice/)).not.toBeInTheDocument();
    expect(within(row).getByText(/may deliver it twice/)).toBeTruthy();
    expect(within(row).getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    page.view.unmount();
    page.restore();
  }
});

// A settled failure is different: nothing is outstanding, so a mode change sends rather than
// duplicates, and the agent card's full retry row applies.
test("a failed attempt offers the same-mode retry and the mode changes", async () => {
  const failed = attempt({ error: "no live session", state: "failed" });
  const page = renderBroadcast(broadcast([failed]));
  try {
    const row = await screen.findByRole("article", { name: "Planner" });
    const buttons = within(row)
      .getAllByRole("button")
      .map((button) => button.textContent);
    expect(buttons).toEqual(["Retry", "Use BTW instead"]);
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
    // The recipient is drawn by `AgentName`: its current name, its running state and a link to
    // its live conversation.
    const heading = within(row).getByRole("heading", { level: 3 });
    const recipient = heading.querySelector('[data-agent-name="planner-session"]');
    expect(recipient?.getAttribute("data-agent-state")).toBe("running");
    expect(within(heading).getByRole("link", { name: "Planner" })).toHaveAttribute(
      "href",
      "/agents/planner-session/live"
    );
    // textContent, never the elements: a failed toEqual on DOM nodes serialises the whole tree
    // and can take minutes to report.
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

// LEGION-540. The broadcast's body and each recipient's answer are Markdown their authors wrote,
// shown whole on this page: a numbered list reads as a list, not as one run-on line with its
// numbers dropped (the `inline` rendering this page used before), and no syntax shows.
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
