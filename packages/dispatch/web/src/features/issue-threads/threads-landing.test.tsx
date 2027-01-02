import { afterEach, expect, spyOn } from "bun:test";
import type { Actor, Comment, MessageRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { issueAsksQuery, issueCommentsQuery, issueMessagesQuery } from "../../api/queries";
import type { ItemLanding } from "../issue/useItemLanding";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { commentQuery, messageQuery } from "../refs/reference-target";
import { useThreadsLanding } from "./threads-landing";

afterEach(() => {
  cleanup();
});

interface Landing {
  readonly client?: QueryClient;
  readonly history?: boolean;
  readonly inDocument?: boolean;
  readonly landing?: ItemLanding;
  readonly path: string;
  readonly search?: string;
  readonly threads: boolean;
}

function Probe({
  history = false,
  inDocument = false,
  landing,
  path,
  search = "",
  threads,
}: Landing): ReactNode {
  const route = parseIssuePath(path);
  if (route === undefined) throw new Error(`${path} names no route`);
  const { to, waits } = useThreadsLanding(route, landing, threads, search, inDocument, history);
  return <p data-testid="landing">{to ?? (waits ? "waits" : "stays")}</p>;
}

function landingOf({ client = new QueryClient(), ...landing }: Landing): string | null {
  render(
    <QueryClientProvider client={client}>
      <Probe {...landing} />
    </QueryClientProvider>
  );
  const shown = screen.getByTestId("landing").textContent;
  cleanup();
  return shown;
}

test("a handoff's address opens that handoff in the Threads tab where the issue has the tab, keeps the switches of its address, and stays where it is otherwise", () => {
  const path = buildIssuePath({ handoffId: "handoff-7", key: "CORE-1", kind: "handoff" });
  const record = buildIssuePath({ key: "CORE-1", kind: "threads", record: "handoff-7" });
  expect(landingOf({ path, threads: true })).toBe(record);
  expect(landingOf({ path, search: "?threads=1", threads: true })).toBe(`${record}?threads=1`);
  expect(landingOf({ path, search: "?conversation=tree&q=x", threads: true })).toBe(
    `${record}?conversation=tree`
  );
  expect(landingOf({ path, threads: false })).toBe("stays");
});

test("an ask in a document opens its thread in the Threads tab from its own address, and leaves the page to the document when o asked for it; an ask in no document opens its thread either way", () => {
  const path = buildIssuePath({ id: "ask-1", key: "CORE-1", kind: "ask" });
  const thread = buildIssuePath({ key: "CORE-1", kind: "threads", record: "ask-1" });
  const inSpec: ItemLanding = { id: "ask-1", kind: "redirect", to: "/issues/CORE-1/spec#b-far" };
  expect(landingOf({ landing: inSpec, path, threads: true })).toBe(thread);
  expect(landingOf({ inDocument: true, landing: inSpec, path, threads: true })).toBe("stays");
  expect(
    landingOf({ inDocument: true, landing: { id: "ask-1", kind: "turn" }, path, threads: true })
  ).toBe(thread);
  const moved: ItemLanding = {
    id: "ask-1",
    kind: "redirect",
    owner: "CORE-2",
    to: "/issues/CORE-2/ask/ask-1",
  };
  expect(landingOf({ landing: moved, path, threads: true })).toBe("stays");
  expect(landingOf({ inDocument: true, landing: inSpec, path, threads: false })).toBe("stays");
});

const KEY = "CORE-1";
const PERSON: Actor = { id: "alice", kind: "user" };
const AGENT: Actor = { id: "planner", kind: "session" };
const DAEMON: Actor = { id: "legion-daemon:CORE", kind: "session" };

function comment(id: string, author: Actor, reply_to: string | null = null): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author,
    body: `The words of ${id}.`,
    created_at: "2026-11-05T01:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function message(
  id: string,
  author: Actor,
  in_reply_to: string | null = null
): MessageRead["message"] {
  return {
    author,
    body: `The words of ${id}.`,
    broadcast_id: null,
    created_at: "2026-11-05T01:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to,
    issue_key: KEY,
    reply_block: null,
    target: null,
  };
}

