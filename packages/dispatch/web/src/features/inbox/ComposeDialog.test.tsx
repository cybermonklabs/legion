import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  Agent,
  Comment,
  CommentRead,
  CommentWithTrees,
  Message,
  MessageDelivery,
} from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import type { BroadcastCreated, BroadcastRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields, movedMessage } from "../../__tests__/comment-fixture";
import { COMPOSER_MODES } from "../../__tests__/composer-modes";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { movedNote, STOPPED_NOTES } from "../../__tests__/draft-matrix-fixture";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { issue } from "../../__tests__/issue-picks";
import { reloadKeepingWrites, sameKeyRetryWords } from "../../__tests__/kept-sends-harness";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { lostThenRefused } from "../../__tests__/late-endings";
import { pickNamed } from "../../__tests__/list-picks";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, directPostRequest } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useSending } from "../../hooks/useSending";
import { switchMessageInput } from "../agent-view/use-session-switch";
import { AgentMessageComposer, agentSendKey } from "../agents/AgentMessageComposer";
import { messageDeliveryFields, momentOnPage } from "../agents/delivery-fixture";
import { agentsQuery } from "../refs/agent-registry";
import * as draftPartyReader from "../refs/draft-party-reader";
import { loadDraftParties } from "../refs/draft-party-reader";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  leftOpenBy,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import { resetWriteStorage } from "../writes/write-storage";
import { KEYED_SEND_LATE_TEXT, SAME_ADDRESS_SEND_WORDS } from "../writes/write-words";
import { ComposeDialog } from "./ComposeDialog";

let knownRead: Mock<typeof api.getKnownSessions>;

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  knownRead = stubKnownSessions();
});

afterEach(() => {
  resetWriteStorage();
  knownRead.mockRestore();
});

const planner = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  host: "build-host",
  last_activity: new Date().toISOString(),
  last_seen: Date.now(),
  machine_id: "build-host",
  open_asks: 0,
  roles: [],
  session_id: "planner-session",
  state: "running",
  title: "Planner",
} satisfies Agent;

const reviewer = {
  ...planner,
  dir: "/workspaces/reviewer",
  session_id: "reviewer-session",
  title: "Reviewer",
} satisfies Agent;

function attempt(
  session: string,
  state: MessageDelivery["state"],
  error: string | null = null,
  times: Pick<MessageDelivery, "first_tried_at" | "stopped_at"> = {}
): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    ...times,
    attempt: 1,
    created_at: new Date().toISOString(),
    delivery: "steer",
    envelope_id: state === "pending" ? null : "envelope-1",
    error,
    message_id: `message-${session}`,
    reply_id: null,
    session_id: session,
    state,
  };
}

function message(session: string, body: string, deliveries: MessageDelivery[]): Message {
  return {
    ...messageCorrectionFields(),
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: new Date().toISOString(),
    deliveries,
    id: `message-${session}`,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${session}`,
  };
}

function directPost(
  session: string,
  body: string,
  deliveries: MessageDelivery[]
): CommentWithTrees {
  return movedMessage(message(session, body, deliveries));
}

function postRead(post: CommentWithTrees): CommentRead {
  return { comment: post, replies: [] };
}
function broadcast(
  body: string,
  sessions: readonly string[],
  deliveries: (session: string) => MessageDelivery[]
): BroadcastCreated {
  return {
    author: { id: "alice", kind: "user" },
    body,
    created_at: new Date().toISOString(),
    delivery: "btw",
    excluded: [],
    id: "broadcast-1",
    recipients: sessions.map((session) => ({
      message: message(session, body, deliveries(session)),
      replies: [],
      session_id: session,
    })),
  };
}

function comment(session: string, body: string, state: string): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: new Date().toISOString(),
    deliveries: [
      {
        attempt: 1,
        comment_id: "comment-1",
        created_at: new Date().toISOString(),
        delivery: "steer",
        duplicate: false,
        envelope_id: "envelope-1",
        error: null,
        reply_id: null,
        resolve_error: null,
        session_id: session,
        state,
        target: `session:${session}`,
      },
    ],
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    mentions: [{ delivery: "steer", session_id: session, target: `session:${session}` }],
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

const builder = {
  ...planner,
  dir: "/workspaces/builder",
  session_id: "builder-session",
  title: "Builder",
} satisfies Agent;

interface RenderedDialog {
  readonly onClose: () => void;
  readonly queryClient: QueryClient;
  readonly restore: () => void;
}

function renderDialog(
  agents = [planner, reviewer, builder],
  queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
): RenderedDialog {
  const onClose = jest.fn();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue(agents);
  const view = render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ComposeDialog onClose={onClose} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    onClose,
    queryClient,
    restore: () => {
      view.unmount();
      listAgents.mockRestore();
    },
  };
}

function renderSessionRow(agent: Agent, client: QueryClient): RenderResult {
  function Row() {
    const sendKey = agentSendKey(agent.session_id);
    const hold = useSending(sendKey);
    return (
      <AgentMessageComposer
        agent={agent}
        hold={hold}
        onCancelReply={() => {}}
        onClose={() => {}}
        replyTo={null}
        sendKey={sendKey}
      />
    );
  }
  return render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>
        <Row />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function reloadAfterSend(dialog: RenderedDialog): QueryClient {
  reloadKeepingWrites(dialog.restore);
  return new QueryClient();
}

function renderRecovery(client: QueryClient): RenderResult {
  return render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
}

async function pickRecipients(user: UserEvent, names: readonly string[]): Promise<void> {
  await user.click(await screen.findByRole("button", { name: pickNamed("Recipients") }));
  const list = await screen.findByRole("listbox", { name: "Recipients options" });
  for (const name of names) {
    await user.click(await within(list).findByRole("option", { name }));
  }
  await user.keyboard("{Escape}");
}

function mockIssueList() {
  return spyOn(api, "listIssues").mockResolvedValue(
    [issue, { ...issue, key: "CORE-2", title: "Follow up" }].map((entry) => ({
      ...entry,
      open_asks: 0,
      progress: { children: null, tasks: null },
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    }))
  );
}

async function pickIssue(user: UserEvent, name = "CORE-1 · Review the spec"): Promise<void> {
  await user.click(screen.getByRole("button", { name: pickNamed("Choose issue") }));
  const issues = await screen.findByRole("listbox", { name: "Issue options" });
  await user.click(await within(issues).findByRole("option", { name }));
}

async function write(user: UserEvent, label: string, body: string): Promise<void> {
  const box = screen.getByRole("textbox", { name: label });
  await user.click(box);
  await user.paste(body);
}

function outcomeOf(session: string): string {
  const row = document.querySelector(`[data-compose-outcome="${session}"]`);
  return row?.textContent ?? "(no outcome drawn)";
}

test("Recipients has the focus before a frame is drawn, so every letter typed at once is searched for", async () => {
  const user = userEvent.setup({ delay: null });
  const runFrames = holdFrames();
  const dialog = renderDialog();
  try {
    try {
      expect(screen.getByRole("button", { name: pickNamed("Recipients") })).toHaveFocus();
      await user.keyboard("Rev");
      expect(screen.getByRole("combobox", { name: "Search agents" })).toHaveValue("Rev");
    } finally {
      await runFrames();
    }
    const search = screen.getByRole("combobox", { name: "Search agents" });
    expect(search, "the frame took the focus").toHaveFocus();
    expect(search).toHaveValue("Rev");
  } finally {
    dialog.restore();
  }
});

test("three recipients get the Issue picker and send one comment in the mode picked", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  const answer = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockReturnValue(answer.promise);
  const createBroadcast = spyOn(api, "createBroadcast");
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  try {
    await pickRecipients(user, ["Planner", "Reviewer", "Builder"]);
    const field = screen.getByRole("textbox", { name: "Broadcast message" });
    const picker = screen.getByRole("button", { name: pickNamed("Choose issue") });
    expect(picker).toHaveTextContent("Issue: No issue");
    expect(picker.compareDocumentPosition(field) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await pickIssue(user);
    expect(field).toHaveFocus();
    await user.click(screen.getByRole("button", { name: pickNamed("Delivery mode") }));
    const modes = await screen.findByRole("listbox", { name: "Delivery mode options" });
    await user.click(within(modes).getByRole("option", { name: "Aside" }));
    await write(user, "Broadcast message", "Status, please.");
    await user.click(screen.getByRole("button", { name: "Send to 3" }));

    const held = await screen.findByRole("button", { name: "Sending…" });
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(held).toHaveFocus();
    expect(picker).toBeDisabled();
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createBroadcast).not.toHaveBeenCalled();
    const [key, input] = createComment.mock.calls[0] ?? [];
    const sessions = [planner, reviewer, builder].map((agent) => agent.session_id);
    expect(key).toBe("CORE-1");
    expect(input).toEqual({
      body: "Status, please.",
      delivery: "aside",
      mentions: sessions.map((id) => ({ target: `session:${id}` })),
    });
    const posted = input?.body ?? "";
    expect((await loadDraftParties()).draftParties(posted).targets).toEqual([]);
    answer.resolve({
      ...comment(planner.session_id, posted, "sent"),
      deliveries: [
        ...(comment(planner.session_id, posted, "sent").deliveries ?? []),
        ...(comment(reviewer.session_id, posted, "queued").deliveries ?? []),
        ...(comment(builder.session_id, posted, "failed").deliveries ?? []),
      ],
    });
    await screen.findByRole("region", { name: "Where your message went" });
    expect(outcomeOf(planner.session_id)).toContain("Sent");
    expect(outcomeOf(reviewer.session_id)).toContain("Stored for later");
    expect(outcomeOf(builder.session_id)).toContain("Failed");
    await afterFrameAndTasks();
    const done = screen.getByRole("button", { name: "Done" });
    expect(done).toHaveFocus();
    await user.click(done);
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
  } finally {
    listIssues.mockRestore();
    createComment.mockRestore();
    createBroadcast.mockRestore();
    getComment.mockRestore();
    dialog.restore();
  }
});

test("an issue comment refuses an eleventh recipient without a write", async () => {
  const user = userEvent.setup();
  const agents = Array.from({ length: 11 }, (_, index) => ({
    ...planner,
    session_id: `session-${index}`,
    title: `Recipient ${index + 10}`,
  }));
  const dialog = renderDialog(agents);
  const listIssues = mockIssueList();
  const createComment = spyOn(api, "createComment");
  const createBroadcast = spyOn(api, "createBroadcast");
  try {
    await pickRecipients(
      user,
      agents.map((agent) => agent.title)
    );
    await pickIssue(user);
    await write(user, "Broadcast message", "Status, please.");
    expect(await screen.findByText(/At most 10 recipients per issue comment/)).toBeVisible();
    const send = screen.getByRole("button", { name: "Send to 11" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    await user.click(send);
    expect(createComment).not.toHaveBeenCalled();
    expect(createBroadcast).not.toHaveBeenCalled();
  } finally {
    listIssues.mockRestore();
    createComment.mockRestore();
    createBroadcast.mockRestore();
    dialog.restore();
  }
});

test.each([1, 2])(
  "the issue comment cap counts distinct deliverable parties with %i selected",
  async (count) => {
    const user = userEvent.setup();
    const dialog = renderDialog();
    const listIssues = mockIssueList();
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(400, { code: "COMMENT_REFUSED", error: "The comment was refused" })
    );
    const createBroadcast = spyOn(api, "createBroadcast");
    const boxName = count === 1 ? "Comment" : "Broadcast message";
    const sendName = count === 1 ? "Send" : "Send to 2";
    const otherMentions = Array.from(
      { length: 11 - count },
      (_, index) => `[@Extra ${index}](dispatch://agent/extra-${index})`
    );
    const plannerMention = `[@Planner](dispatch://agent/${planner.session_id})`;
    const code = "```md\n[@In code](dispatch://agent/in-code)\n```";
    try {
      await pickRecipients(user, ["Planner", "Reviewer"].slice(0, count));
      await pickIssue(user);
      const field = screen.getByRole("textbox", { name: boxName });
      await user.clear(field);
      await write(user, boxName, `${code}\n\n${plannerMention}\n\n${otherMentions.join(" ")}`);

      expect(
        await screen.findByText("At most 10 recipients per issue comment; this one would reach 11.")
      ).toBeVisible();
      const send = screen.getByRole("button", { name: sendName });
      expect(send).toHaveAttribute("aria-disabled", "true");
      await user.click(send);
      await user.click(field);
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(createComment).not.toHaveBeenCalled();
      expect(createBroadcast).not.toHaveBeenCalled();

      await user.clear(field);
      const accepted = `${code}\n\n${plannerMention} ${plannerMention} ${otherMentions.slice(1).join(" ")}`;
      await write(user, boxName, accepted);
      expect(send).not.toHaveAttribute("aria-disabled");
      await user.keyboard("{Control>}{Enter}{/Control}");
      await screen.findByText(/The comment was refused/);
      expect(createComment).toHaveBeenCalledTimes(1);
      const input = createComment.mock.calls[0]?.[1];
      const posted = input?.body ?? "";
      expect(posted).toContain(accepted);
      const parties = new Set([
        ...(await loadDraftParties()).draftParties(posted).targets,
        ...(input?.mentions ?? []).map((mention) => mention.target),
      ]);
      expect(parties.size).toBe(10);
      expect(field).toHaveValue(accepted);
      expect(createBroadcast).not.toHaveBeenCalled();
    } finally {
      listIssues.mockRestore();
      createComment.mockRestore();
      createBroadcast.mockRestore();
      dialog.restore();
    }
  }
);

