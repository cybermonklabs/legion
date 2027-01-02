import { afterEach, beforeAll, expect, setSystemTime, spyOn } from "bun:test";
import type {
  Agent,
  Comment,
  CommentDelivery,
  IssueDetails,
  MyReplyThreadRow,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { type CorrectionFeed, correctionFeed } from "../../__tests__/correction-feed";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { answerStatesRequests } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../../api/query-refresh";
import type { AgentCommentRow } from "../../api/read-shapes";
import { RETRYING } from "../../components/QueryError";
import {
  deliveryEvent,
  GATE_REFUSAL,
  MARLIN,
  MARLIN_MENTION,
  MARLIN_TARGET,
  mentionAttempt,
  refusedMention,
} from "../conversation/mention-attempt-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow } from "../threads/replies-fixture";
import { ThreadBody } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
});

const ROOT = "comment-1";
const REPLY = "comment-2";
const PERSON = { id: "alice@example.com", kind: "user" } as const;
const WHOLE_FAILURE = new RegExp(
  `^${MARLIN.title} · failed · ${GATE_REFUSAL}\\. Dispatch tried at .+ and gave up within a minute\\. A Retry is a new request: the agent may see this again, with a higher attempt number\\.\\s*RetryUse Aside insteadUse BTW instead$`
);

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: PERSON,
    body,
    broadcast_id: null,
    created_at: new Date(Date.now() - 6 * 60_000).toISOString(),
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

const threadRow: MyReplyThreadRow = {
  issue: { key: "CORE-1", title: "Roll out the canary" },
  kind: "comment",
  priority_from: null,
  read_through: "2026-10-12T00:30:00Z",
  ref: `/issues/CORE-1?comment=${ROOT}`,
  reply: {
    author: PERSON,
    created_at: "2026-10-12T00:00:00Z",
    first_line: "Is the rollout green?",
    id: ROOT,
    kind: "reply",
  },
  resolved_priority: null,
  subject: "Is the rollout green?",
  thread_id: ROOT,
  unread: false,
  unread_count: 0,
  version: 1,
};

function rootWith(deliveries: readonly CommentDelivery[]): Comment {
  return comment(ROOT, `Is the rollout green? ${MARLIN_MENTION}`, {
    deliveries: [...deliveries],
  });
}

interface Served {
  held?: Promise<void>;
  thread: [Comment, ...Comment[]];
}

function FedThread(): ReactNode {
  useEventFeed();
  return <ThreadBody thread={threadRow} />;
}

function openPage(page: ReactNode, before?: (client: QueryClient) => void): QueryClient {
  answerRequests(
    http.get("/api/v2/known-sessions", ({ request }) => {
      const items = new URL(request.url).searchParams
        .getAll("id")
        .filter((id) => id === MARLIN.session)
        .map((id) => ({ session_id: id, title: MARLIN.title }));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: PERSON.id });
  before?.(client);
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{page}</QueryClientProvider>
    </MemoryRouter>
  );
  return client;
}

function openThread(
  served: Served,
  before?: (client: QueryClient) => void,
  around: (page: ReactNode) => ReactNode = (page) => page
): QueryClient {
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getComment").mockImplementation(async () => {
      const [root, ...replies] = served.thread;
      await served.held;
      return { comment: root, replies };
    })
  );
  return openPage(around(<FedThread />), before);
}

const marlin: Agent = {
  capabilities: ["steer", "aside", "btw"],
  dir: "/work",
  host: "box",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: MARLIN.session,
  state: "live",
  title: MARLIN.title,
};

const directRow = agentRow(ROOT, {
  session: { id: MARLIN.session, name: MARLIN.title },
  subject: "Is the rollout green?",
  unread: false,
  unread_count: 0,
  unread_reply_ids: [],
});

function directPost(id: string, body: string, overrides: Partial<Comment>): Comment {
  return comment(id, body, { direct_session_id: MARLIN.session, issue_key: null, ...overrides });
}

function firstPost(...deliveries: CommentDelivery[]): Comment {
  return directPost(ROOT, "Is the rollout green?", { deliveries });
}

function laterPost(...deliveries: CommentDelivery[]): Comment {
  return directPost(REPLY, "Ask again.", {
    created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    deliveries,
    reply_to: ROOT,
  });
}

function openDirectThread([root, ...replies]: readonly [Comment, ...Comment[]]) {
  answerStatesRequests([marlin]);
  const read = spyOn(api, "listAgentComments").mockResolvedValue([
    { ...root, replies, unread: false },
  ]);
  restores.push(read);
  openPage(<ThreadBody thread={directRow} />);
  return read;
}

const turnOf = (id: string): HTMLElement => {
  const turn = document.querySelector<HTMLElement>(`[data-inbox-thread-turn="${id}"]`);
  if (turn === null) throw new Error(`the thread draws no turn ${id}`);
  return turn;
};