const COMMENTS = [
  comment("c-agents", AGENT),
  comment("c-person", PERSON),
  comment("c-agent-reply", AGENT, "c-person"),
];
const MESSAGES: MessageRead[] = [
  { message: message("m-daemon", DAEMON), replies: [message("m-daemon-reply", AGENT, "m-daemon")] },
  { message: message("m-agents", AGENT), replies: [] },
];

function heldTurns({ issueReads = true } = {}): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  for (const one of COMMENTS) {
    client.setQueryData(commentQuery(one.id).queryKey, { comment: one, replies: [] });
  }
  for (const one of MESSAGES.flatMap((thread) => [thread.message, ...(thread.replies ?? [])])) {
    client.setQueryData(messageQuery(KEY, one.id).queryKey, { message: one, replies: [] });
  }
  if (issueReads) {
    client.setQueryData(issueCommentsQuery(KEY).queryKey, COMMENTS);
    client.setQueryData(issueMessagesQuery(KEY).queryKey, MESSAGES);
    client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  }
  return client;
}

const turn = (id: string): ItemLanding => ({ id, kind: "turn" });

const threadOf = (record: string) => buildIssuePath({ key: KEY, kind: "threads", record });

test.each([
  ["an agent's comment tied to no text", "comment", "c-agents", "c-agents", true],
  ["the root of a thread the Legion daemon began", "message", "m-daemon", "m-daemon", true],
  ["a reply in a thread the Legion daemon began", "message", "m-daemon-reply", "m-daemon", true],
  ["a person's comment", "comment", "c-person", "c-person", false],
  ["an agent's reply in a thread a person wrote in", "comment", "c-agent-reply", "c-person", false],
  ["a message of a thread agents began", "message", "m-agents", "m-agents", false],
] as const)(
  "where Details holds the history, the address of %s stays on the page when the history holds it and opens its thread in Threads otherwise; today's page opens Threads",
  (_, kind, id, thread, inHistory) => {
    const path = buildIssuePath({ id, key: KEY, kind });
    const client = heldTurns();
    expect(landingOf({ client, history: true, landing: turn(id), path, threads: true })).toBe(
      inHistory ? "stays" : threadOf(thread)
    );
    expect(landingOf({ client, landing: turn(id), path, threads: true }), "on today's page").toBe(
      threadOf(thread)
    );
  }
);

test.each([
  ["a person's comment", "comment", "c-person", threadOf("c-person")],
  ["the root of a thread the Legion daemon began", "message", "m-daemon", "stays"],
] as const)(
  "where Details holds the history, the address of %s waits for the issue's reads it needs, then lands",
  async (_, kind, id, lands) => {
    const comments = Promise.withResolvers<Comment[]>();
    const messages = Promise.withResolvers<MessageRead[]>();
    const reads = [
      spyOn(api, "listComments").mockReturnValue(comments.promise),
      spyOn(api, "listIssueAsks").mockResolvedValue([]),
      spyOn(api, "listIssueMessages").mockReturnValue(messages.promise),
    ];
    try {
      render(
        <QueryClientProvider client={heldTurns({ issueReads: false })}>
          <Probe history landing={turn(id)} path={buildIssuePath({ id, key: KEY, kind })} threads />
        </QueryClientProvider>
      );
      expect(screen.getByTestId("landing").textContent, "the landing did not wait").toBe("waits");
      await act(async () => {
        comments.resolve(COMMENTS);
        messages.resolve(MESSAGES);
        await Promise.all([comments.promise, messages.promise]);
      });
      expect(screen.getByTestId("landing").textContent).toBe(lands);
    } finally {
      for (const read of reads) read.mockRestore();
    }
  }
);