test.each([
  ["one recipient with the prefilled mention removed", 1, "~~~", "aside"],
  ["one recipient with the prefilled mention intact", 1, "```", "steer"],
  ["two recipients", 2, "```", "btw"],
] as const)(
  "an issue send for %s keeps the leading code fence intact",
  async (_description, count, fence, delivery) => {
    const user = userEvent.setup();
    const dialog = renderDialog();
    const listIssues = mockIssueList();
    const createComment = spyOn(api, "createComment").mockImplementation(async (_key, input) => {
      if (input.body === undefined) throw new Error("the comment has no body");
      return comment(planner.session_id, input.body, "sent");
    });
    const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
    try {
      const selected = [planner, reviewer].slice(0, count);
      await pickRecipients(
        user,
        selected.map((agent) => agent.title)
      );
      await pickIssue(user);
      const boxName = count === 1 ? "Comment" : "Broadcast message";
      if (delivery !== "steer") {
        await user.clear(screen.getByRole("textbox", { name: boxName }));
      }
      const prose = `${fence}md\n[@Planner](dispatch://agent/planner-session) [@Other](dispatch://agent/code-only)\n${fence}\n\n- Status, please.`;
      await write(user, boxName, delivery === "aside" ? `/aside ${prose}` : prose);
      await user.click(screen.getByRole("button", { name: count === 1 ? "Send" : "Send to 2" }));

      await screen.findByRole("region", { name: "Where your message went" });
      expect(outcomeOf(planner.session_id)).toContain("Sent");
      expect(createComment).toHaveBeenCalledTimes(1);
      const [key, input] = createComment.mock.calls[0] ?? [];
      expect(key).toBe("CORE-1");
      if (count === 2) {
        expect(input).toEqual({
          body: prose,
          delivery,
          mentions: selected.map((agent) => ({ target: `session:${agent.session_id}` })),
        });
        return;
      }
      expect(input?.delivery).toBe(delivery);
      expect(input?.body?.endsWith(`\n\n${prose}`)).toBe(true);
      expect((await loadDraftParties()).draftParties(input?.body ?? "").targets).toEqual(
        selected.map((agent) => `session:${agent.session_id}`)
      );
    } finally {
      listIssues.mockRestore();
      createComment.mockRestore();
      getComment.mockRestore();
      dialog.restore();
    }
  }
);

test("the first issue send keeps quoted addresses separate from selected recipients", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  const createComment = spyOn(api, "createComment").mockResolvedValue(
    comment(planner.session_id, "sent", "sent")
  );
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const quote =
    "> [@Planner](dispatch://agent/planner-session) [@Builder](dispatch://agent/builder-session)";
  const draft = `${quote}\n\nStatus, please.`;
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", draft);
    await pickIssue(user);
    const send = screen.getByRole("button", { name: "Send to 2" });
    await user.click(send);
    await user.click(send);

    await screen.findByRole("region", { name: "Where your message went" });
    expect(createComment).toHaveBeenCalledTimes(1);
    const [key, input] = createComment.mock.calls[0] ?? [];
    expect(key).toBe("CORE-1");
    expect(input?.body).toBe(draft);
    expect(input?.mentions).toEqual(
      [planner, reviewer].map((agent) => ({ target: `session:${agent.session_id}` }))
    );
  } finally {
    getComment.mockRestore();
    createComment.mockRestore();
    listIssues.mockRestore();
    dialog.restore();
  }
});

test("an issue comment that waited for its addresses is refused once another account is signed in", async () => {
  const user = userEvent.setup();
  const reader = await loadDraftParties();
  const dialog = renderDialog();
  dialog.queryClient.setQueryData(["whoami"], { login: "alice" });
  const listIssues = mockIssueList();
  const createComment = spyOn(api, "createComment").mockResolvedValue(
    comment(planner.session_id, "sent", "sent")
  );
  const loading = Promise.withResolvers<typeof reader>();
  const loaded = spyOn(draftPartyReader, "loadedDraftPartyReader").mockReturnValue(undefined);
  const load = spyOn(draftPartyReader, "loadDraftParties").mockReturnValue(loading.promise);
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Status, please.");
    await pickIssue(user);
    await user.click(screen.getByRole("button", { name: "Send to 2" }));

    await act(async () => {
      dialog.queryClient.setQueryData(["whoami"], { login: "bob" });
      loading.resolve(reader);
      await loading.promise;
    });
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Another account signed in before this comment was sent. Check who is signed in, then send it again."
    );
    expect(createComment).not.toHaveBeenCalled();
    expect(
      screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Broadcast message" }).value
    ).toBe("Status, please.");
  } finally {
    load.mockRestore();
    loaded.mockRestore();
    createComment.mockRestore();
    listIssues.mockRestore();
    dialog.restore();
  }
});

test.each(["/btw", "/aside"])(
  "a one-recipient issue comment refuses %s without text",
  async (command) => {
    const user = userEvent.setup();
    const dialog = renderDialog();
    const listIssues = mockIssueList();
    const createComment = spyOn(api, "createComment");
    try {
      await pickRecipients(user, ["Planner"]);
      await pickIssue(user);
      const field = screen.getByRole("textbox", { name: "Comment" });
      await user.clear(field);
      await write(user, "Comment", `${command} `);
      expect(await screen.findByText(`Type the message after ${command}.`)).toBeVisible();
      const send = screen.getByRole("button", { name: "Send" });
      expect(send).toHaveAttribute("aria-disabled", "true");
      await user.click(send);
      await user.click(field);
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(field).toHaveValue(`${command} `);
      expect(createComment).not.toHaveBeenCalled();
    } finally {
      listIssues.mockRestore();
      createComment.mockRestore();
      dialog.restore();
    }
  }
);

test("an unlisted recipient's warning distinguishes issue comments from broadcasts", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await pickIssue(user);
    const states = within(screen.getByRole("list", { name: "Each recipient's state" }));
    const row = states.getByText("Reviewer").closest("li");
    act(() => {
      dialog.queryClient.setQueryData(agentsQuery().queryKey, [planner, builder]);
    });

    expect(row).toHaveTextContent(
      "Not listed: the message is stored for it if the Envoy listener knows it; otherwise its delivery fails"
    );
    await pickIssue(user, "No issue");
    expect(row).toHaveTextContent(
      "Not listed: the message is stored for it if the Envoy listener knows it; otherwise the send leaves it out"
    );
  } finally {
    listIssues.mockRestore();
    dialog.restore();
  }
});

test("a suspended recipient reads Suspended and that the message wakes it, takes the send, and reads Running once it runs", async () => {
  const user = userEvent.setup();
  const suspended = {
    ...reviewer,
    capabilities: [],
    dir: "",
    from_record: true,
    last_seen: 0,
    state: "suspended",
    suspended_since: "2026-12-22T08:09:10Z",
  } satisfies Agent;
  const dialog = renderDialog([planner, suspended, builder]);
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (session, input) => directPost(session, input.body, [attempt(session, "queued")])
  );
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  try {
    await pickRecipients(user, ["Reviewer"]);
    const states = within(screen.getByRole("list", { name: "Each recipient's state" }));
    const row = states.getByText("Reviewer").closest("li") as HTMLElement;
    await waitFor(() =>
      expect(row).toHaveTextContent("Suspended · The message is stored for it and wakes it")
    );
    expect(within(row).getByTestId("agent-suspended")).toHaveTextContent("Suspended");
    expect(row).not.toHaveTextContent("Running");

    await write(user, "Comment", "Wake up, please.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByRole("region", { name: "Where your message went" });
    expect(createAgentMessage.mock.calls.map(([session]) => session)).toEqual(["reviewer-session"]);
  } finally {
    createAgentMessage.mockRestore();
    getComment.mockRestore();
    dialog.restore();
  }

  const again = renderDialog([planner, suspended, builder]);
  try {
    await pickRecipients(user, ["Reviewer"]);
    const states = within(screen.getByRole("list", { name: "Each recipient's state" }));
    const row = states.getByText("Reviewer").closest("li") as HTMLElement;
    await waitFor(() => expect(row).toHaveTextContent("The message is stored for it and wakes it"));
    act(() => {
      again.queryClient.setQueryData(agentsQuery().queryKey, [planner, reviewer, builder]);
    });
    await waitFor(() => expect(row).toHaveTextContent("Running"));
    expect(row).not.toHaveTextContent("wakes it");
    expect(within(row).queryByTestId("agent-suspended")).not.toBeInTheDocument();
  } finally {
    again.restore();
  }
});

test("the draft and issue stay as recipients change, and clearing the issue keeps the draft", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  try {
    const body = "Status, please.";
    const addressed = `[@Planner](dispatch://agent/${planner.session_id}) ${body}`;
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", body);
    await pickIssue(user);
    const issuePicker = () => screen.getByRole("button", { name: pickNamed("Choose issue") });
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue(addressed);
    await pickRecipients(user, ["Reviewer"]);
    const many = screen.getByRole("textbox", { name: "Broadcast message" });
    expect(many).toHaveValue(body);
    expect(issuePicker()).toHaveTextContent("Issue: CORE-1");
    await pickIssue(user, "No issue");
    expect(many).toHaveValue(body);
    expect(issuePicker()).toHaveTextContent("Issue: No issue");
    await pickIssue(user);
    await user.click(screen.getByTitle("Remove Reviewer from this comment"));
    const single = screen.getByRole("textbox", { name: "Comment" });
    expect(single).toHaveValue(addressed);
    expect(issuePicker()).toHaveTextContent("Issue: CORE-1");
    await pickIssue(user, "No issue");
    expect(single).toHaveValue(body);
  } finally {
    listIssues.mockRestore();
    dialog.restore();
  }
});

test("an authored mention of the selected session survives the issue pick and composer remount", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  const body = "Please ask [@Planner](dispatch://agent/planner-session) for status.";
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", body);
    await pickIssue(user);
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue(body);

    await pickRecipients(user, ["Reviewer"]);
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(body);
    await user.click(screen.getByTitle("Remove Reviewer from this comment"));
    const single = screen.getByRole("textbox", { name: "Comment" });
    expect(single).toHaveValue(body);
    await pickIssue(user, "No issue");
    expect(single).toHaveValue(body);
  } finally {
    listIssues.mockRestore();
    dialog.restore();
  }
});

test("a mention the reader retypes at the front is no longer the automatic address", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const listIssues = mockIssueList();
  const mention = "[@Planner](dispatch://agent/planner-session)";
  const body = `${mention} Status, please.`;
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    const single = screen.getByRole("textbox", { name: "Comment" });
    expect(single).toHaveValue(`${mention} `);
    await user.clear(single);
    await write(user, "Comment", body);
    await pickIssue(user, "No issue");
    expect(single).toHaveValue(body);
    await pickRecipients(user, ["Reviewer"]);
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(body);
  } finally {
    listIssues.mockRestore();
    dialog.restore();
  }
});

test("a refused send gives Send back with its error", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const refusedBroadcast = "no selected session can receive this message";
  const createBroadcast = spyOn(api, "createBroadcast").mockRejectedValue(
    new ApiError(400, { code: "BROADCAST_EMPTY", error: refusedBroadcast })
  );
  const refusedMessage = "the session refuses this message";
  const createAgentMessage = spyOn(api, "createDirectPost").mockRejectedValue(
    new ApiError(400, { code: "MESSAGE_REFUSED", error: refusedMessage })
  );
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Status, please.");
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await screen.findByText(`Couldn't send — ${refusedBroadcast}`);
    const sendToTwo = screen.getByRole("button", { name: "Send to 2" });
    expect(sendToTwo.getAttribute("aria-disabled")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(
      "Status, please."
    );
    expect(screen.queryByRole("region", { name: "Where your message went" })).toBeNull();

    await user.click(screen.getByTitle("Remove Reviewer from this broadcast"));
    const field = screen.getByRole("textbox", { name: "Comment" });
    expect(field).toHaveValue("Status, please.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${refusedMessage}`);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Send" }).getAttribute("aria-disabled")).toBeNull()
    );
    expect(field).toHaveValue("Status, please.");
    expect(screen.queryByRole("region", { name: "Where your message went" })).toBeNull();
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    expect(createBroadcast).toHaveBeenCalledTimes(1);
  } finally {
    createBroadcast.mockRestore();
    createAgentMessage.mockRestore();
    dialog.restore();
  }
});