const deliveriesOf = (scope: HTMLElement) =>
  within(scope).queryByRole("list", { name: "Mention deliveries" });

async function drawnDeliveries(scope: () => HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const found = deliveriesOf(scope());
    if (found === null) throw new Error("the turn says nothing of its mention");
    return found;
  });
}

async function drawnThread(): Promise<void> {
  await screen.findByText(/Is the rollout green\?/);
}

test("a thread whose root's mention failed says so in the comment's own words under the root, with Retry", async () => {
  openThread({ thread: [rootWith([refusedMention(ROOT)])] });
  const list = await drawnDeliveries(() => turnOf(ROOT));
  await waitFor(() => expect(list.textContent ?? "").toMatch(WHOLE_FAILURE));
  expect(within(list).getByRole("button", { name: "Retry" })).toBeTruthy();
});

for (const [shape, root] of [
  ["whose mention arrived", rootWith([mentionAttempt(ROOT)])],
  [
    "whose root was deleted after its mention failed",
    {
      ...rootWith([refusedMention(ROOT)]),
      deleted_at: new Date(Date.now() - 60_000).toISOString(),
      deleted_by: PERSON,
    },
  ],
] as const) {
  test(`a thread ${shape} draws no mention line and no Retry`, async () => {
    openThread({ thread: [root] });
    await waitFor(() => expect(turnOf(ROOT)).toBeTruthy());
    expect(deliveriesOf(document.body)).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });
}

test("a reply's failed mention shows on the reply's turn and not the root's", async () => {
  const reply = comment(REPLY, `Ask again. ${MARLIN_MENTION}`, {
    created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    deliveries: [refusedMention(REPLY)],
    reply_to: ROOT,
  });
  openThread({ thread: [rootWith([mentionAttempt(ROOT)]), reply] });
  const list = await drawnDeliveries(() => turnOf(REPLY));
  expect(list).toHaveTextContent(`${MARLIN.title} · failed · ${GATE_REFUSAL}`);
  expect(deliveriesOf(turnOf(ROOT))).toBeNull();
});

for (const [answered, names] of [
  [ROOT, { reply_to: ROOT }],
  [REPLY, { answers: REPLY, reply_to: ROOT }],
] as const) {
  test(`a failed mention in ${answered === ROOT ? "the first post" : "a reply"} that its agent answered offers no Retry`, async () => {
    const reply = comment(REPLY, `Ask again. ${MARLIN_MENTION}`, {
      created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      deliveries: answered === REPLY ? [refusedMention(REPLY)] : [],
      reply_to: ROOT,
    });
    const answer = comment("comment-3", "It is green.", {
      author: { id: MARLIN.session, kind: "session" },
      created_at: new Date(Date.now() - 4 * 60_000).toISOString(),
      ...names,
    });
    openThread({
      thread: [rootWith(answered === ROOT ? [refusedMention(ROOT)] : []), reply, answer],
    });
    const list = await drawnDeliveries(() => turnOf(answered));
    await waitFor(() =>
      expect(list).toHaveTextContent(`${MARLIN.title} · failed · ${GATE_REFUSAL}`)
    );
    expect(within(list).queryByRole("button", { name: /Retry|instead|again/ })).toBeNull();
  });
}

test("an open thread draws a reply's failure when its delivery fails, and takes it away when somebody else's Retry arrives", async () => {
  const replied = (deliveries: CommentDelivery[]) =>
    comment(REPLY, `Ask again. ${MARLIN_MENTION}`, {
      created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      deliveries,
      reply_to: ROOT,
    });
  const served: Served = {
    thread: [rootWith([]), replied([mentionAttempt(REPLY, { state: "pending" })])],
  };
  const feeds: CorrectionFeed[] = [];
  const client = openThread(served, (made) => feeds.push(correctionFeed(made)));
  const [feed] = feeds;
  if (feed === undefined) throw new Error("the page has no event feed");
  restores.push({ mockRestore: () => feed.restore() });
  await drawnThread();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  feed.start();
  expect(deliveriesOf(document.body)).toBeNull();

  const failed = refusedMention(REPLY);
  served.thread = [rootWith([]), replied([failed])];
  setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
  feed.receive(deliveryEvent(failed));
  const list = await drawnDeliveries(() => turnOf(REPLY));
  expect(list).toHaveTextContent(GATE_REFUSAL);

  const taken = mentionAttempt(REPLY, { attempt: 2 });
  served.thread = [rootWith([]), replied([failed, taken])];
  setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
  feed.receive(deliveryEvent(taken));
  await waitFor(() => expect(deliveriesOf(turnOf(REPLY))).toBeNull());
});

