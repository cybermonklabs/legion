import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Actor, Comment, MessageRead } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { commentDeliveryFields, movedThreads } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { KEY_REPORTS } from "../issue-page/page-structure";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { assembleTree } from "./assemble";
import ConversationTreeTab from "./ConversationTreeTab";
import { rowIdOf } from "./row-id";
import { AGENT, conversationPage, KEY, READ_MARK_ANSWERS, READER, treeNode } from "./tree-fixtures";
import { rowAboveTurn, type TreeTurn } from "./tree-turn";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore(): void }[] = [];

afterEach(async () => {
  cleanup();
  await act(() => Bun.sleep(0));
  for (const stub of restores.splice(0)) stub.mockRestore();
});

const DAEMON: Actor = { id: "legion-daemon:CORE", kind: "session" };

function comment(
  id: string,
  author: Actor,
  under: Partial<Pick<Comment, "answers" | "ask_id" | "reply_to">> = {}
): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author,
    body: `The words of ${id}.`,
    created_at: "2026-12-20T09:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...under,
  };
}

function message(id: string, in_reply_to: string | null = null): MessageRead["message"] {
  return {
    author: DAEMON,
    body: `The words of ${id}.`,
    broadcast_id: null,
    created_at: "2026-12-20T09:30:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to,
    issue_key: KEY,
    reply_block: null,
    target: null,
  };
}

const HEAD = comment("c-head", AGENT);
const REPLY = comment("c-reply", AGENT, { reply_to: HEAD.id });
const PERSON = comment("c-person", READER);
const LOOSE = comment("c-loose", READER);
const COMMENTS = [HEAD, REPLY, PERSON, LOOSE];
const DAEMONS: MessageRead = { message: message("m-daemon"), replies: [] };

const OPENING_ROW = rowIdOf("comment", "c-opening");
const HEAD_ROW = rowIdOf("comment", HEAD.id);
const PERSON_ROW = rowIdOf("comment", PERSON.id);

const NODES = [
  treeNode({
    id: "c-opening",
    kind: "comment",
    made_at: "2026-12-20T07:00:00Z",
    text: "The first post, where the tree opens.",
  }),
  treeNode({
    id: HEAD.id,
    kind: "comment",
    made_at: "2026-12-20T08:00:00Z",
    text: "An agent's post the tree draws.",
  }),
  treeNode({ author: [READER], id: PERSON.id, kind: "comment", text: "The reader's own post." }),
];

test("the row above a turn is the nearest comment or question the tree draws, and none when only turns it does not draw stand above it", () => {
  const ask = treeNode({ id: "a-ask", kind: "ask", text: "Which store keeps the order?" });
  const tree = assembleTree([ask, ...NODES]);
  const messages: MessageRead[] = [
    { message: message("m-root"), replies: [message("m-1", "m-root")] },
  ];
  const comments = [
    comment("c-under-ask", AGENT, { ask_id: ask.id }),
    comment("c-answer", AGENT, { answers: ask.id }),
    comment("c-deep", AGENT, { reply_to: "c-answer" }),
    REPLY,
    HEAD,
    ...movedThreads(messages),
  ];
  expect(
    ["c-under-ask", "c-deep", REPLY.id, "m-1", "m-root"].map((id) =>
      rowAboveTurn(tree, id, comments)
    )
  ).toEqual([rowIdOf("ask", ask.id), rowIdOf("ask", ask.id), HEAD_ROW, undefined, undefined]);
});

interface Drawn {
  readonly row: (id: string) => HTMLElement | null;
  readonly turnTo: (turn: TreeTurn | undefined) => void;
}