test.each([
  ["a broadcast", "your message", "delivered"],
  ["an issue comment", "your comment", "posted"],
] as const)(
  "%s to two agents that lost its answer keeps its doubt when Send sends it again unchanged, and an edited one starts without it",
  async (sent, what, made) => {
    const user = userEvent.setup();
    const listIssues = mockIssueList();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation(
      lostThenRefused("/api/v2/broadcasts")
    );
    const createComment = spyOn(api, "createComment").mockImplementation(
      lostThenRefused("/api/v1/issues/CORE-1/comments")
    );
    const calls = (sent === "a broadcast" ? createBroadcast : createComment).mock.calls;
    await loadDraftParties();
    const dialog = renderDialog();
    try {
      await pickRecipients(user, ["Planner", "Reviewer"]);
      if (sent === "an issue comment") await pickIssue(user);
      await write(user, "Broadcast message", "Status, please.");
      jest.useFakeTimers();
      const pressSend = async () => {
        await userOnFakeClock().click(screen.getByRole("button", { name: "Send to 2" }));
        await tick(2_000);
      };
      const doubt =
        `Dispatch has not confirmed ${what}: it may have been ${made}. ` +
        `Dispatch's last answer: "${refusedBeforeKey().message}". Sent again, it can be ${made} twice.`;
      await pressSend();
      expect(calls).toHaveLength(2);
      expect(screen.getByText(/^Dispatch has not confirmed/).textContent).toBe(doubt);

      await pressSend();
      expect(calls).toHaveLength(3);
      expect(screen.getByText(/^Dispatch has not confirmed/).textContent).toBe(doubt);

      await write(userOnFakeClock(), "Broadcast message", " Now.");
      await pressSend();
      expect(calls).toHaveLength(4);
      expect(screen.getByText(`Couldn't send — ${refusedBeforeKey().message}`)).toBeVisible();
      expect(screen.queryByText(/^Dispatch has not confirmed/)).not.toBeInTheDocument();
    } finally {
      realClock();
      createBroadcast.mockRestore();
      createComment.mockRestore();
      listIssues.mockRestore();
      dialog.restore();
    }
  }
);

test("the focus goes to Done once a broadcast's answer lands", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<BroadcastCreated>();
  const createBroadcast = spyOn(api, "createBroadcast").mockReturnValue(answer.promise);
  const getBroadcast = spyOn(api, "getBroadcast").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Status, please.");
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    const held = await screen.findByRole("button", { name: "Sending…" });
    expect(held.getAttribute("aria-disabled")).toBe("true");
    expect(held).toHaveFocus();
    answer.resolve(broadcast("Status, please.", ["planner-session", "reviewer-session"], () => []));
    await screen.findByRole("region", { name: "Where your message went" });
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Done" })).toHaveFocus();
  } finally {
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
    dialog.restore();
  }
});

test("the focus goes to Done once a broadcast's answer lands past the write deadline", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<BroadcastCreated>();
  const createBroadcast = spyOn(api, "createBroadcast").mockReturnValue(answer.promise);
  const getBroadcast = spyOn(api, "getBroadcast").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Status, please.");
    const send = screen.getByRole("button", { name: "Send to 2" });
    act(() => send.focus());
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS + 10_000, 5_000);
    expect(createBroadcast).toHaveBeenCalledTimes(1);
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop trying" })).toBeTruthy();
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(screen.getByRole("button", { name: "Sending…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await act(async () =>
      answer.resolve(
        broadcast("Status, please.", ["planner-session", "reviewer-session"], () => [])
      )
    );
    await tick(2_000);
    expect(screen.getByRole("region", { name: "Where your message went" })).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Done" }));
  } finally {
    realClock();
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
    dialog.restore();
  }
});

test.each([
  [1, "Cancel"],
  [1, "the message box"],
  [2, "Cancel"],
  [2, "the message box"],
] as const)(
  "the focus goes to Done once a send to %i lands with the focus on %s",
  async (count, from) => {
    const user = userEvent.setup();
    const word = "Status, please.";
    const sessions = ["planner-session", "reviewer-session"].slice(0, count);
    const one = Promise.withResolvers<CommentWithTrees>();
    const many = Promise.withResolvers<BroadcastCreated>();
    const createDirectPost = spyOn(api, "createDirectPost").mockReturnValue(one.promise);
    const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
    const createBroadcast = spyOn(api, "createBroadcast").mockReturnValue(many.promise);
    const getBroadcast = spyOn(api, "getBroadcast").mockReturnValue(new Promise(() => {}));
    const dialog = renderDialog();
    try {
      await pickRecipients(user, ["Planner", "Reviewer"].slice(0, count));
      const boxName = count === 1 ? "Comment" : "Broadcast message";
      await write(user, boxName, word);
      await user.click(screen.getByRole("button", { name: count === 1 ? "Send" : "Send to 2" }));
      await screen.findByRole("button", { name: "Sending…" });
      const place =
        from === "Cancel"
          ? screen.getByRole("button", { name: from })
          : screen.getByRole("textbox", { name: boxName });
      await user.click(place);
      expect(place).toHaveFocus();
      await act(async () => {
        one.resolve(directPost("planner-session", word, []));
        many.resolve(broadcast(word, sessions, () => []));
      });
      await screen.findByRole("region", { name: "Where your message went" });
      await afterFrameAndTasks();
      expect(screen.getByRole("button", { name: "Done" })).toHaveFocus();
    } finally {
      dialog.restore();
      createDirectPost.mockRestore();
      getComment.mockRestore();
      createBroadcast.mockRestore();
      getBroadcast.mockRestore();
    }
  }
);

