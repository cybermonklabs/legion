import { afterEach, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { type ReactNode, useLayoutEffect } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type { MessageRead } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { KEY_REPORTS } from "./page-structure";
import { PRESET_NAMES, THREADS_WORDS } from "./page-words";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import ask404Body from "./threads/fixtures/ask-404.json";
import comment404Body from "./threads/fixtures/comment-404.json";
import messagesBareBody from "./threads/fixtures/messages-bare.json";
import messagesNoneBody from "./threads/fixtures/messages-none.json";
import { answerThreads, ISSUE, KEY, stubWindow } from "./threads/threads-view-fixture";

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

function Page({ hand }: { readonly hand: (pathname: string) => void }): ReactNode {
  const { pathname, search } = useLocation();
  useLayoutEffect(() => {
    hand(pathname);
  }, [hand, pathname]);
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
  const window = stubWindow(1440);
  const stubs = [...stubReads(), spyOn(api, "listAgents").mockResolvedValue([])];
  (api.listIssueMessages as Mock<typeof api.listIssueMessages>).mockImplementation(async () => [
    ...(await conversation),
  ]);
  answerThreads();
  const agents = messagesNoneBody as unknown as MessageThreadPage;
  answerRequests(
    http.get("/api/v1/asks/:id", () => Response.json(ask404Body, { status: 404 })),
    http.get("/api/v1/comments/:id", () => Response.json(comment404Body, { status: 404 })),
    http.get("/api/v1/messages/:id", () =>
      Response.json({ message: BETWEEN_AGENTS.message, replies: BETWEEN_AGENTS.replies })
    ),
    http.get("/api/v1/issues/:key/messages", ({ request }) =>
      new URL(request.url).searchParams.get("person") === "none" ? Response.json(agents) : undefined
    )
  );
  const held: Held = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ id, key: KEY, kind: "message" })]}>
      <AppProviders client={client}>
        <Page
          hand={(pathname) => {
            held.pathname = pathname;
          }}
        />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    held,
    done(): void {
      view.unmount();
      for (const stub of stubs) stub.mockRestore();
      window.restore();
    },
  };
}

const threadsView = () =>
  document.querySelector(`section[aria-label="${PRESET_NAMES.threads}"]`) ?? undefined;
const pressed = (name: string) =>
  [...document.querySelectorAll("[data-thread-choices] button")].find(
    (button) => button.textContent === name
  );

let drawn: DrawnMessage | undefined;

afterEach(() => {
  drawn?.done();
  drawn = undefined;
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("a message no view draws opens in Threads, its record open and the message focused", () => {
  test("a reply of a thread between agents opens its thread's record under Agents", async () => {
    const reply = BETWEEN_AGENTS.replies?.[0]?.id ?? "";
    drawn = drawMessage(reply);
    const at = drawn.held;
    await waitFor(() =>
      expect(at.pathname).toBe(
        buildIssuePath({ key: KEY, kind: "threads", record: BETWEEN_AGENTS.message.id })
      )
    );
    await waitFor(() =>
      expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
        "data-thread-record",
        BETWEEN_AGENTS.message.id
      )
    );
    expect(threadsView(), "the record opened outside Threads").toBeDefined();
    expect(pressed(THREADS_WORDS.choices.agents)).toHaveAttribute("aria-pressed", "true");
    await waitFor(() =>
      expect(document.activeElement, "the message is not focused").toBe(
        document.querySelector(`[data-thread-entry="${reply}"]`)
      )
    );
  });

  test("an agent's note opens its own record under All", async () => {
    drawn = drawMessage(NOTE.message.id);
    const at = drawn.held;
    await waitFor(() =>
      expect(at.pathname).toBe(
        buildIssuePath({ key: KEY, kind: "threads", record: NOTE.message.id })
      )
    );
    await waitFor(() =>
      expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
        "data-thread-record",
        NOTE.message.id
      )
    );
    expect(pressed(THREADS_WORDS.choices.all)).toHaveAttribute("aria-pressed", "true");
    await waitFor(() =>
      expect(document.activeElement, "the note is not focused").toBe(
        document.querySelector(`[data-thread-entry="${NOTE.message.id}"]`)
      )
    );
  });
});

for (const removed of [false, true]) {
  test(`a message address keeps its reader acts across the late Threads redirect with their control ${removed ? "removed by a live update" : "still focused"}`, async () => {
    const messages = Promise.withResolvers<readonly MessageRead[]>();
    drawn = drawMessage(NOTE.message.id, messages.promise);
    await waitFor(() => expect(api.listIssueMessages).toHaveBeenCalled());
    expect(threadsView()).toBeUndefined();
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
      await waitFor(() =>
        expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
          "data-thread-record",
          NOTE.message.id
        )
      );
      expect(document.querySelector(`[data-thread-entry="${NOTE.message.id}"]`)).not.toBeNull();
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
    expect(threadsView(), "the message opened in Threads").toBeUndefined();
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
    expect(threadsView(), "the message opened in Threads").toBeUndefined();
  });
});