test("Retry in a thread sends once, and the line goes once the server says the attempt was taken", async () => {
  const user = userEvent.setup();
  const served: Served = { thread: [rootWith([refusedMention(ROOT)])] };
  const answer = Promise.withResolvers<CommentDelivery>();
  const retry = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  restores.push(retry);
  openThread(served);
  const list = await drawnDeliveries(() => turnOf(ROOT));
  const button = within(list).getByRole("button", { name: "Retry" });
  await user.click(button);
  await user.click(button);
  expect(retry).toHaveBeenCalledTimes(1);
  expect(retry).toHaveBeenCalledWith(ROOT, MARLIN_TARGET, "steer", keyedAttempt);
  const taken = mentionAttempt(ROOT, { attempt: 2 });
  const reread = Promise.withResolvers<void>();
  served.held = reread.promise;
  served.thread = [rootWith([refusedMention(ROOT), taken])];
  await act(async () => {
    answer.resolve(taken);
    await answer.promise;
  });
  await waitFor(() => expect(deliveriesOf(turnOf(ROOT))).toBeNull());
  await act(async () => reread.resolve());
  expect(deliveriesOf(turnOf(ROOT))).toBeNull();
  expect(retry).toHaveBeenCalledTimes(1);
});

const OTTER = { session_id: "otter-session", target: "session:otter-session" };

const wordsOf = (row: HTMLElement) =>
  within(row)
    .getAllByRole("button")
    .map((button) => button.textContent);

test.each([
  ["Retry", "steer", [RETRYING, "Use Aside instead", "Use BTW instead"]],
  ["Use Aside instead", "aside", ["Retry", "Sending as Aside…", "Use BTW instead"]],
] as const)(
  "while %s of one of two failed mentions is out, only that button says so, and each other is held under its own words",
  async (name, mode, pressed) => {
    const user = userEvent.setup();
    const sent = spyOn(api, "createCommentDelivery").mockReturnValue(
      Promise.withResolvers<CommentDelivery>().promise
    );
    restores.push(sent);
    openThread({
      thread: [rootWith([refusedMention(ROOT), refusedMention(ROOT, OTTER)])],
    });
    const list = await drawnDeliveries(() => turnOf(ROOT));
    await waitFor(() => expect(list).toHaveTextContent(MARLIN.title));
    const [own, other, ...more] = within(list).getAllByRole("listitem");
    if (own === undefined || other === undefined) throw new Error("the list draws no two rows");
    expect(more).toHaveLength(0);
    await pressHeld(user, within(own).getByRole("button", { name }), {
      busy: { words: mode === "steer" ? RETRYING : "Sending as Aside…" },
      name,
      sent: () => sent.mock.calls.length,
    });
    expect(sent).toHaveBeenCalledWith(ROOT, MARLIN_TARGET, mode, keyedAttempt);
    expect(wordsOf(own)).toEqual([...pressed]);
    expect(wordsOf(other)).toEqual(["Retry", "Use Aside instead", "Use BTW instead"]);
    for (const button of within(list).getAllByRole("button")) {
      expect(button, button.textContent ?? "").toHaveAttribute("aria-disabled", "true");
    }
  }
);

test("the focus of a Retry whose attempt was taken stays in the post it stood under", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<CommentDelivery>();
  restores.push(spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise));
  restores.push({ mockRestore: emulateChromiumFocusFixup() });
  const served: Served = { thread: [rootWith([refusedMention(ROOT)])] };
  openThread(served, undefined, (page) => <main>{page}</main>);
  const list = await drawnDeliveries(() => turnOf(ROOT));
  const retry = within(list).getByRole("button", { name: "Retry" });
  act(() => retry.focus());
  await user.keyboard("{Enter}");
  const taken = mentionAttempt(ROOT, { attempt: 2 });
  served.thread = [rootWith([refusedMention(ROOT), taken])];
  await act(async () => answer.resolve(taken));
  await waitFor(() => expect(deliveriesOf(turnOf(ROOT))).toBeNull());
  await afterFrameAndTasks();
  expect(turnOf(ROOT).contains(document.activeElement), focusedName(retry, "Retry")).toBe(true);
});

test("a Retry in a thread that fails again keeps the line with the new reason and Retry", async () => {
  const user = userEvent.setup();
  const again = "refused again by the test's gate";
  const second = refusedMention(ROOT, { attempt: 2, error: again });
  const served: Served = { thread: [rootWith([refusedMention(ROOT)])] };
  const reread = Promise.withResolvers<void>();
  const retry = spyOn(api, "createCommentDelivery").mockImplementation(async () => {
    served.held = reread.promise;
    served.thread = [rootWith([refusedMention(ROOT), second])];
    return second;
  });
  restores.push(retry);
  openThread(served);
  const list = await drawnDeliveries(() => turnOf(ROOT));
  await user.click(within(list).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(deliveriesOf(turnOf(ROOT))).toHaveTextContent(again));
  const kept = await drawnDeliveries(() => turnOf(ROOT));
  expect(kept).not.toHaveTextContent(GATE_REFUSAL);
  expect(within(kept).getAllByRole("listitem")).toHaveLength(1);
  expect(within(kept).getByRole("button", { name: "Retry" })).not.toHaveAttribute("aria-disabled");
  await act(async () => reread.resolve());
  expect(deliveriesOf(turnOf(ROOT))).toHaveTextContent(again);
  expect(retry).toHaveBeenCalledTimes(1);
});