test.each([1, 2])("Cancel, Escape and the backdrop hold while sending to %i", async (count) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const createBroadcast = spyOn(api, "createBroadcast").mockReturnValue(answer.promise);
  const createAgentMessage = spyOn(api, "createDirectPost").mockReturnValue(answer.promise);
  const dialog = renderDialog();
  try {
    await pickRecipients(user, ["Planner", "Reviewer"].slice(0, count));
    const boxName = count === 1 ? "Comment" : "Broadcast message";
    await write(user, boxName, "Status, please.");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByText("Discard draft?")).toBeVisible();
    await user.click(screen.getByRole("button", { name: count === 1 ? "Send" : "Send to 2" }));
    await screen.findByRole("button", { name: "Sending…" });

    const pane = screen.getByRole("dialog", { name: "New message" });
    const cancel = within(pane).getByRole("button", { name: "Cancel" });
    const backdrop = backdropOf(pane);

    await waitFor(() => expect(cancel).toHaveAttribute("aria-disabled", "true"));
    expect(cancel).toHaveAttribute("aria-busy", "true");
    expect(cancel).not.toBeDisabled();
    const expectKeptOpen = () => {
      expect(pane).toBeVisible();
      expect(dialog.onClose).not.toHaveBeenCalled();
      expect(within(pane).queryByText("Discard draft?")).toBeNull();
    };
    expectKeptOpen();
    await user.click(cancel);
    expectKeptOpen();
    expect(cancel).toHaveFocus();
    await user.keyboard("{Escape}");
    expectKeptOpen();
    await user.click(backdrop);
    expectKeptOpen();

    answer.reject(new ApiError(400, { code: "SEND_REFUSED", error: "The request was refused" }));
    await screen.findByText(/The request was refused/);
    await waitFor(() => expect(cancel).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(cancel);
    expect(within(pane).getByText("Discard draft?")).toBeVisible();
    await user.click(within(pane).getByRole("button", { name: "Discard" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
  } finally {
    dialog.restore();
    createBroadcast.mockRestore();
    createAgentMessage.mockRestore();
  }
});

test("Discard clears a refused comment before Compose opens again", async () => {
  const user = userEvent.setup();
  let dialog = renderDialog();
  const listIssues = mockIssueList();
  const refusal = "The comment was refused";
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(400, { code: "COMMENT_REFUSED", error: refusal })
  );
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (session, input) => directPost(session, input.body, [attempt(session, "sent")])
  );
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    await write(user, "Comment", "Status, please.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(`Couldn't send — ${refusal}`);
    const cancel = screen.getByRole("button", { name: "Cancel" });
    await waitFor(() => expect(cancel).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(cancel);
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    expect(writesOf(dialog.queryClient).rows()).toHaveLength(0);

    dialog.restore();
    dialog = renderDialog(undefined, dialog.queryClient);
    await pickRecipients(user, ["Planner"]);
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("");
    expect(screen.queryByText(`Couldn't send — ${refusal}`)).not.toBeInTheDocument();
    const body = "This draft is new.";
    await write(user, "Comment", body);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByRole("region", { name: "Where your message went" });
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    expect(createAgentMessage.mock.calls[0]?.[1].body).toBe(body);
  } finally {
    dialog.restore();
    listIssues.mockRestore();
    createComment.mockRestore();
    createAgentMessage.mockRestore();
    getComment.mockRestore();
  }
});

test.each(["broadcast", "two-recipient issue comment", "one-recipient issue comment"] as const)(
  "a resumed %s refusal offers the original text and a keyed retry without the dialog",
  async (kind) => {
    const single = kind === "one-recipient issue comment";
    const boxName = single ? "Comment" : "Broadcast message";
    const user = userEvent.setup();
    const dialog = renderDialog();
    const listIssues = mockIssueList();
    const word = "Keep this original draft.";
    const out = Promise.withResolvers<never>();
    const resumed = Promise.withResolvers<never>();
    const sent =
      kind === "broadcast"
        ? broadcast(word, [planner.session_id, reviewer.session_id], () => [])
        : comment(planner.session_id, word, "sent");
    const send = spyOn(api, "send")
      .mockImplementationOnce((request, bounds) => {
        bounds.sent?.(request);
        return out.promise;
      })
      .mockReturnValueOnce(resumed.promise)
      .mockResolvedValueOnce(sent);
    let reload: RenderResult | undefined;
    let reopened: RenderedDialog | undefined;
    try {
      dialog.queryClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      await pickRecipients(user, single ? ["Planner"] : ["Planner", "Reviewer"]);
      if (kind !== "broadcast") await pickIssue(user);
      if (single) await user.clear(screen.getByRole("textbox", { name: boxName }));
      await write(user, boxName, word);
      await user.click(screen.getByRole("button", { name: single ? "Send" : "Send to 2" }));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      const held = screen.getByRole("button", { name: "Sending…" });
      await user.click(held);
      await user.click(screen.getByRole("textbox", { name: boxName }));
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(send).toHaveBeenCalledTimes(1);
      const [request, bounds] = send.mock.calls[0] ?? [];
      expect(request?.path).toBe(
        kind === "broadcast" ? "/api/v2/broadcasts" : "/api/v1/issues/CORE-1/comments"
      );
      const client = reloadAfterSend(dialog);
      reload = render(
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      );
      act(() => writesOf(client).resume("alice"));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
      expect(screen.queryByRole("dialog")).toBeNull();
      const freshDraft = "A new draft.";
      if (single) {
        reopened = renderDialog(undefined, client);
        await pickRecipients(user, ["Planner"]);
        await pickIssue(user);
        await user.clear(screen.getByRole("textbox", { name: boxName }));
        await write(user, boxName, freshDraft);
        expect(screen.getByRole("button", { name: "Send" })).not.toHaveAttribute("aria-disabled");
      }
      resumed.reject(new ApiError(400, { code: "SEND_REFUSED", error: "Send refused" }));
      const indicator = await screen.findByRole("region", { name: "Pending changes" });
      await within(indicator).findByText(/Not saved:.*Send refused/);
      expect(within(indicator).getByText(word)).toBeVisible();
      expect(within(indicator).getByRole("button", { name: "Copy your text" })).toBeVisible();
      expect(JSON.stringify(send.mock.calls[1]?.[0]?.body)).toBe(JSON.stringify(request?.body));
      expect(send.mock.calls[1]?.[1]?.key).toBe(bounds?.key);

      if (reopened !== undefined) {
        const pane = within(screen.getByRole("dialog", { name: "New message" }));
        expect(pane.getByRole("textbox", { name: boxName })).toHaveValue(freshDraft);
        expect(pane.queryByText(/Send refused/)).not.toBeInTheDocument();
        await user.click(pane.getByRole("button", { name: "Cancel" }));
        await user.click(pane.getByRole("button", { name: "Discard" }));
        expect(reopened.onClose).toHaveBeenCalledTimes(1);
        reopened.restore();
        reopened = undefined;
        expect(within(indicator).getByText(word)).toBeVisible();
      }

      await user.click(within(indicator).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(indicator).not.toBeInTheDocument());
      expect(send).toHaveBeenCalledTimes(3);
      expect(send.mock.calls[2]?.[0]).toEqual(send.mock.calls[1]?.[0]);
      expect(send.mock.calls[2]?.[1]?.key).not.toBe(bounds?.key);
    } finally {
      reopened?.restore();
      reload?.unmount();
      if (reload === undefined) dialog.restore();
      listIssues.mockRestore();
      send.mockRestore();
    }
  }
);

test.each(["still out", "already refused"] as const)(
  "a direct message %s at reload belongs to the session, not a new dialog",
  async (state) => {
    const user = userEvent.setup();
    const word = "Keep the direct message.";
    const freshDraft = "A new draft.";
    const error = "Dispatch refused the direct message";
    const refusal = new ApiError(400, { code: "SEND_REFUSED", error });
    const out = Promise.withResolvers<never>();
    const resumed = Promise.withResolvers<never>();
    const send = spyOn(api, "send")
      .mockImplementationOnce((request, bounds) => {
        bounds.sent?.(request);
        return out.promise;
      })
      .mockRejectedValue(new ApiError(400, { code: "SEND_REFUSED", error: "Still refused" }));
    if (state === "still out") send.mockReturnValueOnce(resumed.promise);
    const attempts = state === "still out" ? 2 : 1;
    const dialog = renderDialog();
    let indicator: RenderResult | undefined;
    let reopened: RenderedDialog | undefined;
    let session: RenderResult | undefined;
    try {
      dialog.queryClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      await pickRecipients(user, ["Planner"]);
      await write(user, "Comment", word);
      await user.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      const [request, bounds] = send.mock.calls[0] ?? [];
      expect(request?.path).toBe("/api/v2/agents/planner-session/comments");

      if (state === "already refused") {
        await act(async () => {
          out.reject(refusal);
        });
        await screen.findByText(`Couldn't send — ${error}`);
      }

      const client = reloadAfterSend(dialog);
      indicator = render(
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      );
      act(() => writesOf(client).resume("alice"));
      if (state === "still out") {
        await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
        expect(send.mock.calls[1]?.[0]).toEqual(request);
        expect(send.mock.calls[1]?.[1].key).toBe(bounds?.key);
      } else {
        expect(send).toHaveBeenCalledTimes(1);
      }

      reopened = renderDialog(undefined, client);
      await pickRecipients(user, ["Planner"]);
      const pane = within(screen.getByRole("dialog", { name: "New message" }));
      expect(pane.getByRole("textbox", { name: "Comment" })).toHaveValue("");
      expect(pane.queryByTestId("agent-send-held")).not.toBeInTheDocument();
      await write(user, "Comment", freshDraft);
      expect(pane.getByRole("button", { name: "Send" })).not.toHaveAttribute("aria-disabled");

      if (state === "still out") {
        await act(async () => {
          resumed.reject(refusal);
        });
      }
      session = renderSessionRow(reviewer, client);
      expect(within(session.container).queryByTestId("agent-send-held")).not.toBeInTheDocument();
      session.unmount();
      session = renderSessionRow(planner, client);
      const row = within(session.container);
      await row.findByText(`Could not send: ${error}`);

      expect(pane.getByRole("textbox", { name: "Comment" })).toHaveValue(freshDraft);
      expect(pane.queryByTestId("agent-send-held")).not.toBeInTheDocument();
      expect(pane.queryByText(error, { exact: false })).not.toBeInTheDocument();
      expect(pane.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      expect(screen.queryByRole("region", { name: "Pending changes" })).not.toBeInTheDocument();

      await pickRecipients(user, ["Reviewer"]);
      await user.click(pane.getByTitle("Remove Reviewer from this broadcast"));
      expect(pane.getByRole("textbox", { name: "Comment" })).toHaveValue(freshDraft);
      expect(pane.queryByTestId("agent-send-held")).not.toBeInTheDocument();
      await user.click(pane.getByRole("button", { name: "Cancel" }));
      await user.click(pane.getByRole("button", { name: "Discard" }));
      expect(reopened.onClose).toHaveBeenCalledTimes(1);
      expect(send).toHaveBeenCalledTimes(attempts);

      reopened.restore();
      reopened = undefined;
      const turn = within(await row.findByTestId("agent-send-held"));
      expect(turn.getByText(word)).toBeVisible();
      expect(turn.getByText(`Could not send: ${error}`)).toBeVisible();
      await user.click(turn.getByRole("button", { name: "Retry" }));
      await row.findByText("Could not send: Still refused");
      expect(send).toHaveBeenCalledTimes(attempts + 1);
      expect(send.mock.calls[attempts]?.[0]).toEqual(request);
      expect(send.mock.calls[attempts]?.[1].key).not.toBe(bounds?.key);

      await user.click(
        within(row.getByTestId("agent-send-held")).getByRole("button", { name: "Discard" })
      );
      expect(row.queryByTestId("agent-send-held")).not.toBeInTheDocument();
      expect(send).toHaveBeenCalledTimes(attempts + 1);
    } finally {
      session?.unmount();
      reopened?.restore();
      indicator?.unmount();
      if (indicator === undefined) dialog.restore();
      send.mockRestore();
    }
  }
);

test("an outcome follows the delivery read after the answer", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  const body = "Ship it when green.";
  const refusedCopy = "the session refused the copy";
  const createBroadcast = spyOn(api, "createBroadcast").mockImplementation(async (input) =>
    broadcast(input.body, input.session_ids ?? [], () => [])
  );
  const broadcastRead = Promise.withResolvers<BroadcastRead>();
  const getBroadcast = spyOn(api, "getBroadcast").mockReturnValue(broadcastRead.promise);
  try {
    await pickRecipients(user, ["Planner", "Reviewer", "Builder"]);
    await write(user, "Broadcast message", body);
    await user.click(screen.getByRole("button", { name: "Send to 3" }));
    await screen.findByRole("region", { name: "Where your message went" });
    expect(outcomeOf("planner-session")).toContain("On its way");
    expect(outcomeOf("reviewer-session")).toContain("On its way");
    expect(outcomeOf("builder-session")).toContain("On its way");
    broadcastRead.resolve(
      broadcast(body, ["planner-session", "reviewer-session", "builder-session"], (session) => [
        session === "planner-session"
          ? attempt(session, "sent")
          : session === "reviewer-session"
            ? attempt(session, "queued")
            : attempt(session, "failed", refusedCopy, {
                first_tried_at: "2026-12-27T10:02:30Z",
                stopped_at: "2026-12-27T10:02:42Z",
              }),
      ])
    );
    await waitFor(() => expect(outcomeOf("planner-session")).toContain("Sent"));
    expect(outcomeOf("reviewer-session")).toContain(
      "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
    );
    expect(outcomeOf("builder-session")).toEndWith(
      `Failed: ${refusedCopy}. Dispatch tried at ${momentOnPage("2026-12-27T10:02:30Z")} and gave up within a minute.`
    );
    expect(getBroadcast).toHaveBeenCalledWith("broadcast-1");
  } finally {
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
    dialog.restore();
  }

  const single = renderDialog();
  const failure = "no live session planner-session";
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (session, input) => directPost(session, input.body, [attempt(session, "queued")])
  );
  const postAnswer = Promise.withResolvers<CommentRead>();
  const getComment = spyOn(api, "getComment").mockReturnValue(postAnswer.promise);
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", body);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByRole("region", { name: "Where your message went" });
    expect(outcomeOf("planner-session")).toContain(
      "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
    );
    postAnswer.resolve(
      postRead(
        directPost("planner-session", body, [
          attempt("planner-session", "failed", failure, { stopped_at: "2026-12-28T10:02:42Z" }),
        ])
      )
    );
    await waitFor(() =>
      expect(outcomeOf("planner-session")).toEndWith(
        `Failed: ${failure}. Dispatch never tried to send it, and gave up at ${momentOnPage("2026-12-28T10:02:42Z")}.`
      )
    );
    expect(outcomeOf("planner-session")).not.toContain("Left out");
    expect(outcomeOf("planner-session")).toContain("planner-session");
    expect(getComment).toHaveBeenCalledWith("message-planner-session");
  } finally {
    createAgentMessage.mockRestore();
    getComment.mockRestore();
    single.restore();
  }
});

test("a failed delivery read keeps the answer's outcomes", async () => {
  const user = userEvent.setup();
  const broke = new ApiError(500, { code: "INTERNAL", error: "the read broke" });
  const dialog = renderDialog();
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (session, input) => directPost(session, input.body, [attempt(session, "queued")])
  );
  const getPost = spyOn(api, "getComment").mockRejectedValue(broke);
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", "Back in ten.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByRole("region", { name: "Where your message went" });
    await screen.findByText(/Could not read where it went since: the read broke\./);
    expect(outcomeOf("planner-session")).toContain(
      "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
    );
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
  } finally {
    createAgentMessage.mockRestore();
    getPost.mockRestore();
    dialog.restore();
  }

  const many = renderDialog();
  const createBroadcast = spyOn(api, "createBroadcast").mockImplementation(async (input) =>
    broadcast(input.body, input.session_ids ?? [], (session) => [attempt(session, "queued")])
  );
  const getBroadcast = spyOn(api, "getBroadcast").mockRejectedValue(broke);
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Back in ten.");
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await screen.findByRole("region", { name: "Where your message went" });
    await screen.findByText(/Could not read where it went since: the read broke\./);
    expect(getBroadcast).toHaveBeenCalledWith("broadcast-1");
    for (const session of ["planner-session", "reviewer-session"]) {
      expect(outcomeOf(session)).toContain(
        "Stored for later: the session is stopped; it gets the message if it runs again within 72 hours"
      );
    }
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(many.onClose).toHaveBeenCalledTimes(1);
  } finally {
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
    many.restore();
  }

  const commented = renderDialog();
  const listIssues = mockIssueList();
  const createComment = spyOn(api, "createComment").mockImplementation(async (_key, input) =>
    comment("planner-session", input.body ?? "", "sent")
  );
  const getComment = spyOn(api, "getComment").mockRejectedValue(broke);
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    await write(user, "Comment", " Back in ten.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByRole("region", { name: "Where your message went" });
    await screen.findByText(/Could not read where it went since: the read broke\./);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(getComment).toHaveBeenCalledWith("comment-1");
    expect(outcomeOf("planner-session")).toContain("Sent");
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(commented.onClose).toHaveBeenCalledTimes(1);
  } finally {
    listIssues.mockRestore();
    createComment.mockRestore();
    getComment.mockRestore();
    commented.restore();
  }
});

async function failToTheDeadline(): Promise<void> {
  for (const wait of [1_000, 2_000, 4_000, 8_000]) await jump(wait);
  expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  await jump(15_000);
}

test("Send's hold ends at the write deadline", async () => {
  const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
  const createAgentMessage = spyOn(api, "createDirectPost").mockRejectedValue(unavailable);
  const createBroadcast = spyOn(api, "createBroadcast").mockRejectedValue(unavailable);
  const createComment = spyOn(api, "createComment").mockRejectedValue(unavailable);
  const listIssues = mockIssueList();
  await loadDraftParties();
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", "Status please");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(screen.getByRole("button", { name: "Sending…" }).getAttribute("aria-disabled")).toBe(
      "true"
    );
    await failToTheDeadline();
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(screen.getByText(STOPPED_NOTES.message)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send" }).getAttribute("aria-disabled")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue("Status please");

    await pickRecipients(user, ["Reviewer"]);
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await tick(0);
    expect(screen.getByRole("button", { name: "Sending…" }).getAttribute("aria-disabled")).toBe(
      "true"
    );
    await failToTheDeadline();
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(screen.getByText(stoppedSentAgain("your message", "delivered"))).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Send to 2" }).getAttribute("aria-disabled")
    ).toBeNull();

    await pickIssue(user);
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await tick(0);
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("button", { name: "Sending…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await failToTheDeadline();
    expect(screen.getByText(KEYED_SEND_LATE_TEXT)).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(screen.getByText(stoppedSentAgain("your comment", "posted"))).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send to 2" })).not.toHaveAttribute("aria-disabled");
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveValue("Status please");
  } finally {
    realClock();
    createAgentMessage.mockRestore();
    createBroadcast.mockRestore();
    createComment.mockRestore();
    listIssues.mockRestore();
    dialog.restore();
  }
});

test.each(["a direct message", "an issue comment"] as const)(
  "the draft stays usable when the recipients change after Dispatch refuses %s",
  async (kind) => {
    const user = userEvent.setup();
    const onIssue = kind === "an issue comment";
    const refusedMessage = "Dispatch refused this message";
    const refusal = new ApiError(400, { code: "SEND_REFUSED", error: refusedMessage });
    const createComment = spyOn(api, "createComment").mockRejectedValue(refusal);
    const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
      async (session, input) => directPost(session, input.body, [attempt(session, "sent")])
    );
    if (!onIssue) createAgentMessage.mockRejectedValueOnce(refusal);
    const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
    const listIssues = mockIssueList();
    const dialog = renderDialog();
    try {
      await pickRecipients(user, ["Planner"]);
      await write(user, "Comment", "Status, please.");
      if (onIssue) await pickIssue(user);
      await user.click(screen.getByRole("button", { name: "Send" }));
      await screen.findByText(`Couldn't send — ${refusedMessage}`);

      await pickRecipients(user, ["Reviewer"]);
      const broadcastBox = screen.getByRole("textbox", { name: "Broadcast message" });
      expect(broadcastBox).toHaveValue("Status, please.");
      if (onIssue) await pickIssue(user, "No issue");
      await write(user, "Broadcast message", " Edited.");
      const edited = (broadcastBox as HTMLTextAreaElement).value;
      expect(edited).not.toBe("Status, please.");
      await user.click(screen.getByTitle("Remove Reviewer from this broadcast"));

      expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue(edited);
      const note = screen.queryByText(`Couldn't send — ${refusedMessage}`);
      if (onIssue) expect(note).not.toBeInTheDocument();
      else expect(note).toBeVisible();
      const send = screen.getByRole("button", { name: "Send" });
      expect(send).not.toHaveAttribute("aria-disabled");
      await user.click(send);
      await screen.findByRole("region", { name: "Where your message went" });
      expect(createAgentMessage).toHaveBeenCalledTimes(onIssue ? 1 : 2);
      expect(createAgentMessage.mock.calls.at(-1)?.[1].body).toBe(edited);
    } finally {
      createComment.mockRestore();
      createAgentMessage.mockRestore();
      getComment.mockRestore();
      listIssues.mockRestore();
      dialog.restore();
    }
  }
);

