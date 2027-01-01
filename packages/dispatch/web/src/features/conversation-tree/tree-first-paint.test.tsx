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
import { ASKS_WAIT_MS } from "./tree-first-paint";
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
/** Testing Library's own wait is 1 s, the length of ASKS_WAIT_MS, which the cases stretch and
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
  /** Draws the tab again with another address, as a link in the page does. */
  readonly retarget: (id: string) => void;
  /** The box the tab is drawn in. */
  readonly box: HTMLElement;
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
  const tab = (at: string | null) => (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey={KEY} target={at} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  const view = render(tab(target), { container });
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
    box: container,
    drawn: () => container.querySelector("[role=tree]") !== null,
    firstQ2: () => first,
    retarget: (at) => view.rerender(tab(at)),
    row,
  };
}

const rest = (ms: number) => act(() => Bun.sleep(ms));

/** Runs the body with the wait for the questions made endless, so that a tree drawn in it was drawn
 *  without that wait. */
const withoutTheWait = (body: () => Promise<void>) => withShortWait(ASKS_WAIT_MS, NEVER_MS, body);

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
  await onShortWait(ASKS_WAIT_MS, SHORT_MS * 2, async () => {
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

test("an address lands on its row once the tree is drawn after its questions' read, and scrolls it into view", async () => {
  await withoutTheWait(async () => {
    const intoTree = watchScrollsIntoView();
    const given = reads();
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient(), R3);
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    await act(async () => asks.resolve());
    await waitFor(() => expect(document.activeElement).toBe(tab.row(R3)), SEEN);
    expect(tab.row(R3).getAttribute("aria-selected")).toBe("true");
    expect(intoTree(), "the landing scrolled no row into view").toBe(true);
  });
});

/** A control of the page beside the tab, where the reader can be busy while the tree waits. */
function pageControl(html: string, focused: string): HTMLElement {
  const box = document.body.appendChild(document.createElement("div"));
  box.innerHTML = html;
  unmounts.push(() => box.remove());
  const element = box.querySelector<HTMLElement>(focused);
  if (element === null) throw new Error(`no ${focused} in ${html}`);
  return element;
}

const QUESTION_AND_POST = () =>
  sampleNodes().filter((node) => node.id === IDS.q2 || node.id === IDS.post);

/** Opens the tab with its questions' read held, lets `meanwhile` act while the tree waits, then
 *  answers the read and rests past the frame of the first focus. */
async function drawAfter(target: string | null, meanwhile: (tab: Tab) => void): Promise<Tab> {
  const given = reads(target === null ? QUESTION_AND_POST() : sampleNodes());
  const asks = Promise.withResolvers<void>();
  given.asksHeld = asks.promise;
  const tab = openTab(given, treeClient(), target);
  await waitFor(() => expect(given.tree).toBe(1), SEEN);
  await rest(100);
  expect(tab.drawn(), "the tree was drawn before its questions' read answered").toBe(false);
  act(() => meanwhile(tab));
  await act(async () => asks.resolve());
  await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
  await rest(100);
  return tab;
}

const READER_BUSY = [
  ["a text field", '<textarea aria-label="Issue title"></textarea>', "textarea"],
  ["a button reached with Tab", '<button type="button">Edit title</button>', "button"],
  ["a link reached with Tab", '<a href="#elsewhere">Elsewhere</a>', "a"],
  [
    "an open menu",
    '<div role="menu"><div role="menuitem" tabindex="-1">Close</div></div>',
    "[role=menuitem]",
  ],
  [
    "an open dialog",
    '<div role="dialog" aria-label="Details" tabindex="-1"></div>',
    "[role=dialog]",
  ],
] as const;

for (const [busy, html, focused] of READER_BUSY) {
  test(`the tree's first focus leaves the reader in ${busy} that took the focus while the tree waited`, async () => {
    await withoutTheWait(async () => {
      const control = pageControl(html, focused);
      await drawAfter(null, () => control.focus());
      expect(document.activeElement, `the first focus took the reader out of ${busy}`).toBe(
        control
      );
    });
  });
}

test("the tree's first focus goes to the current row when the page itself put the focus on a place out of the tab order while the tree waited", async () => {
  await withoutTheWait(async () => {
    const place = pageControl('<main tabindex="-1"></main>', "main");
    const tab = await drawAfter(null, () => place.focus());
    expect(document.activeElement).toBe(tab.row(Q2));
  });
});

test("an address leaves the reader in the text field that took the focus while the tree waited", async () => {
  await withoutTheWait(async () => {
    const field = pageControl("<input aria-label='Issue title'>", "input");
    await drawAfter(R3, () => field.focus());
    expect(document.activeElement, "the landing took the reader out of the field").toBe(field);
  });
});

/** Records each element scrolled into view, and tells whether one is in the tree. */
function watchScrollsIntoView(): () => boolean {
  const scrolled: Element[] = [];
  const spy = spyOn(HTMLElement.prototype, "scrollIntoView").mockImplementation(function (
    this: HTMLElement
  ) {
    scrolled.push(this);
  });
  restores.push(() => spy.mockRestore());
  return () => scrolled.some((element) => element.closest("[role=tree]") !== null);
}

/** Makes `box` the box that scrolls the tree, as the page's scroll area is. */
function scrollsTheTree(box: HTMLElement): void {
  box.style.overflowY = "auto";
  Object.defineProperty(box, "scrollHeight", { configurable: true, value: 2_000 });
  Object.defineProperty(box, "clientHeight", { configurable: true, value: 500 });
}

test("an address lands on its row without scrolling it into view when a wheel on the tree's box scrolled it while the tree waited", async () => {
  await withoutTheWait(async () => {
    const intoTree = watchScrollsIntoView();
    const tab = await drawAfter(R3, ({ box }) => {
      scrollsTheTree(box);
      box.dispatchEvent(new Event("wheel", { bubbles: true }));
      box.dispatchEvent(new Event("scroll"));
    });
    expect(document.activeElement).toBe(tab.row(R3));
    expect(intoTree(), "the landing pulled back a reader who scrolled").toBe(false);
  });
});

const PAGES_OWN_SCROLLS = [
  [
    "a scroll of another box, after a wheel there",
    () => {
      const other = pageControl("<div></div>", "div");
      other.dispatchEvent(new Event("wheel", { bubbles: true }));
      other.dispatchEvent(new Event("scroll"));
    },
  ],
  [
    "a scroll the page makes itself of the tree's box",
    (box: HTMLElement) => box.dispatchEvent(new Event("scroll")),
  ],
] as const;

for (const [scroll, make] of PAGES_OWN_SCROLLS) {
  test(`an address lands on its row and scrolls it into view after ${scroll} while the tree waited`, async () => {
    await withoutTheWait(async () => {
      const intoTree = watchScrollsIntoView();
      const tab = await drawAfter(R3, ({ box }) => {
        scrollsTheTree(box);
        make(box);
      });
      expect(document.activeElement).toBe(tab.row(R3));
      expect(intoTree(), `${scroll} stopped the landing`).toBe(true);
    });
  });
}

function entryOf(id: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-tree-map="${id}"]`);
  if (found === null) throw new Error(`Contents lists no entry ${id}`);
  return found;
}

const markedEntry = () =>
  document.querySelector('[data-tree-map][aria-current="true"]')?.getAttribute("data-tree-map");

test("the questions' answer that says a question waits for the agent, after the wait, clears its mark in Contents and leaves the current row where the tree opened", async () => {
  await onShortWait(ASKS_WAIT_MS, SHORT_MS, async () => {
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

test("after the first paint, an address the reader follows from a link of the page lands on its row as before", async () => {
  await withoutTheWait(async () => {
    const tab = await drawAfter(null, () => undefined);
    expect(document.activeElement).toBe(tab.row(Q2));
    await rest(100);
    const link = pageControl('<a href="#elsewhere">The post</a>', "a");
    act(() => link.focus());
    act(() => tab.retarget(POST));
    await waitFor(() => expect(document.activeElement).toBe(tab.row(POST)), SEEN);
  });
});