for (const [place, failed, thread] of [
  ["the first post", ROOT, [firstPost(refusedMention(ROOT))]],
  ["a later post", REPLY, [firstPost(mentionAttempt(ROOT)), laterPost(refusedMention(REPLY))]],
] as const) {
  test(`${place} of a direct thread whose send failed says so once under it, with the reason and one Retry`, async () => {
    openDirectThread(thread);
    const list = await drawnDeliveries(() => turnOf(failed));
    await waitFor(() => expect(list.textContent ?? "").toMatch(WHOLE_FAILURE));
    expect(screen.getAllByRole("list", { name: "Mention deliveries" })).toHaveLength(1);
    expect(within(list).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  });

  test(`Retry under ${place} of a direct thread sends that post once, and the line goes once the server says the attempt was taken`, async () => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<CommentDelivery>();
    const retry = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
    restores.push(retry);
    const read = openDirectThread(thread);
    const list = await drawnDeliveries(() => turnOf(failed));
    const button = within(list).getByRole("button", { name: "Retry" });
    await user.click(button);
    await user.click(button);
    expect(retry).toHaveBeenCalledTimes(1);
    expect(retry).toHaveBeenCalledWith(failed, MARLIN_TARGET, "steer", keyedAttempt);
    const reads = read.mock.calls.length;
    read.mockReturnValue(Promise.withResolvers<AgentCommentRow[]>().promise);
    await act(async () => {
      answer.resolve(mentionAttempt(failed, { attempt: 2 }));
      await answer.promise;
    });
    await waitFor(() => expect(deliveriesOf(turnOf(failed))).toBeNull());
    expect(read.mock.calls.length).toBe(reads + 1);
    expect(retry).toHaveBeenCalledTimes(1);
  });
}

test("a post of a direct thread that arrived draws no line beside one whose send failed", async () => {
  openDirectThread([firstPost(refusedMention(ROOT)), laterPost(mentionAttempt(REPLY))]);
  await drawnDeliveries(() => turnOf(ROOT));
  expect(deliveriesOf(turnOf(REPLY))).toBeNull();
  expect(within(turnOf(REPLY)).queryByRole("button", { name: /Retry|instead|again/ })).toBeNull();
});

test("a failed post of a direct thread that its agent answered keeps its reason and offers no Retry", async () => {
  const answer = directPost("comment-3", "It is green.", {
    answers: REPLY,
    author: { id: MARLIN.session, kind: "session" },
    created_at: new Date(Date.now() - 4 * 60_000).toISOString(),
    reply_to: ROOT,
  });
  openDirectThread([firstPost(mentionAttempt(ROOT)), laterPost(refusedMention(REPLY)), answer]);
  const list = await drawnDeliveries(() => turnOf(REPLY));
  await waitFor(() => expect(list).toHaveTextContent(`${MARLIN.title} · failed · ${GATE_REFUSAL}`));
  expect(within(list).queryByRole("button", { name: /Retry|instead|again/ })).toBeNull();
});

test("a post of a direct thread that its agent took once and whose later attempt failed draws the live note and the failure", async () => {
  openDirectThread([
    firstPost(
      mentionAttempt(ROOT, { accepted_as: "user_turn" }),
      refusedMention(ROOT, { attempt: 2 })
    ),
  ]);
  const list = await drawnDeliveries(() => turnOf(ROOT));
  await waitFor(() => expect(list).toHaveTextContent(`${MARLIN.title} · failed · ${GATE_REFUSAL}`));
  expect(within(list).getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(within(turnOf(ROOT)).getByTestId("agent-reply-accepted")).toBeTruthy();
});

for (const [outcome, attempt, note] of [
  ["its agent accepted", { accepted_as: "user_turn" }, "agent-reply-refused"],
  ["a stop withdrew", { withdrawn_at: new Date().toISOString() }, "agent-reply-withdrawn"],
] as const) {
  test(`a post of a direct thread whose failed attempt ${outcome} keeps its one note and draws no mention line`, async () => {
    openDirectThread([firstPost(refusedMention(ROOT, attempt))]);
    expect(await screen.findByTestId(note)).toBeTruthy();
    expect(deliveriesOf(document.body)).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });
}