test.each(["a direct message", "an issue comment"] as const)(
  "edited resend of %s replaces a definitive refusal in recovery",
  async (kind) => {
    const onIssue = kind === "an issue comment";
    const original = "Keep the original text.";
    const edited = "Use the updated text.";
    const refusal = new ApiError(400, {
      code: "SEND_REFUSED",
      error: "Dispatch refused the draft",
    });
    const refused = Promise.withResolvers<never>();
    const accepted = Promise.withResolvers<CommentWithTrees | Comment>();
    const send = spyOn(api, "send")
      .mockImplementationOnce((request, bounds) => {
        bounds.sent?.(request);
        return refused.promise;
      })
      .mockReturnValueOnce(accepted.promise);
    const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
    const listIssues = mockIssueList();
    const dialog = renderDialog();
    const view = renderRecovery(dialog.queryClient);
    const pane = within(screen.getByRole("dialog", { name: "New message" }));
    const user = userEvent.setup();
    let session: RenderResult | undefined;
    try {
      await pickRecipients(user, ["Planner"]);
      if (onIssue) await pickIssue(user);
      await write(user, "Comment", original);
      await user.click(pane.getByRole("button", { name: "Send" }));
      await act(async () => refused.reject(refusal));
      expect(pane.getByText(`Couldn't send — ${refusal.message}`)).toBeVisible();

      await user.clear(pane.getByRole("textbox", { name: "Comment" }));
      await write(user, "Comment", edited);
      await user.click(pane.getByRole("button", { name: "Send" }));
      await act(async () =>
        accepted.resolve(
          onIssue
            ? comment(planner.session_id, edited, "sent")
            : directPost(planner.session_id, edited, [attempt(planner.session_id, "sent")])
        )
      );
      expect(send).toHaveBeenCalledTimes(2);
      expect(send.mock.calls[1]?.[0].path).toBe(
        onIssue ? "/api/v1/issues/CORE-1/comments" : "/api/v2/agents/planner-session/comments"
      );
      expect(send.mock.calls[1]?.[0].body).toMatchObject({
        body: expect.stringContaining(edited),
      });
      expect(send.mock.calls[1]?.[1].key).not.toBe(send.mock.calls[0]?.[1].key);
      await user.click(pane.getByRole("button", { name: "Done" }));
      expect(dialog.onClose).toHaveBeenCalledTimes(1);
      dialog.restore();

      session = renderSessionRow(planner, dialog.queryClient);
      for (const recovery of [within(view.container), within(session.container)]) {
        expect(recovery.queryByText(original, { exact: false })).not.toBeInTheDocument();
        expect(recovery.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      }
    } finally {
      session?.unmount();
      view.unmount();
      dialog.restore();
      listIssues.mockRestore();
      getComment.mockRestore();
      send.mockRestore();
    }
  }
);

test("a lone definitive refusal appears only at its original issue", async () => {
  const refusal = new ApiError(400, { code: "SEND_REFUSED", error: "The first issue refused it" });
  const answer = Promise.withResolvers<never>();
  const send = spyOn(api, "send").mockReturnValue(answer.promise);
  const listIssues = mockIssueList();
  const dialog = renderDialog();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const user = userEvent.setup();
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    await write(user, "Comment", "Send this to the issue.");
    await user.click(pane.getByRole("button", { name: "Send" }));
    await act(async () => answer.reject(refusal));
    const note = `Couldn't send — ${refusal.message}`;
    expect(pane.getByText(note)).toBeVisible();
    expect(pane.getByRole("button", { name: "Retry" })).toBeVisible();

    await pickIssue(user, "CORE-2 · Follow up");
    expect(pane.queryByText(note)).not.toBeInTheDocument();
    expect(pane.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(pane.getByRole("button", { name: "Send" })).not.toHaveAttribute("aria-disabled");

    await pickIssue(user);
    expect(pane.getByText(note)).toBeVisible();
    expect(pane.getByRole("button", { name: "Retry" })).toBeVisible();
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    dialog.restore();
    listIssues.mockRestore();
    send.mockRestore();
  }
});

test.each([
  "retry the original request",
  "send edited text without replacing the stopped request",
  "discard the stopped draft",
  "close an empty draft without discarding the stopped send",
] as const)("after Stop trying, changing recipients still lets the dialog %s", async (action) => {
  const body = "Keep this original draft.";
  const draft = `/aside ${body}`;
  const session = planner.session_id;
  const sent = directPost(session, body, [{ ...attempt(session, "sent"), delivery: "aside" }]);
  const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw unavailable;
  });
  const getComment = spyOn(api, "getComment").mockResolvedValue(postRead(sent));
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let sessionRow: RenderResult | undefined;
  try {
    expect(screen.getByText("Pick one or more agents to write to.")).toBeVisible();
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", draft);
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(0);
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the original request did not go out");
    const [request, bounds] = first;
    expect(request.path).toBe("/api/v2/agents/planner-session/comments");
    expect(request.body).toEqual({ body, delivery: "aside" });
    await failToTheDeadline();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(screen.getByText(STOPPED_NOTES.message)).toBeVisible();
    const attempts = send.mock.calls.length;

    await pickRecipients(user, ["Reviewer"]);
    expect(screen.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(draft);
    expect(screen.queryByText(STOPPED_NOTES.message)).not.toBeInTheDocument();
    expect(send).toHaveBeenCalledTimes(attempts);
    if (action === "discard the stopped draft") {
      expect(writesOf(dialog.queryClient).rows()).toMatchObject([
        { key: bounds.key, status: "refused" },
      ]);
      await user.click(screen.getByRole("button", { name: "Cancel" }));
      await user.click(screen.getByRole("button", { name: "Discard" }));
      expect(dialog.onClose).toHaveBeenCalledTimes(1);
      expect(writesOf(dialog.queryClient).rows()).toHaveLength(0);
      expect(send).toHaveBeenCalledTimes(attempts);
      return;
    }
    if (action === "close an empty draft without discarding the stopped send") {
      await user.click(screen.getByTitle("Remove Planner from this broadcast"));
      const field = screen.getByRole("textbox", { name: "Comment" });
      await user.clear(field);
      await write(user, "Comment", "A new draft for Reviewer.");
      await user.clear(field);
      await user.click(screen.getByRole("button", { name: "Cancel" }));
      expect(dialog.onClose).toHaveBeenCalledTimes(1);
      expect(screen.queryByText("Discard draft?")).not.toBeInTheDocument();

      sessionRow = renderSessionRow(planner, dialog.queryClient);
      dialog.restore();
      await tick(0);
      const turn = within(within(sessionRow.container).getByTestId("agent-send-held"));
      expect(turn.getByText(draft)).toBeVisible();
      expect(turn.getByText(STOPPED_NOTES.message)).toBeVisible();
      expect(turn.getByRole("button", { name: "Retry" })).toBeVisible();
      expect(send).toHaveBeenCalledTimes(attempts);
      return;
    }

    await user.click(screen.getByTitle("Remove Reviewer from this broadcast"));
    expect(screen.getByRole("textbox", { name: "Comment" })).toHaveValue(draft);
    expect(screen.getByText(STOPPED_NOTES.message)).toBeVisible();
    const edited =
      action === "send edited text without replacing the stopped request"
        ? "Use the updated text."
        : undefined;
    if (edited !== undefined) {
      await user.clear(screen.getByRole("textbox", { name: "Comment" }));
      await write(user, "Comment", edited);
    }
    send.mockResolvedValueOnce(
      edited === undefined ? sent : directPost(session, edited, [attempt(session, "sent")])
    );
    await user.click(screen.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(attempts + 1);
    const resent = send.mock.calls[attempts];
    if (resent === undefined) throw new Error("the message was not attempted");
    expect(screen.getByRole("region", { name: "Where your message went" })).toBeVisible();
    if (edited === undefined) {
      expect(resent[0]).toEqual(request);
      expect(resent[1].key).toBe(bounds.key);
      return;
    }
    expect(resent[0].body).toMatchObject({ body: edited });
    expect(resent[1].key).not.toBe(bounds.key);
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    sessionRow = renderSessionRow(planner, dialog.queryClient);
    dialog.restore();
    await tick(0);
    const turn = within(within(sessionRow.container).getByTestId("agent-send-held"));
    expect(turn.getByText(draft)).toBeVisible();
    expect(turn.getByText(STOPPED_NOTES.message)).toBeVisible();
    expect(turn.getByRole("button", { name: "Retry" })).toBeVisible();
  } finally {
    realClock();
    sessionRow?.unmount();
    if (sessionRow === undefined) dialog.restore();
    send.mockRestore();
    getComment.mockRestore();
  }
});

test("the recipients are held while a send to one is out", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CommentWithTrees>();
  const createAgentMessage = spyOn(api, "createDirectPost").mockReturnValue(answer.promise);
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  try {
    await pickRecipients(user, ["Planner"]);
    const recipients = screen.getByRole("button", { name: pickNamed("Recipients") });
    expect(recipients).toBeEnabled();
    await write(user, "Comment", "Status, please.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(recipients).toBeDisabled());
    const held = screen.getByRole("button", { name: "Sending…" });
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(held).toHaveFocus();
    answer.resolve(
      directPost("planner-session", "Status, please.", [attempt("planner-session", "sent")])
    );
    await screen.findByRole("region", { name: "Where your message went" });
    expect(outcomeOf("planner-session")).toContain("Sent");
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Done" })).toHaveFocus();
  } finally {
    createAgentMessage.mockRestore();
    getComment.mockRestore();
    dialog.restore();
  }
});

test("a broadcast sent again after Stop trying keeps its key only while it is unchanged", async () => {
  const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
  const keys: string[] = [];
  const createBroadcast = spyOn(api, "createBroadcast").mockImplementation(
    async (input, bounds) => {
      keys.push(bounds.key);
      if (input.body === "Status please.") throw unavailable;
      return broadcast(input.body, input.session_ids ?? [], () => []);
    }
  );
  const getBroadcast = spyOn(api, "getBroadcast").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    await pickRecipients(user, ["Planner", "Reviewer"]);
    await write(user, "Broadcast message", "Status please.");
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await tick(0);
    await failToTheDeadline();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    const first = keys[0];
    expect(new Set(keys)).toEqual(new Set([first]));
    expect(screen.getByText(stoppedSentAgain("your message", "delivered"))).toBeVisible();

    keys.length = 0;
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await tick(0);
    expect(keys).toEqual([first]);
    await failToTheDeadline();
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);

    keys.length = 0;
    await write(user, "Broadcast message", " Now.");
    await user.click(screen.getByRole("button", { name: "Send to 2" }));
    await tick(0);
    expect(keys).toHaveLength(1);
    expect(keys[0]).not.toBe(first);
    expect(screen.getByRole("region", { name: "Where your message went" })).toBeTruthy();
  } finally {
    realClock();
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
    dialog.restore();
  }
});

test("closing the dialog over a message asks before it discards it", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  try {
    await user.keyboard("{Escape}");
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    await pickRecipients(user, ["Planner", "Reviewer"]);
    expect(dialog.onClose).toHaveBeenCalledTimes(1);

    await write(user, "Broadcast message", "Status, please.");
    const box = screen.getByRole("textbox", { name: "Broadcast message" });
    await user.keyboard("{Escape}");
    const ask = await screen.findByRole("alert");
    expect(ask).toHaveTextContent("Discard draft?");
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    await user.click(within(ask).getByRole("button", { name: "Keep" }));
    expect(screen.queryByText("Discard draft?")).toBeNull();
    expect(box).toHaveValue("Status, please.");
    expect(box).toHaveFocus();

    await user.click(backdropOf(screen.getByTestId("compose-dialog")));
    await user.click(
      within(await screen.findByRole("alert")).getByRole("button", { name: "Keep" })
    );
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    expect(box).toHaveValue("Status, please.");

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(
      within(await screen.findByRole("alert")).getByRole("button", { name: "Discard" })
    );
    expect(dialog.onClose).toHaveBeenCalledTimes(2);
  } finally {
    dialog.restore();
  }
});

