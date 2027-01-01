import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { onlineManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import ConversationTreeTab from "./ConversationTreeTab";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { FIRST_PAINT_WAIT_MS } from "./tree-first-paint";
import {
  askReadOf,
  conversationPage,
  IDS,
  KEY,
  onShortWait,
  sampleAsks,
  sampleNodes,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
});

const Q2 = `ask/${IDS.q2}`;
const POST = `comment/${IDS.post}`;
const R3 = `requirement/${IDS.r3}`;
/** An option of the open question Q2, which only the questions' read holds. */
const Q2_OPTION = "A narrow column";
/** Longer than any case here runs: a wait of this length is a wait that never ends. */
const NEVER_MS = 60_000;
const SHORT_MS = 150;
/** Testing Library's own wait is 1 s, the length of FIRST_PAINT_WAIT_MS, which the cases stretch and
 *  shorten; every wait here names its own, longer one, which neither change touches. */
const SEEN = { timeout: 3_000 } as const;

interface Reads {
  nodes: ConversationNode[];
  asks: number;
  tree: number;
  asksHeld: Promise<void>;
  refuseAsks: boolean;
  waitingOnAgent: boolean;
}

function reads(nodes: ConversationNode[] = sampleNodes()): Reads {
  return {
    asks: 0,
    asksHeld: Promise.resolve(),
    nodes,
    refuseAsks: false,
    tree: 0,
    waitingOnAgent: false,
  };
}

/** The post, its reply, its requirement and check, and the constraint: a tree without a question. */
function nodesWithoutQuestion(): ConversationNode[] {
  const kept = new Set<string>([IDS.post, IDS.reply2, IDS.r3, IDS.c2, IDS.constraint]);
  return sampleNodes().filter((node) => kept.has(node.id));
}

function pagesOf(nodes: readonly ConversationNode[]) {
  return { pageParams: [null], pages: [conversationPage(nodes)] };
}

function treeClient(): QueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 1 } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

interface Tab {
  readonly drawn: () => boolean;
  readonly row: (id: string) => HTMLElement;
  /** The words of the row Q2 in the first commit that drew the tree, or undefined before it. */
  readonly firstQ2: () => string | undefined;
}

const unmounts: (() => void)[] = [];
const restores: (() => void)[] = [];

afterEach(async () => {
  for (const unmount of unmounts.splice(0)) unmount();
  await act(() => Bun.sleep(0));
  for (const restore of restores.splice(0)) restore();
  onlineManager.setOnline(true);
});

function openTab(given: Reads, client: QueryClient, target: string | null = null): Tab {
  answerRequests(
    http.get("/api/v1/issues/:key/asks", async () => {
      given.asks += 1;
      await given.asksHeld;
      if (given.refuseAsks) {
        return Response.json({ code: "INTERNAL", error: "no questions" }, { status: 500 });
      }
      return Response.json(
        sampleAsks(given.nodes).map((ask) =>
          given.waitingOnAgent ? { ...ask, waiting_on: "agent" } : ask
        )
      );
    }),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(sampleAsks(given.nodes), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    given.tree += 1;
    return conversationPage(given.nodes);
  }) as never);
  restores.push(() => get.mockRestore());
  const container = document.body.appendChild(document.createElement("div"));
  let first: string | undefined;
  const watch = new MutationObserver(() => {
    if (first !== undefined || container.querySelector("[role=tree]") === null) return;
    first = container.querySelector(`[data-tree-row="${Q2}"]`)?.textContent ?? "";
  });
  watch.observe(container, { childList: true, subtree: true });
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey={KEY} target={target} />
      </KeymapProvider>
    </QueryClientProvider>,
    { container }
  );
  unmounts.push(() => {
    watch.disconnect();
    view.unmount();
    container.remove();
  });
  const row = (id: string): HTMLElement => {
    const found = container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  return {
    drawn: () => container.querySelector("[role=tree]") !== null,
    firstQ2: () => first,
    row,
  };
}

const rest = (ms: number) => act(() => Bun.sleep(ms));

/** Runs the body with the wait for the questions made endless, so that a tree drawn in it was drawn
 *  without that wait. */
const withoutTheWait = (body: () => Promise<void>) =>
  withShortWait(FIRST_PAINT_WAIT_MS, NEVER_MS, body);

test("a tree that holds a question is first drawn when the questions' read answers, with the question's options in that first paint", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    expect(tab.drawn(), "the tree was drawn before its questions' read answered").toBe(false);
    await act(async () => asks.resolve());
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    expect(tab.firstQ2(), "the first paint drew the question without its options").toContain(
      Q2_OPTION
    );
  });
});

test("a tree without a question is drawn while the questions' read is still out", async () => {
  await withoutTheWait(async () => {
    const given = reads(nodesWithoutQuestion());
    given.asksHeld = Promise.withResolvers<void>().promise;
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    expect(given.asks, "the questions' read was not out").toBe(1);
    expect(tab.row(POST)).toBeTruthy();
  });
});

test("a tree that holds a question is drawn at once when the questions' read has failed once, with its retry still to come", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    given.refuseAsks = true;
    const client = treeClient();
    client.setQueryDefaults(issueAsksQuery(KEY).queryKey, { retry: 1, retryDelay: NEVER_MS });
    const tab = openTab(given, client);
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    const state = client.getQueryState(issueAsksQuery(KEY).queryKey);
    expect([state?.status, state?.fetchFailureCount], "the read had not failed once").toEqual([
      "pending",
      1,
    ]);
    expect(tab.row(Q2).textContent).not.toContain(Q2_OPTION);
  });
});

