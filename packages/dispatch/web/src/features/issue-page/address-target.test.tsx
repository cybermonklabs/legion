import { afterEach, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { MessageRead } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { movedThreads } from "../../__tests__/comment-fixture";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { KEY_REPORTS } from "./page-structure";
import { PRESET_NAMES } from "./page-words";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import comment404Body from "./threads/fixtures/comment-404.json";
import messagesBareBody from "./threads/fixtures/messages-bare.json";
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
  conversation: readonly MessageRead[] = CONVERSATION
): DrawnMessage {
  const window = stubWindow(1440);
  const stubs = [...stubReads(), spyOn(api, "listAgents").mockResolvedValue([])];
  const comments = movedThreads(conversation);
  (api.listComments as Mock<typeof api.listComments>).mockResolvedValue(comments);
  answerThreads();
  answerRequests(
    http.get("/api/v1/comments/:id", () => Response.json(comment404Body, { status: 404 }))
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
      window.restore();
    },
  };
}

const threadsView = () =>
  document.querySelector(`section[aria-label="${PRESET_NAMES.threads}"]`) ?? undefined;

let drawn: DrawnMessage | undefined;

afterEach(() => {
  drawn?.done();
  drawn = undefined;
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("a message of a thread only agents wrote in lands as a turn of the history", () => {
  for (const [name, id, conversation] of [
    ["a reply of a thread between agents", BETWEEN_AGENTS.replies?.[0]?.id ?? "", CONVERSATION],
    ["an agent's note", NOTE.message.id, CONVERSATION],
    [
      "the root of a thread the Legion daemon began",
      DAEMON_ALONE.message.id,
      [
        ...CONVERSATION.filter(({ message }) => message.id !== DAEMON_ALONE.message.id),
        DAEMON_ALONE,
      ],
    ],
  ] as const) {
    test(name, async () => {
      drawn = drawMessage(id, conversation);
      await waitFor(() =>
        expect(
          document.querySelector("[data-row-report]"),
          "the outline says nowhere that the thread is the agents' alone"
        ).toHaveTextContent(KEY_REPORTS.agents_thread)
      );
      expect(drawn.held.pathname).toBe(buildIssuePath({ id, key: KEY, kind: "message" }));
      expect(threadsView(), "the message opened in Threads").toBeUndefined();
    });
  }
});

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