test("a press beside a message to one session asks once, and Escape in its box then discards it", async () => {
  const user = userEvent.setup();
  const dialog = renderDialog();
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", "Status, please.");
    await user.click(backdropOf(screen.getByTestId("compose-dialog")));
    expect(await screen.findByRole("alert")).toHaveTextContent("Discard draft?");
    const box = screen.getByRole("textbox", { name: "Comment" });
    act(() => box.focus());
    expect(dialog.onClose).not.toHaveBeenCalled();

    await user.keyboard("{Escape}");
    expect(screen.queryAllByText("Discard draft?").length).toBeLessThan(2);
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
  } finally {
    dialog.restore();
  }
});

test.each([
  { keep: "first", next: "Escape in the message" },
  { keep: "first", next: "Cancel" },
  { keep: "last", next: "Escape in the message" },
] as const)(
  "after Escape in a message to one session and Cancel, the $keep Keep answers the question, and $next asks again",
  async ({ keep, next }) => {
    const user = userEvent.setup();
    const dialog = renderDialog();
    try {
      const pane = within(screen.getByRole("dialog", { name: "New message" }));
      await pickRecipients(user, ["Planner"]);
      await write(user, "Comment", "Status, please.");
      const box = pane.getByRole("textbox", { name: "Comment" });
      const cancel = pane.getByRole("button", { name: "Cancel" });

      await user.keyboard("{Escape}");
      expect(pane.getAllByText("Discard draft?")).toHaveLength(1);
      await user.click(cancel);
      const keeps = pane.getAllByRole("button", { name: "Keep" });
      const pressed = keep === "first" ? keeps[0] : keeps.at(-1);
      if (pressed === undefined) throw new Error("no Keep is drawn");
      await user.click(pressed);

      if (next === "Cancel") {
        await user.click(cancel);
      } else {
        act(() => box.focus());
        await user.keyboard("{Escape}");
      }
      expect(dialog.onClose).not.toHaveBeenCalled();
      expect(box).toHaveValue("Status, please.");
      expect(pane.getAllByText("Discard draft?")).toHaveLength(1);
      expect(keeps).toHaveLength(1);
    } finally {
      dialog.restore();
    }
  }
);

function stoppedSentAgain(what: string, made: string): string {
  return (
    `Dispatch has not confirmed ${what}: it may have been ${made}. Sent again within 24 hours of ` +
    `the first try, it is ${made} only once. After 24 hours, it can be ${made} twice.`
  );
}

async function stopCompose(user: UserEvent, kind: keyof typeof STOPPED_NOTES): Promise<void> {
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  await user.click(pane.getByRole("button", { name: "Send" }));
  await tick(0);
  await failToTheDeadline();
  await user.click(pane.getByRole("button", { name: "Stop trying" }));
  await tick(0);
  expect(pane.getByText(STOPPED_NOTES[kind])).toBeVisible();
}

function refuseOnNextTick(error: Error): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>();
  setTimeout(() => reject(error), 1);
  return promise;
}

test.each([
  ["refused", "same address, unchanged text"],
  ["refused", "same address, edited text"],
  ["refused", "another address"],
  ["stopped", "same address, unchanged text"],
  ["stopped", "same address, edited text"],
  ["stopped", "another address"],
  ["interrupted", "same address, unchanged text"],
  ["interrupted", "same address, edited text"],
  ["interrupted", "another address"],
  ["expired", "same address, unchanged text"],
  ["expired", "same address, edited text"],
  ["expired", "another address"],
  ["stopped", "key expires while mounted"],
  ["interrupted", "key expires while mounted"],
] as const)("Compose recovery: %s send, %s", async (state, resend) => {
  const originalWords = "Keep the original message.";
  const editedWords = "Use the edited message.";
  const mention = `[@Planner](dispatch://agent/${planner.session_id})`;
  const original = `${mention}\n\n${originalWords}`;
  const edited = `${mention}\n\n${editedWords}`;
  const refusal = new ApiError(400, {
    code: "SEND_REFUSED",
    error: "Dispatch refused the comment",
  });
  const interrupted = new SendInterruptedError();
  const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    if (state === "refused") return refuseOnNextTick(refusal);
    if (state === "interrupted") return refuseOnNextTick(interrupted);
    throw unavailable;
  });
  const listIssues = mockIssueList();
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  await loadDraftParties();
  const dialog = renderDialog();
  const recovery = renderRecovery(dialog.queryClient);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const moved = resend === "another address";
  const aged = resend === "key expires while mounted";
  const changed = resend === "same address, edited text";
  const retry = (state === "stopped" || state === "interrupted") && !moved && !changed && !aged;
  const kept = !retry && (state !== "refused" || moved);
  const note = {
    expired:
      "Dispatch has not confirmed your comment: it may have been posted. The first try is 24 " +
      "hours old or more, so a Retry is a new write. It can be posted a second time if the " +
      "first try was.",
    interrupted: `Not sent: this page was closed before your comment went out. ${sameKeyRetryWords("posted")}`,
    refused: `Couldn't send — ${refusal.message}`,
    stopped: STOPPED_NOTES.comment,
  }[state];
  const movedFromOriginal = movedNote("comment", "to CORE-1");
  const pending = () =>
    within(recovery.container).queryByRole("region", { name: "Pending changes" });
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    const field = pane.getByRole("textbox", { name: "Comment" });
    await user.clear(field);
    await write(user, "Comment", original);
    if (state === "stopped") {
      await stopCompose(user, "comment");
    } else {
      await user.click(pane.getByRole("button", { name: "Send" }));
      await tick(0);
      if (state === "expired") await jump(IDEMPOTENCY_KEY_TTL_MS);
    }
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the original comment did not go out");
    const [wire, bounds] = first;
    expect(wire).toMatchObject({
      body: { body: original, delivery: "steer" },
      method: "POST",
      path: "/api/v1/issues/CORE-1/comments",
    });
    expect(pane.getByText(note)).toBeVisible();
    expect(field).toHaveValue(original);
    expect(pending()).not.toBeInTheDocument();

    const attempts = send.mock.calls.length;
    if (aged) await jump(IDEMPOTENCY_KEY_TTL_MS);
    if (moved) {
      await pickIssue(user, "CORE-2 · Follow up");
      expect(pane.queryByText(note)).not.toBeInTheDocument();
      if (state === "refused") {
        expect(pane.queryByText(movedFromOriginal)).not.toBeInTheDocument();
        expect(pane.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      } else {
        expect(pane.getByText(movedFromOriginal)).toBeVisible();
      }
    }
    if (changed) {
      await user.clear(field);
      await write(user, "Comment", edited);
    }
    if (retry) {
      act(() =>
        dialog.queryClient.setQueryData(agentsQuery().queryKey, [
          { ...planner, capabilities: ["aside"] },
          reviewer,
          builder,
        ])
      );
    }
    expect(send).toHaveBeenCalledTimes(attempts);
    const destination = moved ? "CORE-2" : "CORE-1";
    const text = changed ? edited : original;
    send.mockResolvedValueOnce({
      ...comment(planner.session_id, text, "sent"),
      issue_key: destination,
    });
    await user.click(pane.getByRole("button", { name: moved ? "Send" : "Retry" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(attempts + 1);
    const attempt = send.mock.calls[attempts];
    if (attempt === undefined) throw new Error("the resend did not go out");
    const [resent, resentBounds] = attempt;
    expect(resent).toEqual({
      ...wire,
      body: { anchor: undefined, body: text, delivery: "steer" },
      path: `/api/v1/issues/${destination}/comments`,
    });
    if (retry) expect(resentBounds.key).toBe(bounds.key);
    else expect(resentBounds.key).not.toBe(bounds.key);

    const writes = writesOf(dialog.queryClient);
    const old = writes.rows().find(({ key }) => key === bounds.key);
    if (kept) {
      if (old === undefined) throw new Error("the original comment was dropped");
      expect(old).toMatchObject({ issue: "CORE-1", status: "refused" });
      expect(writes.requestOf(old.id)).toEqual(wire);
    } else {
      expect(old).toBeUndefined();
    }
    expect(pending()).not.toBeInTheDocument();
    await user.click(pane.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    if (kept) {
      const shown = within(screen.getByRole("region", { name: "Pending changes" }));
      expect(shown.getByRole("note")).toHaveTextContent(originalWords);
      expect(shown.getByRole("button", { name: "Retry" })).toBeVisible();
    } else {
      expect(pending()).not.toBeInTheDocument();
    }
  } finally {
    recovery.unmount();
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    getComment.mockRestore();
    send.mockRestore();
  }
});

test("a Compose message that lost its answer and was then refused before Dispatch read its key stays in doubt through another address and another send", async () => {
  const send = spyOn(api, "send")
    .mockImplementation(async (request, bounds) => {
      bounds.sent?.(request);
      throw refusedBeforeKey();
    })
    .mockImplementationOnce(async (request, bounds) => {
      bounds.sent?.(request);
      throw new ApiError(503, { code: "UNAVAILABLE", error: "down" });
    });
  const listIssues = mockIssueList();
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const doubt = stoppedWriteNote("your message", "delivered", {
    method: "POST",
    stopped: leftOpenBy(refusedBeforeKey(), "under-key"),
  });
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", "Status please");
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(2_000);
    expect(pane.getByText(doubt)).toBeVisible();

    await pickIssue(user);
    expect(pane.getByText(movedNote("message", "as a direct message"))).toBeVisible();
    await pickIssue(user, "No issue");
    expect(pane.getByText(doubt)).toBeVisible();

    await user.click(pane.getByRole("button", { name: "Retry" }));
    await tick(1_000);
    expect(send).toHaveBeenCalledTimes(3);
    expect(send.mock.calls[2]?.[1].key).not.toBe(send.mock.calls[0]?.[1].key);
    expect(pane.getByText(SAME_ADDRESS_SEND_WORDS.lead)).toBeVisible();
    expect(pane.getByText(SAME_ADDRESS_SEND_WORDS.anew("message"), { exact: false })).toBeVisible();
  } finally {
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    send.mockRestore();
  }
});

test("an unchanged Compose resend after a 503 then 400 uses a new key and clears the refusal", async () => {
  const body = "Keep the first request.";
  const draft = `/aside ${body}`;
  const refused = "The retry was refused";
  const unavailable = new ApiError(503, {
    code: "UNAVAILABLE",
    error: "The first try went unanswered",
  });
  const send = spyOn(api, "send")
    .mockImplementation(async (request, bounds) => {
      bounds.sent?.(request);
      throw new ApiError(400, { code: "SEND_REFUSED", error: refused });
    })
    .mockImplementationOnce(async (request, bounds) => {
      bounds.sent?.(request);
      throw unavailable;
    });
  const listIssues = mockIssueList();
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  let session: RenderResult | undefined;
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", draft);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the first request did not go out");
    const [wire, bounds] = first;
    expect(wire).toEqual({
      body: { body, delivery: "aside" },
      method: "POST",
      path: "/api/v2/agents/planner-session/comments",
    });

    await jump(1_000);
    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1]?.[0]).toEqual(wire);
    expect(send.mock.calls[1]?.[1].key).toBe(bounds.key);
    expect(pane.getByText(`Couldn't send — ${refused}`)).toBeVisible();

    await pickIssue(user);
    expect(pane.queryByText(movedNote("message", "as a direct message"))).not.toBeInTheDocument();
    expect(pane.queryByText(`Couldn't send — ${refused}`)).not.toBeInTheDocument();
    await pickIssue(user, "No issue");
    expect(pane.getByRole("textbox", { name: "Comment" })).toHaveValue(draft);
    expect(pane.getByText(`Couldn't send — ${refused}`)).toBeVisible();

    send.mockResolvedValueOnce(directPost(planner.session_id, body, []));
    await user.click(pane.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(3);
    expect(send.mock.calls[2]?.[0]).toEqual(wire);
    expect(send.mock.calls[2]?.[1].key).not.toBe(bounds.key);
    expect(pane.getByRole("region", { name: "Where your message went" })).toBeVisible();
    await user.click(pane.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    session = renderSessionRow(planner, dialog.queryClient);
    expect(within(session.container).queryByTestId("agent-send-held")).not.toBeInTheDocument();
  } finally {
    session?.unmount();
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    getComment.mockRestore();
    send.mockRestore();
  }
});

