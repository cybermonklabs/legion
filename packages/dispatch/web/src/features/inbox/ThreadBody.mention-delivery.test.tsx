import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import type { Comment, CommentDelivery, IssueDetails, MyReplyThreadRow } from "../../api/types";
import {
  GATE_REFUSAL,
  MARLIN,
  MARLIN_MENTION,
  MARLIN_TARGET,
  mentionAttempt,
  refusedMention,
} from "../conversation/mention-attempt-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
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
  `^${MARLIN.title} · failed · ${GATE_REFUSAL}\\. Dispatch tried at .+ and gave up within a minute\\. Retry sends it again\\.\\s*Retry$`
);

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: null,
    author: PERSON,
    body,
    created_at: new Date(Date.now() - 6 * 60_000).toISOString(),
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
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
  thread: [Comment, ...Comment[]];
}

function openThread(served: Served) {
  answerRequests(
    http.get("/api/v1/agents/known", ({ request }) =>
      Response.json({
        sessions: new URL(request.url).searchParams
          .getAll("id")
          .filter((id) => id === MARLIN.session)
          .map((id) => ({ session_id: id, title: MARLIN.title })),
      })
    )
  );
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getComment").mockImplementation(async () => {
      const [root, ...replies] = served.thread;
      return { comment: root, replies };
    })
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: PERSON.id });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadBody thread={threadRow} />
      </QueryClientProvider>
    </MemoryRouter>
  );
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

test("a thread whose root's mention failed says so in today's words under the root, with Retry", async () => {
  openThread({ thread: [rootWith([refusedMention(ROOT)])] });
  const list = await drawnDeliveries(() => turnOf(ROOT));
  await waitFor(() => expect(list.textContent ?? "").toMatch(WHOLE_FAILURE));
  expect(within(list).getByRole("button", { name: "Retry" })).toBeTruthy();
});

for (const [shape, deliveries] of [
  ["a delivered mention", [mentionAttempt(ROOT)]],
  ["a pending mention", [mentionAttempt(ROOT, { state: "pending" })]],
  [
    "a mention that failed and was then sent",
    [refusedMention(ROOT), mentionAttempt(ROOT, { attempt: 2 })],
  ],
  ["no mention", []],
] as const) {
  test(`a thread with ${shape} draws no mention line and no Retry`, async () => {
    openThread({ thread: [rootWith(deliveries)] });
    await drawnThread();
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
  served.thread = [rootWith([refusedMention(ROOT), taken])];
  await act(async () => {
    answer.resolve(taken);
    await answer.promise;
  });
  await waitFor(() => expect(deliveriesOf(turnOf(ROOT))).toBeNull());
  expect(retry).toHaveBeenCalledTimes(1);
});

test("a Retry in a thread that fails again keeps the line with the new reason and Retry", async () => {
  const user = userEvent.setup();
  const again = "refused again by the test's gate";
  const second = refusedMention(ROOT, { attempt: 2, error: again });
  const served: Served = { thread: [rootWith([refusedMention(ROOT)])] };
  const retry = spyOn(api, "createCommentDelivery").mockImplementation(async () => {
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
  expect(retry).toHaveBeenCalledTimes(1);
});
