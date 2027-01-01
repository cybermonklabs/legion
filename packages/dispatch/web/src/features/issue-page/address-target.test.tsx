import { afterEach, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type { MessageRead } from "../../api/types";
import ask404Body from "../issue-threads/fixtures/ask-404.json";
import comment404Body from "../issue-threads/fixtures/comment-404.json";
import messagesBareBody from "../issue-threads/fixtures/messages-bare.json";
import messagesNoneBody from "../issue-threads/fixtures/messages-none.json";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { KEY_REPORTS } from "./page-structure";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";

const KEY = "PDFD720CB-1";
const ISSUE = { ...issueDetails(), key: KEY, project: "PDFD720CB" };

const CONVERSATION = messagesBareBody as unknown as MessageRead[];

function threadOf(test: (thread: MessageRead) => boolean, what: string): MessageRead {
  const thread = CONVERSATION.find(test);
  if (thread === undefined) throw new Error(`The captured conversation holds no ${what}.`);
  return thread;
}

const BETWEEN_AGENTS = threadOf(
  ({ message }) => message.author.kind === "session" && message.target !== null,
  "thread between agents"
);
const NOTE = threadOf(
  ({ message, replies }) =>
    message.author.kind === "session" &&
    message.target === null &&
    message.author.id !== `legion-daemon:${ISSUE.project}` &&
    (replies ?? []).length === 0,
  "agent's note"
);
const DAEMON_ALONE = ((daemon: MessageRead): MessageRead => ({
  ...daemon,
  replies: (daemon.replies ?? []).filter((reply) => reply.author.kind !== "user"),
}))(
  threadOf(
    ({ message }) => message.author.id === `legion-daemon:${ISSUE.project}`,
    "thread the Legion daemon began"
  )
);
const PERSON = threadOf(
  ({ message, replies }) => message.author.kind === "user" && (replies ?? []).length > 0,
  "thread a person began"
);

interface Held {
  pathname?: string;
}

interface DrawnMessage {
  readonly held: Held;
  readonly done: () => void;
}

function Page({ held }: { readonly held: Held }): ReactNode {
  const { pathname, search } = useLocation();
  held.pathname = pathname;
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <StageSlot issue={ISSUE} route={route} />
    </ProvidersSlot>
  );
}

function drawMessage(
  id: string,
  conversation: readonly MessageRead[] | Promise<readonly MessageRead[]> = CONVERSATION
): DrawnMessage {
  const stubs = [...stubReads(), spyOn(api, "listAgents").mockResolvedValue([])];
  (api.listIssueMessages as Mock<typeof api.listIssueMessages>).mockImplementation(async () => [
    ...(await conversation),
  ]);
  const agents = messagesNoneBody as unknown as MessageThreadPage;
  const noThreads = () => Response.json({ before: null, remaining: 0, threads: [] });
  answerRequests(
    http.get("/api/v1/issues/:key", () => Response.json(ISSUE)),
    http.get("/api/v1/issues/:key/asks", noThreads),
    http.get("/api/v1/issues/:key/comments", noThreads),
    http.get("/api/v1/issues/:key/events", () => Response.json([])),
    http.get("/api/v1/me/replies", () => Response.json({ rows: [], total: 0 })),
    http.get("/api/v1/me/state", () => Response.json({})),
    http.get("/api/v1/asks/:id", () => Response.json(ask404Body, { status: 404 })),
    http.get("/api/v1/comments/:id", () => Response.json(comment404Body, { status: 404 })),
    http.get("/api/v1/handoffs/:id", () => Response.json(comment404Body, { status: 404 })),
    http.get("/api/v1/issues/:key/messages/:id", ({ params }) =>
      Response.json(
        CONVERSATION.find(({ message, replies }) =>
          [message, ...(replies ?? [])].some(({ id }) => id === params.id)
        )
      )
    ),
    http.get("/api/v1/messages/:id", () =>
      Response.json({ message: BETWEEN_AGENTS.message, replies: BETWEEN_AGENTS.replies })
    ),
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none"
        ? Response.json(agents)
        : noThreads()
    )
  );
  const held: Held = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ id, key: KEY, kind: "message" })]}>
      <AppProviders client={client}>
        <Page held={held} />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    held,
    done(): void {
      view.unmount();
      for (const stub of stubs) stub.mockRestore();
    },
  };
}

const threadsTab = () => document.querySelector("[data-issue-threads]") ?? undefined;

let drawn: DrawnMessage | undefined;

afterEach(() => {
  drawn?.done();
  drawn = undefined;
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test.each([
  ["a reply of a thread between agents", BETWEEN_AGENTS.replies?.[0]?.id ?? "", BETWEEN_AGENTS],
  ["an agent's note", NOTE.message.id, NOTE],
])("%s, which no view draws, opens its thread in the Threads tab", async (_what, id, thread) => {
  drawn = drawMessage(id);
  const at = drawn.held;
  await waitFor(() =>
    expect(at.pathname).toBe(
      buildIssuePath({ key: KEY, kind: "threads", record: thread.message.id })
    )
  );
  await waitFor(() => expect(threadsTab(), "the address drew no Threads tab").toBeDefined());
});

for (const removed of [false, true]) {
  test(`a message address keeps its reader acts across the late Threads redirect with their control ${removed ? "removed by a live update" : "still focused"}`, async () => {
    const messages = Promise.withResolvers<readonly MessageRead[]>();
    drawn = drawMessage(NOTE.message.id, messages.promise);
    await waitFor(() => expect(api.listIssueMessages).toHaveBeenCalled());
    expect(threadsTab()).toBeUndefined();
    const control = document.createElement("button");
    document.body.append(control);
    try {
      act(() => {
        document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true }));
        control.focus();
      });
      expect(control).toHaveFocus();
      if (removed) act(() => control.remove());
      await act(async () => messages.resolve(CONVERSATION));
      await waitFor(() => expect(threadsTab()).toBeDefined());
      await act(nextFrame);
      expect(document.activeElement).toBe(removed ? document.body : control);
    } finally {
      control.remove();
    }
  });
}

describe("every other message opens as on main", () => {
  test("a message of a thread the reader wrote in lands on its row in the outline", async () => {
    const reply = PERSON.replies?.[0]?.id ?? "";
    drawn = drawMessage(reply);
    await waitFor(() =>
      expect(
        document.querySelector(`[data-node-id="${reply}"]`),
        "the outline drew no row of it"
      ).not.toBeNull()
    );
    expect(drawn.held.pathname).toBe(buildIssuePath({ id: reply, key: KEY, kind: "message" }));
    expect(threadsTab(), "the message opened in Threads").toBeUndefined();
  });

  test("a message of a thread the Legion daemon began that only agents wrote in lands as main lands it", async () => {
    const id = DAEMON_ALONE.message.id;
    drawn = drawMessage(id, [
      ...CONVERSATION.filter(({ message }) => message.id !== id),
      DAEMON_ALONE,
    ]);
    await waitFor(() =>
      expect(
        document.querySelector("[data-row-report]"),
        "the outline says nowhere that the thread is the agents' alone"
      ).toHaveTextContent(KEY_REPORTS.agents_thread)
    );
    expect(drawn.held.pathname).toBe(buildIssuePath({ id, key: KEY, kind: "message" }));
    expect(threadsTab(), "the message opened in Threads").toBeUndefined();
  });
});