test.each([
  "Cancel",
  "Escape in the field",
  "Escape outside the field",
  "backdrop",
  "Done",
  "Cancel's Discard",
  "the editor's Discard",
  "reload",
] as const)("a stopped issue comment has the right recovery surface after %s", async (exit) => {
  const word = "Keep this comment.";
  const secondWord = "Check a second issue.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const listIssues = mockIssueList();
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  await loadDraftParties();
  const dialog = renderDialog();
  const view = renderRecovery(dialog.queryClient);
  let resumed: RenderResult | undefined;
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const pending = () => screen.queryByRole("region", { name: "Pending changes" });
  try {
    dialog.queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    await write(user, "Comment", word);
    await stopCompose(user, "comment");
    expect(pending()).not.toBeInTheDocument();
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the comment was not attempted");
    expect(first[0].path).toBe("/api/v1/issues/CORE-1/comments");

    if (exit === "reload") {
      const client = reloadAfterSend(dialog);
      view.unmount();
      resumed = renderRecovery(client);
      act(() => writesOf(client).resume("alice"));
      expect(screen.queryByRole("dialog", { name: "New message" })).not.toBeInTheDocument();
    } else if (exit === "Done") {
      await pickRecipients(user, ["Reviewer"]);
      await user.click(pane.getByTitle("Remove Planner from this comment"));
      await pickIssue(user, "CORE-2 · Follow up");
      await user.clear(pane.getByRole("textbox", { name: "Comment" }));
      await write(user, "Comment", secondWord);
      await stopCompose(user, "comment");
      await pickRecipients(user, ["Builder"]);
      await user.click(pane.getByTitle("Remove Reviewer from this comment"));
      await pickIssue(user, "No issue");
      send.mockResolvedValueOnce(directPost(builder.session_id, secondWord, []));
      await user.click(pane.getByRole("button", { name: "Send" }));
      await tick(0);
      expect(pending()).not.toBeInTheDocument();
      await user.click(pane.getByRole("button", { name: "Done" }));
    } else if (exit === "Cancel's Discard" || exit === "the editor's Discard") {
      const other = renderSessionRow(builder, dialog.queryClient);
      try {
        const row = within(other.container);
        send.mockRejectedValueOnce(
          new ApiError(400, { code: "SEND_REFUSED", error: "The session refused its own message" })
        );
        await user.type(row.getByRole("textbox", { name: "Comment" }), "Not part of the dialog.");
        await user.click(row.getByRole("button", { name: "Send" }));
        await tick(0);
        expect(row.getByText(/The session refused its own message/)).toBeVisible();
      } finally {
        other.unmount();
      }
      await pickRecipients(user, ["Reviewer"]);
      await user.click(pane.getByTitle("Remove Planner from this comment"));
      expect(pane.queryByText(STOPPED_NOTES.comment)).not.toBeInTheDocument();
      expect(pending()).not.toBeInTheDocument();
      if (exit === "Cancel's Discard") {
        await user.click(pane.getByRole("button", { name: "Cancel" }));
      } else {
        await user.click(pane.getByRole("textbox", { name: "Comment" }));
        await user.keyboard("{Escape}");
      }
      expect(pane.getByText("Discard draft?")).toBeVisible();
      await user.click(pane.getByRole("button", { name: "Discard" }));
      expect(dialog.onClose).toHaveBeenCalledTimes(1);
      expect(pending()).not.toBeInTheDocument();
      const client = reloadAfterSend(dialog);
      view.unmount();
      resumed = renderRecovery(client);
      act(() => writesOf(client).resume("alice"));
      expect(pending()).not.toBeInTheDocument();
      const otherAfterReload = renderSessionRow(builder, client);
      try {
        expect(
          within(otherAfterReload.container).getByText(/The session refused its own message/)
        ).toBeVisible();
      } finally {
        otherAfterReload.unmount();
      }
      return;
    } else {
      await user.clear(pane.getByRole("textbox", { name: "Comment" }));
      expect(pending()).not.toBeInTheDocument();
      if (exit === "Cancel") {
        await user.click(pane.getByRole("button", { name: "Cancel" }));
      } else if (exit === "backdrop") {
        await user.click(backdropOf(screen.getByTestId("compose-dialog")));
      } else {
        if (exit === "Escape outside the field") {
          act(() => pane.getByRole("button", { name: "Cancel" }).focus());
        }
        await user.keyboard("{Escape}");
      }
      expect(pane.queryByText("Discard draft?")).not.toBeInTheDocument();
    }

    if (exit !== "reload") expect(dialog.onClose).toHaveBeenCalledTimes(1);
    const recovery = within(screen.getByRole("region", { name: "Pending changes" }));
    expect(recovery.getByText(word, { exact: false })).toBeVisible();
    expect(recovery.getAllByRole("button", { name: "Discard" })).toHaveLength(
      exit === "Done" ? 2 : 1
    );
    const attempts = send.mock.calls.length;
    send.mockResolvedValueOnce(comment(planner.session_id, word, "sent"));
    const retry = recovery.getAllByRole("button", { name: "Retry" })[0];
    if (retry === undefined) throw new Error("Pending changes did not offer Retry");
    await user.click(retry);
    await tick(0);
    expect(send.mock.calls[attempts]?.[0]).toEqual(first[0]);
    expect(send.mock.calls[attempts]?.[1].key).toBe(first[1].key);
    if (exit === "Done") {
      expect(recovery.getByText(secondWord, { exact: false })).toBeVisible();
      await user.click(recovery.getByRole("button", { name: "Discard" }));
    }
    expect(pending()).not.toBeInTheDocument();
  } finally {
    dialog.restore();
    resumed?.unmount();
    view.unmount();
    realClock();
    listIssues.mockRestore();
    send.mockRestore();
    getComment.mockRestore();
  }
});