test("a tree that holds a question is drawn at once when the questions' read waits for the network", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const client = treeClient();
    client.setQueryData(conversationTreeKey(KEY), pagesOf(given.nodes));
    onlineManager.setOnline(false);
    const tab = openTab(given, client);
    expect(tab.drawn(), "the tree waited for a read that waits for the network").toBe(true);
    await rest(100);
    expect(client.getQueryState(issueAsksQuery(KEY).queryKey)?.fetchStatus).toBe("paused");
  });
});

test("a tree that holds a question, whose questions are in the cache already, is drawn in its first paint with the options", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const client = treeClient();
    client.setQueryData(conversationTreeKey(KEY), pagesOf(given.nodes));
    client.setQueryData(issueAsksQuery(KEY).queryKey, sampleAsks(given.nodes));
    const tab = openTab(given, client);
    expect(tab.drawn(), "the first paint left the tree out").toBe(true);
    expect(tab.row(Q2).textContent).toContain(Q2_OPTION);
    await rest(100);
  });
});

test("a tree that holds a question, whose questions' read is slow, is drawn without the options after the wait, and the options come later", async () => {
  await onShortWait(FIRST_PAINT_WAIT_MS, SHORT_MS * 2, async () => {
    const given = reads();
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    expect(tab.drawn(), "the tree did not wait for the questions at all").toBe(false);
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    expect(tab.row(Q2).textContent).not.toContain(Q2_OPTION);
    await act(async () => asks.resolve());
    await waitFor(() => expect(tab.row(Q2).textContent).toContain(Q2_OPTION), SEEN);
  });
});

test("a later read of the questions never takes the tree away: the network comes back and the read goes out again", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    given.asksHeld = Promise.withResolvers<void>().promise;
    const client = treeClient();
    client.setQueryData(conversationTreeKey(KEY), pagesOf(given.nodes));
    onlineManager.setOnline(false);
    const tab = openTab(given, client);
    expect(tab.drawn()).toBe(true);
    const post = tab.row(POST);
    await act(async () => onlineManager.setOnline(true));
    await waitFor(() => expect(given.asks).toBe(1), SEEN);
    await rest(100);
    expect(client.getQueryState(issueAsksQuery(KEY).queryKey)?.fetchStatus).toBe("fetching");
    expect(tab.drawn(), "the read that went out again took the tree away").toBe(true);
    expect(tab.row(POST), "the tree was drawn anew").toBe(post);
  });
});

test("a later read of the tree that brings a question never takes the tree away while the questions' read is out", async () => {
  await withoutTheWait(async () => {
    const given = reads(nodesWithoutQuestion());
    given.asksHeld = Promise.withResolvers<void>().promise;
    const client = treeClient();
    const tab = openTab(given, client);
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    const post = tab.row(POST);
    given.nodes = [
      ...given.nodes,
      treeNode({ id: IDS.q2, kind: "ask", text: "How wide should the map be on a phone?" }),
    ];
    await act(() => client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(tab.row(Q2)).toBeTruthy(), SEEN);
    expect(tab.drawn()).toBe(true);
    expect(tab.row(POST), "the tree was drawn anew").toBe(post);
  });
});

test("the focus lands on the current row once the tree is drawn after its questions' read", async () => {
  await withoutTheWait(async () => {
    const given = reads(sampleNodes().filter((node) => node.id === IDS.q2 || node.id === IDS.post));
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    await act(async () => asks.resolve());
    await waitFor(() => expect(document.activeElement).toBe(tab.row(Q2)), SEEN);
    expect(tab.row(Q2).getAttribute("aria-selected")).toBe("true");
  });
});

test("an address lands on its row once the tree is drawn after its questions' read", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient(), R3);
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    await act(async () => asks.resolve());
    await waitFor(() => expect(document.activeElement).toBe(tab.row(R3)), SEEN);
    expect(tab.row(R3).getAttribute("aria-selected")).toBe("true");
  });
});

function entryOf(id: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-tree-map="${id}"]`);
  if (found === null) throw new Error(`Contents lists no entry ${id}`);
  return found;
}

const markedEntry = () =>
  document.querySelector('[data-tree-map][aria-current="true"]')?.getAttribute("data-tree-map");

test("the questions' answer that says a question waits for the agent, after the wait, clears its mark in Contents and leaves the current row where the tree opened", async () => {
  await onShortWait(FIRST_PAINT_WAIT_MS, SHORT_MS, async () => {
    const given = reads(sampleNodes().filter((node) => node.id === IDS.q2 || node.id === IDS.post));
    given.waitingOnAgent = true;
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const waits = () => entryOf(Q2).querySelector(`[role=img][aria-label="${TREE_WORDS.waits}"]`);
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(document.activeElement).toBe(tab.row(Q2)), SEEN);
    expect(markedEntry()).toBe(Q2);
    expect(waits()).not.toBeNull();
    await act(async () => asks.resolve());
    await waitFor(() => expect(waits()).toBeNull(), SEEN);
    expect(markedEntry(), "the current row moved when the questions arrived").toBe(Q2);
    expect(tab.row(Q2).getAttribute("aria-selected")).toBe("true");
    expect(document.activeElement).toBe(tab.row(Q2));
    expect(tab.row(Q2).textContent).toContain(Q2_OPTION);
  });
});