function drawTree(turn: TreeTurn | undefined, commentsHeld?: Promise<void>): Drawn {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, retryDelay: 1 } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER.id });
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    ...READ_MARK_ANSWERS
  );
  restores.push(
    spyOn(api, "get").mockImplementation((async (path: string) => {
      if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
      return conversationPage(NODES);
    }) as never),
    spyOn(api, "listComments").mockImplementation((async () => {
      await commentsHeld;
      return [...COMMENTS, ...movedThreads([DAEMONS])];
    }) as never)
  );
  const drawn = (now: TreeTurn | undefined) => (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab
          isClosed={false}
          issueKey={KEY}
          {...(now === undefined ? {} : { turn: now })}
        />
      </KeymapProvider>
    </QueryClientProvider>
  );
  const view = render(drawn(turn));
  return {
    row: (id) => view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`),
    turnTo: (now) => view.rerender(drawn(now)),
  };
}

const selected = () =>
  [...document.querySelectorAll("[data-tree-row][aria-selected=true]")].map((row) =>
    row.getAttribute("data-tree-row")
  );
const notes = () =>
  [...document.querySelectorAll("[data-tree-told], [data-tree-refusal]")].map(
    (one) => one.textContent
  );

async function landedWithNote(tree: Drawn, id: string, what: string): Promise<void> {
  await waitFor(() => expect(selected(), `${what} landed on no row or another one`).toEqual([id]));
  await waitFor(() =>
    expect(document.activeElement, `${what} left the focus off the row`).toBe(tree.row(id))
  );
  expect(
    document.querySelector("[data-tree-refusal]"),
    `${what} drew its note as a refusal`
  ).toBeNull();
  expect(
    tree.row(id)?.querySelector("[data-tree-told]")?.textContent,
    `${what} said nothing at the row`
  ).toBe(KEY_REPORTS.agents_thread);
  expect(
    tree.row(id)?.querySelector("[data-tree-note]")?.textContent,
    `${what} told a screen reader nothing`
  ).toBe(KEY_REPORTS.agents_thread);
  expect(notes(), `${what} said it at more than one row`).toHaveLength(1);
}

test("a daemon's message the tree does not draw, addressed, lands the tree on its own landing row with the note that the thread is in the history, which stays at that row when the reader moves to another row, so no row under it moves", async () => {
  const user = userEvent.setup();
  const tree = drawTree({ id: DAEMONS.message.id, kind: "message" });
  await landedWithNote(tree, OPENING_ROW, "the daemon's message");
  expect(tree.row(rowIdOf("comment", DAEMONS.message.id)), "the tree drew the message").toBeNull();
  await user.keyboard("j");
  await waitFor(() => expect(selected()).toEqual([HEAD_ROW]));
  expect(
    tree.row(OPENING_ROW)?.querySelector("[data-tree-told]")?.textContent,
    "the note left its row as the reader moved on, and every row under it moved up"
  ).toBe(KEY_REPORTS.agents_thread);
  expect(notes(), "the note went to another row as the reader moved on").toHaveLength(1);
});

test("an agent's reply the tree does not draw, addressed, lands on the row it answers with the note, and waits for the reads before it lands anywhere", async () => {
  const comments = Promise.withResolvers<void>();
  const tree = drawTree({ id: REPLY.id, kind: "comment" }, comments.promise);
  await waitFor(() => expect(tree.row(PERSON_ROW)).not.toBeNull());
  await act(() => Bun.sleep(30));
  expect(selected(), "the tree landed before it knew where the turn stands").toEqual([]);
  comments.resolve();
  await landedWithNote(tree, HEAD_ROW, "the agent's reply");
});

test("a turn followed after the tree opened moves the landing to the row above it with the note", async () => {
  const tree = drawTree(undefined);
  await waitFor(() => expect(selected()).toEqual([OPENING_ROW]));
  expect(notes()).toEqual([]);
  tree.turnTo({ id: REPLY.id, kind: "comment" });
  await landedWithNote(tree, HEAD_ROW, "the followed reply");
});

test.each([
  [
    "a person's comment the tree does not draw and the history does not hold",
    LOOSE.id,
    OPENING_ROW,
  ],
  ["a history turn the tree draws itself", HEAD.id, HEAD_ROW],
] as const)("%s, addressed, lands with no note", async (_, id, row) => {
  const tree = drawTree({ id, kind: "comment" });
  await waitFor(() => expect(selected()).toEqual([row]));
  await waitFor(() => expect(document.activeElement).toBe(tree.row(row)));
  await act(() => Bun.sleep(30));
  expect(notes()).toEqual([]);
});

test("a thread whose reads answer after the reader went to a field selects its row with the note and leaves the focus in the field, and a thread followed later takes the focus", async () => {
  const comments = Promise.withResolvers<void>();
  const tree = drawTree({ id: REPLY.id, kind: "comment" }, comments.promise);
  await waitFor(() => expect(tree.row(PERSON_ROW)).not.toBeNull());
  await act(() => Bun.sleep(50));
  const field = document.body.appendChild(document.createElement("input"));
  try {
    act(() => field.focus());
    comments.resolve();
    await waitFor(() => expect(notes()).toEqual([KEY_REPORTS.agents_thread]));
    await act(() => Bun.sleep(50));
    expect(selected()).toEqual([HEAD_ROW]);
    expect(document.activeElement, "the thread took the reader out of the field").toBe(field);
    tree.turnTo({ id: HEAD.id, kind: "comment" });
    await waitFor(() => expect(document.activeElement).toBe(tree.row(HEAD_ROW)));
  } finally {
    field.remove();
  }
});