test("a returning recipient can send to another issue and still retry the original request", async () => {
  const directWarning = movedNote("message", "as a direct message");
  const issueWarning = movedNote("comment", "to CORE-1");
  const word = "Keep the original request.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const refusal = new ApiError(400, { code: "SEND_REFUSED", error: "The new comment was refused" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const listIssues = mockIssueList();
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  await loadDraftParties();
  const dialog = renderDialog();
  const view = renderRecovery(dialog.queryClient);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", "Keep this direct message too.");
    await stopCompose(user, "message");
    await pickIssue(user);
    await user.clear(pane.getByRole("textbox", { name: "Comment" }));
    await write(user, "Comment", word);
    const commentAt = send.mock.calls.length;
    await stopCompose(user, "comment");
    const first = send.mock.calls[commentAt];
    if (first === undefined) throw new Error("the comment was not attempted");

    await pickRecipients(user, ["Reviewer"]);
    expect(pane.getByRole("textbox", { name: "Broadcast message" })).toHaveValue(word);
    for (const note of Object.values(STOPPED_NOTES)) {
      expect(pane.queryByText(note)).not.toBeInTheDocument();
    }
    expect(pane.queryByText(directWarning)).not.toBeInTheDocument();
    expect(pane.queryByText(issueWarning)).not.toBeInTheDocument();
    await pickIssue(user, "CORE-2 · Follow up");
    await user.click(pane.getByTitle("Remove Reviewer from this comment"));
    expect((pane.getByRole("textbox", { name: "Comment" }) as HTMLTextAreaElement).value).toContain(
      word
    );
    expect(pane.getByText(/sent to CORE-1/i)).toBeVisible();
    expect(pane.getByText(directWarning)).toBeVisible();
    expect(screen.queryByRole("region", { name: "Pending changes" })).not.toBeInTheDocument();
    const changedAt = send.mock.calls.length;
    send.mockImplementationOnce(() => refuseOnNextTick(refusal));
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(pane.getByText(`Couldn't send — ${refusal.message}`)).toBeVisible();
    expect(pane.getByText(directWarning)).toBeVisible();
    expect(pane.getByText(issueWarning)).toBeVisible();
    expect(pane.getByRole("button", { name: "Retry" })).toBeVisible();
    expect(pane.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    const changed = send.mock.calls[changedAt];
    if (changed === undefined) throw new Error("the comment to the new issue was not attempted");
    expect(changed[0].path).toBe("/api/v1/issues/CORE-2/comments");
    expect(changed[1].key).not.toBe(first[1].key);

    await pickIssue(user);
    expect(pane.getByText(STOPPED_NOTES.comment)).toBeVisible();
    expect(pane.queryByText(`Couldn't send — ${refusal.message}`)).not.toBeInTheDocument();
    expect(pane.getByText(directWarning)).toBeVisible();
    expect(pane.queryByText(issueWarning)).not.toBeInTheDocument();
    send.mockResolvedValueOnce(comment(planner.session_id, word, "sent"));
    const retriedAt = send.mock.calls.length;
    await user.click(pane.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(send.mock.calls[retriedAt]?.[0]).toEqual(first[0]);
    expect(send.mock.calls[retriedAt]?.[1].key).toBe(first[1].key);
    await user.click(pane.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    dialog.restore();
    const recovery = within(screen.getByRole("region", { name: "Pending changes" }));
    expect(recovery.getByText(/The new comment was refused/)).toBeVisible();
    expect(recovery.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
    const recoveredAt = send.mock.calls.length;
    send.mockResolvedValueOnce({
      ...comment(planner.session_id, word, "sent"),
      issue_key: "CORE-2",
    });
    await user.click(recovery.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(send.mock.calls[recoveredAt]?.[0]).toEqual(changed[0]);
    expect(send.mock.calls[recoveredAt]?.[1].key).not.toBe(changed[1].key);
  } finally {
    view.unmount();
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    send.mockRestore();
    getComment.mockRestore();
  }
});

function earlierSendNotice(body: string) {
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const text = pane.getByText(body, { normalizer: (value) => value });
  expect(text).toBeVisible();
  const notice = text.closest<HTMLElement>('[role="status"]');
  if (notice === null) throw new Error("The earlier send's text has no status notice.");
  return within(notice);
}

test("resending a stopped send reuses its key and clears the newer refusal at that address", async () => {
  const original = "/aside Keep the original request.";
  const edited = "Send this instead.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const refusal = new ApiError(400, { code: "SEND_REFUSED", error: "The edit was refused" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  let session: RenderResult | undefined;
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", original);
    await stopCompose(user, "message");
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the original message was not attempted");

    await user.clear(pane.getByRole("textbox", { name: "Comment" }));
    await write(user, "Comment", edited);
    send.mockRejectedValueOnce(refusal);
    const editedAt = send.mock.calls.length;
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(pane.getByText(`Couldn't send — ${refusal.message}`)).toBeVisible();
    const notice = earlierSendNotice(original);
    const resend = notice.getByText(/Send this exact text here within 24 hours/);
    expect(resend).toBeVisible();
    expect(resend).toHaveTextContent("of the first attempt to reuse the original key.");
    expect(resend).toHaveTextContent("After that, sending it again makes a new message.");
    expect(resend).toHaveTextContent(
      "If the first message arrived, the same text can be delivered twice."
    );
    expect(
      notice.getByText(/without discarding, find this send in the recipient's session/)
    ).toBeVisible();
    expect(notice.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(pane.queryByText(STOPPED_NOTES.message)).not.toBeInTheDocument();
    expect(pane.getByRole("button", { name: "Retry" })).toBeVisible();
    expect(pane.queryByRole("button", { name: "Discard" })).not.toBeInTheDocument();
    expect(send.mock.calls[editedAt]?.[0].body).toMatchObject({ body: edited });
    expect(send.mock.calls[editedAt]?.[1].key).not.toBe(first[1].key);

    const field = pane.getByRole("textbox", { name: "Comment" });
    await user.clear(field);
    await write(user, "Comment", original);
    expect(field).toBeVisible();
    expect(field).toHaveValue(original);
    send.mockResolvedValueOnce(directPost(planner.session_id, "Keep the original request.", []));
    const retriedAt = send.mock.calls.length;
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(send.mock.calls[retriedAt]?.[0]).toEqual(first[0]);
    expect(send.mock.calls[retriedAt]?.[1].key).toBe(first[1].key);

    await user.click(pane.getByRole("button", { name: "Done" }));
    expect(dialog.onClose).toHaveBeenCalledTimes(1);
    session = renderSessionRow(planner, dialog.queryClient);
    expect(within(session.container).queryByTestId("agent-send-held")).not.toBeInTheDocument();
  } finally {
    session?.unmount();
    dialog.restore();
    realClock();
    getComment.mockRestore();
    send.mockRestore();
  }
});

test("two stopped issue comments at one address show their own text beside the current refusal", async () => {
  const stopped = [
    "First  update\n\n[Read more](https://example.test/first)",
    `<strong>Second update</strong>\n\n${"NoSpaces".repeat(12)}`,
  ];
  const current = "Use this third draft.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const refusal = new ApiError(400, {
    code: "SEND_REFUSED",
    error: "The third comment was refused",
  });
  const answer = Promise.withResolvers<never>();
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const listIssues = mockIssueList();
  await loadDraftParties();
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  try {
    await pickRecipients(user, ["Planner"]);
    await pickIssue(user);
    const field = pane.getByRole("textbox", { name: "Comment" });
    for (const body of stopped) {
      await user.clear(field);
      await write(user, "Comment", body);
      const at = send.mock.calls.length;
      await stopCompose(user, "comment");
      expect(send.mock.calls[at]?.[0].body).toMatchObject({
        body: `[@Planner](dispatch://agent/planner-session)\n\n${body}`,
      });
    }

    await user.clear(field);
    await write(user, "Comment", current);
    send.mockReturnValueOnce(answer.promise);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    await act(async () => answer.reject(refusal));

    expect(field).toHaveValue(current);
    expect(pane.getByText(`Couldn't send — ${refusal.message}`)).toBeVisible();
    expect(pane.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
    expect(pane.getAllByText("Dispatch has not confirmed this earlier send:")).toHaveLength(2);
    for (const body of stopped) {
      const notice = earlierSendNotice(body);
      expect(
        notice.getByText(/close this dialog without discarding, find this send in Pending changes/)
      ).toBeVisible();
      expect(notice.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      expect(notice.queryByRole("link")).not.toBeInTheDocument();
    }
  } finally {
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    send.mockRestore();
  }
});

test("an expired send still warns when Compose moves to another address", async () => {
  const body = "Keep this direct message.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const listIssues = mockIssueList();
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  const expired = new SendExpiredError().message;
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", body);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the direct message was not attempted");

    await jump(IDEMPOTENCY_KEY_TTL_MS);
    expect(send).toHaveBeenCalledTimes(1);
    expect(pane.getByText(expired)).toBeVisible();

    await pickIssue(user);
    expect(pane.getByText(movedNote("message", "as a direct message"))).toBeVisible();
    expect(pane.queryByText(expired)).not.toBeInTheDocument();

    await pickIssue(user, "No issue");
    expect(pane.getByText(expired)).toBeVisible();
    send.mockResolvedValueOnce(directPost(planner.session_id, body, []));
    await user.click(pane.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1]?.[0]).toEqual(first[0]);
    expect(send.mock.calls[1]?.[1].key).not.toBe(first[1].key);
  } finally {
    dialog.restore();
    realClock();
    listIssues.mockRestore();
    getComment.mockRestore();
    send.mockRestore();
  }
});

test("an expired Compose send warns that the same text can be delivered twice", async () => {
  const body = "Keep  this direct message.\n\nSecond paragraph.";
  const original = `/aside ${body}`;
  const newer = "Send this instead.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const refusal = new ApiError(400, { code: "SEND_REFUSED", error: "The new message was refused" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  try {
    await pickRecipients(user, ["Planner"]);
    await write(user, "Comment", original);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    const first = send.mock.calls[0];
    if (first === undefined) throw new Error("the original message was not attempted");

    await jump(IDEMPOTENCY_KEY_TTL_MS);
    expect(send).toHaveBeenCalledTimes(1);
    expect(pane.getByText(new SendExpiredError().message)).toBeVisible();

    const field = pane.getByRole("textbox", { name: "Comment" });
    await user.clear(field);
    await write(user, "Comment", newer);
    send.mockRejectedValueOnce(refusal);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(pane.getByText(`Couldn't send — ${refusal.message}`)).toBeVisible();
    expect(send.mock.calls[1]?.[0].path).toBe(first[0].path);
    expect(send.mock.calls[1]?.[0].body).toMatchObject({ body: newer });

    const notice = earlierSendNotice(original);
    const resend = notice.getByText(/Its key has already expired \(24 hours old or more\)\./);
    expect(resend).toBeVisible();
    expect(resend).toHaveTextContent("Sending this text again makes a new message.");
    expect(resend).toHaveTextContent(
      "If the first message arrived, the same text can be delivered twice."
    );
    expect(notice.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await user.clear(field);
    await write(user, "Comment", original);
    expect(field).toHaveValue(original);
    send.mockResolvedValueOnce(directPost(planner.session_id, body, []));
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(send).toHaveBeenCalledTimes(3);
    expect(send.mock.calls[2]?.[0]).toEqual(first[0]);
    expect(send.mock.calls[2]?.[1].key).not.toBe(first[1].key);
  } finally {
    dialog.restore();
    realClock();
    getComment.mockRestore();
    send.mockRestore();
  }
});

test.each(["Cancel", "reload"] as const)(
  "a stopped direct message carried to an issue recovers only in its session after %s",
  async (exit) => {
    const word = "Keep this direct message.";
    const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
    const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
      bounds.sent?.(request);
      throw down;
    });
    const listIssues = mockIssueList();
    const dialog = renderDialog();
    let view = renderRecovery(dialog.queryClient);
    let session: RenderResult | undefined;
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const pane = within(screen.getByRole("dialog", { name: "New message" }));
    try {
      dialog.queryClient.setQueryData(["whoami"], {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      await pickRecipients(user, ["Planner"]);
      await write(user, "Comment", word);
      await stopCompose(user, "message");
      const first = send.mock.calls[0];
      if (first === undefined) throw new Error("the direct message was not attempted");
      await pickRecipients(user, ["Reviewer"]);
      await pickIssue(user);
      await user.click(pane.getByTitle("Remove Reviewer from this comment"));
      expect(pane.getByText(movedNote("message", "as a direct message"))).toBeVisible();

      let client = dialog.queryClient;
      if (exit === "Cancel") {
        await user.clear(pane.getByRole("textbox", { name: "Comment" }));
        await user.click(pane.getByRole("button", { name: "Cancel" }));
        expect(dialog.onClose).toHaveBeenCalledTimes(1);
        dialog.restore();
      } else {
        client = reloadAfterSend(dialog);
        view.unmount();
        view = renderRecovery(client);
        act(() => writesOf(client).resume("alice"));
      }
      expect(screen.queryByRole("region", { name: "Pending changes" })).not.toBeInTheDocument();
      session = renderSessionRow(planner, client);
      const turn = within(within(session.container).getByTestId("agent-send-held"));
      expect(turn.getByText(word)).toBeVisible();
      expect(turn.getByText(STOPPED_NOTES.message)).toBeVisible();
      const attempts = send.mock.calls.length;
      send.mockResolvedValueOnce(directPost(planner.session_id, word, []));
      await user.click(turn.getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(send.mock.calls[attempts]?.[0]).toEqual(first[0]);
      expect(send.mock.calls[attempts]?.[1].key).toBe(first[1].key);
      expect(screen.queryByRole("region", { name: "Pending changes" })).not.toBeInTheDocument();
    } finally {
      session?.unmount();
      view.unmount();
      dialog.restore();
      realClock();
      listIssues.mockRestore();
      send.mockRestore();
    }
  }
);

test("Compose can stop the earlier session write that blocks its direct send", async () => {
  const older = "From the session row.";
  const newer = "From the new dialog.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const create = spyOn(api, "createDirectPost").mockImplementation(async (session, input) => {
    if (input.body === older) throw down;
    return directPost(session, input.body, [attempt(session, "sent")]);
  });
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const client = new QueryClient();
  const session = renderSessionRow(planner, client);
  const row = within(session.container);
  let dialog: RenderedDialog | undefined;
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    await user.type(row.getByRole("textbox", { name: "Comment" }), older);
    await user.click(row.getByRole("button", { name: "Send" }));
    await tick(0);
    await failToTheDeadline();
    expect(row.getByRole("button", { name: "Stop trying" })).toBeVisible();
    session.unmount();
    dialog = renderDialog(undefined, client);
    await pickRecipients(user, ["Planner"]);
    const pane = within(screen.getByRole("dialog", { name: "New message" }));
    expect(pane.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    await write(user, "Comment", newer);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(create.mock.calls.every(([, input]) => input.body === older)).toBe(true);
    expect(pane.queryByTestId("agent-send-held")).not.toBeInTheDocument();
    expect(pane.getByText("Waiting for an earlier message to this agent.")).toBeVisible();
    await user.click(pane.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(create.mock.calls.at(-1)?.[1].body).toBe(newer);
    expect(pane.getByRole("region", { name: "Where your message went" })).toBeVisible();
  } finally {
    dialog?.restore();
    session.unmount();
    realClock();
    create.mockRestore();
    getComment.mockRestore();
  }
});

test("Compose can stop an earlier model switch that blocks its direct send", async () => {
  const body = "From the new dialog.";
  const down = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
  const switchInput = switchMessageInput({ kind: "model", value: "test-model" });
  const send = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw down;
  });
  const answer = Promise.withResolvers<CommentWithTrees>();
  const create = spyOn(api, "createDirectPost").mockReturnValue(answer.promise);
  const getComment = spyOn(api, "getComment").mockReturnValue(new Promise(() => {}));
  const dialog = renderDialog();
  const writes = writesOf(dialog.queryClient);
  const pane = within(screen.getByRole("dialog", { name: "New message" }));
  jest.useFakeTimers();
  const user = userOnFakeClock();
  try {
    await act(async () => {
      for (const agent of [reviewer, planner]) {
        void writes
          .run({
            detail: null,
            inline: true,
            kind: plainWrite,
            label: `Switch ${agent.title}'s model to test-model`,
            presentation: "indicator",
            request: directPostRequest(agent.session_id, switchInput),
            target: `session:${agent.session_id}`,
          })
          .catch(() => {});
      }
    });
    await tick(0);
    await failToTheDeadline();
    expect(send.mock.calls.map(([request]) => request)).toContainEqual(
      directPostRequest(planner.session_id, switchInput)
    );
    expect(writes.rows()).toMatchObject([
      { status: "late", target: "session:reviewer-session" },
      { status: "late", target: "session:planner-session" },
    ]);

    await pickRecipients(user, ["Planner"]);
    expect(pane.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    await write(user, "Comment", body);
    await user.click(pane.getByRole("button", { name: "Send" }));
    await tick(0);
    expect(create).not.toHaveBeenCalled();
    expect(pane.getByText("Waiting for an earlier change to this session.")).toBeVisible();
    await user.click(pane.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(create.mock.calls.map(([session, input]) => [session, input.body])).toEqual([
      [planner.session_id, body],
    ]);
    await act(async () =>
      answer.resolve(directPost(planner.session_id, body, [attempt(planner.session_id, "sent")]))
    );
    expect(pane.getByRole("region", { name: "Where your message went" })).toBeVisible();
    expect(writes.rows()).toMatchObject([{ status: "late", target: "session:reviewer-session" }]);
  } finally {
    dialog.restore();
    realClock();
    getComment.mockRestore();
    create.mockRestore();
    send.mockRestore();
  }
});

const asideOnly = {
  ...planner,
  capabilities: ["aside"],
  session_id: "aside-session",
  title: "Aside only",
} satisfies Agent;

const MODE_RECIPIENTS: Readonly<Record<string, Agent>> = {
  "session:ses_aside": asideOnly,
  "session:ses_first": planner,
};

for (const row of COMPOSER_MODES.filter((one) => one.composer.startsWith("Inbox compose"))) {
  test(`${row.composer}, ${row.mentions.join(" and ")}: "${row.body}" is stored as "${row.storedBody}" and sent as ${row.mode}`, async () => {
    const user = userEvent.setup();
    const [target = ""] = row.mentions;
    const agent = MODE_RECIPIENTS[target];
    if (agent === undefined) throw new Error(`the table names an unknown recipient ${target}`);
    const dialog = renderDialog([planner, asideOnly]);
    const createDirectPost = spyOn(api, "createDirectPost").mockImplementation(
      () => new Promise<never>(() => {})
    );
    try {
      await pickRecipients(user, [agent.title]);
      await write(user, "Comment", row.body);
      expect(screen.queryByText(/^Sending as /)?.textContent).toBe(
        row.noticed ? "Sending as Aside: Aside only does not advertise Send." : undefined
      );
      await user.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() => expect(createDirectPost).toHaveBeenCalledTimes(1));
      expect(createDirectPost.mock.calls[0]?.slice(0, 2)).toEqual([
        agent.session_id,
        { body: row.storedBody, delivery: row.mode },
      ]);
    } finally {
      createDirectPost.mockRestore();
      dialog.restore();
    }
  });
}

// If this test fails because it is brittle, delete it.
test.each([false, true])(
  "a command in front of a text to two recipients is text, and the box's own mode sends it (on an issue: %p)",
  async (onIssue) => {
    const user = userEvent.setup();
    const dialog = renderDialog([planner, reviewer]);
    const listIssues = mockIssueList();
    const out = () => new Promise<never>(() => {});
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation(out);
    const createComment = spyOn(api, "createComment").mockImplementation(out);
    const sessions = [planner.session_id, reviewer.session_id];
    try {
      await pickRecipients(user, ["Planner", "Reviewer"]);
      if (onIssue) await pickIssue(user);
      await write(user, "Broadcast message", "/aside Status?");
      await user.click(screen.getByRole("button", { name: "Send to 2" }));
      if (onIssue) {
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
        expect(createComment.mock.calls[0]?.[1]).toEqual({
          body: "/aside Status?",
          delivery: "btw",
          mentions: sessions.map((id) => ({ target: `session:${id}` })),
        });
      } else {
        await waitFor(() => expect(createBroadcast).toHaveBeenCalledTimes(1));
        expect(createBroadcast.mock.calls[0]?.[0]).toEqual({
          body: "/aside Status?",
          delivery: "btw",
          session_ids: sessions,
        });
      }
    } finally {
      listIssues.mockRestore();
      createBroadcast.mockRestore();
      createComment.mockRestore();
      dialog.restore();
    }
  }
);
