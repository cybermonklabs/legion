import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { onlineManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { focusAsLanding } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap } from "../../hooks/keymap";
import { moveTheBox, resetWhereThePageLeftIt } from "../../lib/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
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
  READ_MARK_ANSWERS,
  sampleAsks,
  sampleNodes,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { useFocusAtVisit, VisitFocusContext } from "./tree-replaces-list";
import type { TreeLoading } from "./tree-waits";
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
const Q2_OPTION = "A narrow column";
const NEVER_MS = 60_000;
const SHORT_MS = 150;
const SEEN = { timeout: 3_000 } as const;

interface Reads {
  nodes: ConversationNode[];
  asks: number;
  tree: number;
  asksHeld: Promise<void>;
  treeHeld: Promise<void>;
  refuseAsks: boolean;
  waitingOnAgent: boolean;
  person?: string;
}

function reads(nodes: ConversationNode[] = sampleNodes()): Reads {
  return {
    asks: 0,
    asksHeld: Promise.resolve(),
    nodes,
    refuseAsks: false,
    tree: 0,
    treeHeld: Promise.resolve(),
    waitingOnAgent: false,
  };
}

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
  readonly firstQ2: () => string | undefined;
  readonly retarget: (id: string | null) => void;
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

function openTab(
  given: Reads,
  client: QueryClient,
  target: string | null = null,
  Loading?: TreeLoading,
  visit?: Element | null
): Tab {
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", async () => {
      given.asks += 1;
      await given.asksHeld;
      if (given.refuseAsks) {
        return Response.json({ code: "INTERNAL", error: "no questions" }, { status: 500 });
      }
      return Response.json(
        sampleAsks(given.nodes).map((ask) =>
          given.waitingOnAgent
            ? { ...ask, waiting_on: "agent" }
            : { ...ask, waiting_on_person: given.person }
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
    await given.treeHeld;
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
        <VisitFocusContext.Provider value={visit}>
          <ConversationTreeTab Loading={Loading} isClosed={false} issueKey={KEY} target={at} />
        </VisitFocusContext.Provider>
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

test("a tree that waits for its questions' read draws what the page gives it to wait with, until the tree is drawn", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient(), null, ({ part }) => (
      <p data-testid="tree-waits">{part}</p>
    ));
    const waits = () => tab.box.querySelector('[data-testid="tree-waits"]')?.textContent === "tab";
    expect(waits(), "the tree's place stood empty before its read went out").toBe(true);
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    expect(waits(), "the tree's place stood empty while it waited").toBe(true);
    await act(async () => asks.resolve());
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    expect(waits(), "the frame stayed beside the drawn tree").toBe(false);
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

test("the first focus and its scroll into view come in the commit that draws the rows, so no frame shows the rows before the scroll", async () => {
  await withoutTheWait(async () => {
    const intoTree = watchScrollsIntoView();
    const given = reads(sampleNodes().filter((node) => node.id === IDS.q2 || node.id === IDS.post));
    const asks = Promise.withResolvers<void>();
    given.asksHeld = asks.promise;
    const tab = openTab(given, treeClient());
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(100);
    const frames: FrameRequestCallback[] = [];
    stub(globalThis, "requestAnimationFrame", (callback: FrameRequestCallback) =>
      frames.push(callback)
    );
    await act(async () => asks.resolve());
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    expect(document.activeElement, "the first focus waited for a frame").toBe(tab.row(Q2));
    expect(intoTree(), "the first focus scrolled no row into view").toBe(true);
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

test("an empty tree opens no first line with the caret over the control the reader moved to while its read was out", async () => {
  const given = reads([]);
  const held = Promise.withResolvers<void>();
  given.treeHeld = held.promise;
  const tab = openTab(given, treeClient());
  await waitFor(() => expect(given.tree).toBe(1), SEEN);
  const control = pageControl('<button type="button">Close</button>', "button");
  act(() => {
    pressKey(control, "M");
    control.focus();
  });
  await act(async () => held.resolve());
  await rest(300);
  expect(document.activeElement, "the empty tree's first line took the reader's focus").toBe(
    control
  );
  expect(tab.box.querySelector("textarea"), "the empty tree opened a first line").toBeNull();
});

function visitOver(entries: string[], index: number) {
  let go: NavigateFunction | undefined;
  let focus: Element | null | undefined;
  function Visit() {
    go = useNavigate();
    focus = useFocusAtVisit();
    return null;
  }
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={index}>
      <Visit />
    </MemoryRouter>
  );
  unmounts.push(() => view.unmount());
  return {
    at: () => focus,
    back: () => act(() => void go?.(-1)),
    to: (path: string, replace = false) => act(() => void go?.(path, { replace })),
  };
}

test("the focus at a visit's start is read at each new address and kept over an address the page replaces", () => {
  const link = pageControl('<a href="/issues/K">K</a>', "a");
  const field = pageControl('<input aria-label="Blocked by">', "input");
  const visit = visitOver(["/inbox"], 0);
  link.focus();
  visit.to("/issues/K");
  expect(visit.at(), "a new address read no focus at its start").toBe(link);
  field.focus();
  visit.to("/issues/K/conversation", true);
  expect(visit.at(), "an address the page replaced began a new visit").toBe(link);
  visit.to("/issues/L");
  expect(visit.at(), "a new address kept the last visit's focus").toBe(field);
});

for (const [holder, html, place, landed] of [
  ["a text field the reader pressed", '<input aria-label="Blocked by">', "input", false],
  [
    "open Details",
    '<aside data-details="" role="dialog"><button type="button">Close</button></aside>',
    "button",
    false,
  ],
  ["a heading another landing focused", '<h2 tabindex="-1">No child issues</h2>', "h2", true],
] as const) {
  test(`an empty tree opens no first line with the caret over ${holder} after the visit began and before the tree came`, async () => {
    const control = pageControl(html, place);
    if (landed) focusAsLanding(control);
    else control.focus();
    const given = reads([]);
    const tab = openTab(given, treeClient(), null, undefined, document.body);
    await waitFor(() => expect(given.tree).toBe(1), SEEN);
    await rest(300);
    expect(
      document.activeElement,
      `the empty tree's first line took the focus from ${holder}`
    ).toBe(control);
    expect(tab.box.querySelector("textarea"), "the empty tree opened a first line").toBeNull();
  });

  test(`the tree's first focus takes none from ${holder} after the visit began and before the tree came`, async () => {
    const control = pageControl(html, place);
    if (landed) focusAsLanding(control);
    else control.focus();
    const tab = openTab(reads(QUESTION_AND_POST()), treeClient(), null, undefined, document.body);
    await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
    await rest(300);
    expect(document.activeElement, `the tree's landing took the focus from ${holder}`).toBe(
      control
    );
  });
}

test("the tree's first focus goes to the current row when the focus still stands on the control it stood on when the visit began", async () => {
  const link = pageControl('<a href="/issues/K/conversation">Conversation</a>', "a");
  link.focus();
  const tab = openTab(reads(QUESTION_AND_POST()), treeClient(), null, undefined, link);
  await waitFor(() => expect(tab.drawn()).toBe(true), SEEN);
  await rest(300);
  expect(document.activeElement, "the tree's first focus did not come").toBe(tab.row(Q2));
});

test("after a Back, a composer the page focused before the tree came keeps the focus", async () => {
  const inbox = pageControl('<a href="/inbox">Inbox</a>', "a");
  const composer = pageControl('<textarea aria-label="Reply"></textarea>', "textarea");
  const visit = visitOver(["/issues/K", "/inbox"], 1);
  inbox.focus();
  visit.back();
  composer.focus();
  expect(visit.at(), "the Back's visit did not begin where the press stood").toBe(inbox);
  const given = reads([]);
  const tab = openTab(given, treeClient(), null, undefined, visit.at());
  await waitFor(() => expect(given.tree).toBe(1), SEEN);
  await rest(300);
  expect(
    document.activeElement,
    "the empty tree's first line took the focus from the composer"
  ).toBe(composer);
  expect(tab.box.querySelector("textarea"), "the empty tree opened a first line").toBeNull();
});

test("an address leaves the reader in the text field that took the focus while the tree waited", async () => {
  await withoutTheWait(async () => {
    const field = pageControl("<input aria-label='Issue title'>", "input");
    await drawAfter(R3, () => field.focus());
    expect(document.activeElement, "the landing took the reader out of the field").toBe(field);
  });
});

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

function stub(target: object, key: string, value: unknown): void {
  const was = Object.getOwnPropertyDescriptor(target, key);
  Object.defineProperty(target, key, { configurable: true, value, writable: true });
  restores.push(() =>
    was === undefined
      ? Reflect.deleteProperty(target, key)
      : Object.defineProperty(target, key, was)
  );
}

function scrolls(box: HTMLElement): void {
  box.style.overflowY = "auto";
  stub(box, "scrollHeight", 2_000);
  stub(box, "clientHeight", 500);
  stub(box, "scrollTop", 0);
}

function thePageScrolls(): void {
  stub(document.documentElement, "scrollHeight", 3_000);
  stub(document.documentElement, "clientHeight", 800);
  stub(window, "scrollY", 0);
  stub(window, "scrollBy", (_across: number, moved: number) => {
    (window as { scrollY: number }).scrollY += moved;
  });
}

interface Boxes {
  readonly tree: HTMLElement;
  readonly inTree: HTMLElement;
  readonly sidebar: HTMLElement;
  readonly link: HTMLElement;
  readonly field: HTMLElement;
}

const fire = (target: EventTarget, type: string): void => {
  target.dispatchEvent(new Event(type, { bubbles: true }));
};

const pressKey = (target: EventTarget, key: string): void => {
  target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key }));
};

function moves(box: HTMLElement, top: number): void {
  if (box === document.documentElement) {
    (window as { scrollY: number }).scrollY = top;
    document.dispatchEvent(new Event("scroll"));
    return;
  }
  box.scrollTop = top;
  box.dispatchEvent(new Event("scroll"));
}

function thePageMoves(box: HTMLElement): void {
  const page = box === document.documentElement;
  moveTheBox(page ? null : box, 120);
  (page ? document : box).dispatchEvent(new Event("scroll"));
}

const MOVERS = {
  both: "the reader and then the page move the tree's box",
  nothing: "nothing moves the tree's box",
  page: "the page moves the tree's box with its own scroll",
  program: "a program or the browser moves the tree's box, past the page's own scroll",
  reader: "the reader moves the tree's box",
} as const;

const LANDS = {
  focus: "leaves the reader's focus where it is",
  scroll: "leaves the reader's scroll",
  shows: "scrolls the row into view",
} as const;

type Cells = Partial<Record<keyof typeof MOVERS, keyof typeof LANDS>>;

const IN_THE_TREES_BOX: Cells = {
  both: "scroll",
  nothing: "shows",
  page: "shows",
  program: "scroll",
  reader: "scroll",
};
const ELSEWHERE: Cells = { nothing: "shows", page: "shows", program: "shows" };
const IN_A_CONTROL: Cells = { page: "focus", program: "focus" };

interface ReadersAct {
  readonly act: string;
  readonly does: (boxes: Boxes, key: string) => void;
  readonly keys?: readonly string[];
  readonly phone?: true;
  readonly cells: Cells;
}

const SCROLLING_KEYS = [" ", "ArrowDown", "ArrowUp", "End", "Home", "PageDown", "PageUp"];
const ONE_KEY = [" "];

const READERS_ACTS: readonly ReadersAct[] = [
  {
    act: "a wheel on the tree's box",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }) => fire(inTree, "wheel"),
  },
  {
    act: "a touch on the tree's box",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }) => fire(inTree, "touchstart"),
  },
  {
    act: "a press on the tree's box or its scroll bar",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }) => fire(inTree, "pointerdown"),
  },
  {
    act: "a key with nothing focused after a press in the tree's box",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }, key) => {
      fire(inTree, "pointerdown");
      pressKey(document.body, key);
    },
    keys: ONE_KEY,
  },
  {
    act: "a wheel in the sidebar, which scrolls it",
    cells: ELSEWHERE,
    does: ({ link, sidebar }) => {
      fire(link, "wheel");
      moves(sidebar, 80);
    },
  },
  {
    act: "a touch in the sidebar, which scrolls it",
    cells: ELSEWHERE,
    does: ({ link, sidebar }) => {
      fire(link, "touchstart");
      moves(sidebar, 80);
    },
  },
  {
    act: "a press on a link in the sidebar",
    cells: ELSEWHERE,
    does: ({ link }) => fire(link, "pointerdown"),
  },
  {
    act: "a drag of the sidebar's scroll bar",
    cells: ELSEWHERE,
    does: ({ sidebar }) => {
      fire(sidebar, "pointerdown");
      moves(sidebar, 80);
    },
  },
  {
    act: "a key with nothing focused after a press in the sidebar, which scrolls it",
    cells: ELSEWHERE,
    does: ({ link, sidebar }, key) => {
      fire(link, "pointerdown");
      pressKey(document.body, key);
      moves(sidebar, 80);
    },
    keys: ONE_KEY,
  },
  {
    act: "a key with the focus on a link in the sidebar",
    cells: IN_A_CONTROL,
    does: ({ link }, key) => {
      link.focus();
      pressKey(link, key);
    },
    keys: ONE_KEY,
  },
  {
    act: "a key with the focus in a field",
    cells: IN_A_CONTROL,
    does: ({ field }, key) => {
      field.focus();
      pressKey(field, key);
    },
    keys: ONE_KEY,
  },
  {
    act: "a key with nothing focused and no press, which scrolls the page and not the tree's box",
    cells: ELSEWHERE,
    does: (_boxes, key) => pressKey(document.body, key),
    keys: ONE_KEY,
  },
  {
    act: "a touch on the page",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }) => fire(inTree, "touchstart"),
    phone: true,
  },
  {
    act: "a press on the page",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }) => fire(inTree, "pointerdown"),
    phone: true,
  },
  {
    act: "a key with nothing focused and no press",
    cells: IN_THE_TREES_BOX,
    does: (_boxes, key) => pressKey(document.body, key),
    keys: SCROLLING_KEYS,
    phone: true,
  },
  {
    act: "a key with nothing focused after a press on the page",
    cells: IN_THE_TREES_BOX,
    does: ({ inTree }, key) => {
      fire(inTree, "pointerdown");
      pressKey(document.body, key);
    },
    keys: ONE_KEY,
    phone: true,
  },
  {
    act: "a key with nothing focused after a press in a box of the page that scrolls on its own, which the key scrolls",
    cells: ELSEWHERE,
    does: ({ link, sidebar }, key) => {
      fire(link, "pointerdown");
      pressKey(document.body, key);
      moves(sidebar, 80);
    },
    keys: ONE_KEY,
    phone: true,
  },
  {
    act: "Tab with nothing focused, which moves the focus and scrolls no box",
    cells: ELSEWHERE,
    does: () => pressKey(document.body, "Tab"),
    phone: true,
  },
  {
    act: "End with nothing focused, which the page takes for a shortcut of its own and no box scrolls with",
    cells: ELSEWHERE,
    does: () => {
      const binding = {
        effect: "moves nothing",
        id: "test-end",
        keys: "End",
        label: "A shortcut on End",
        run: () => {},
      } as const;
      restores.push(appKeymap.register("global", [binding]));
      pressKey(document.body, "End");
    },
    phone: true,
  },
];

function layOut(box: HTMLElement, phone: boolean): Boxes {
  const sidebar = pageControl('<nav><a href="#entry">An entry</a></nav>', "nav");
  scrolls(sidebar);
  if (phone) thePageScrolls();
  else scrolls(box);
  restores.push(resetWhereThePageLeftIt);
  return {
    field: pageControl('<input aria-label="Issue title">', "input"),
    inTree: box,
    link: sidebar.querySelector("a") ?? sidebar,
    sidebar,
    tree: phone ? document.documentElement : box,
  };
}

for (const { act: named, cells, does, keys, phone } of READERS_ACTS) {
  for (const key of keys ?? [""]) {
    for (const [mover, lands] of Object.entries(cells) as [
      keyof typeof MOVERS,
      keyof typeof LANDS,
    ][]) {
      const act = key === "" ? named : named.replace("a key", key === " " ? "Space" : key);
      test(`${phone === true ? "on a phone, " : ""}${act} while the tree waits, then ${MOVERS[mover]}: the landing ${LANDS[lands]}`, async () => {
        await withoutTheWait(async () => {
          const intoTree = watchScrollsIntoView();
          let chosen: Element | null = null;
          const tab = await drawAfter(R3, ({ box }) => {
            const boxes = layOut(box, phone === true);
            does(boxes, key);
            chosen = document.activeElement;
            if (mover === "reader" || mover === "both") moves(boxes.tree, 300);
            if (mover === "program") moves(boxes.tree, 120);
            if (mover === "page" || mover === "both") thePageMoves(boxes.tree);
          });
          if (lands === "focus") {
            expect(document.activeElement, "the landing took the reader's focus").toBe(chosen);
            expect(intoTree(), "the landing scrolled a row into view").toBe(false);
            return;
          }
          expect(document.activeElement).toBe(tab.row(R3));
          expect(intoTree(), `the landing did not ${LANDS[lands]}`).toBe(lands === "shows");
        });
      });
    }
  }
}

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

test("a link followed after the reader kept a field through the first paint moves the focus to its row", async () => {
  await withoutTheWait(async () => {
    const field = pageControl("<input aria-label='Issue title'>", "input");
    const tab = await drawAfter(null, () => field.focus());
    expect(document.activeElement, "the landing took the reader out of the field").toBe(field);
    const link = pageControl('<a href="#elsewhere">The post</a>', "a");
    act(() => link.focus());
    act(() => tab.retarget(POST));
    await waitFor(() => expect(document.activeElement).toBe(tab.row(POST)), SEEN);
    expect(tab.row(POST).getAttribute("aria-selected")).toBe("true");
  });
});

test("a row the reader picks from a control of the page before the landing has moved the focus keeps it, and the landing does not take it back", async () => {
  await withoutTheWait(async () => {
    const given = reads();
    const client = treeClient();
    client.setQueryData(conversationTreeKey(KEY), pagesOf(given.nodes));
    client.setQueryData(issueAsksQuery(KEY).queryKey, sampleAsks(given.nodes));
    const link = pageControl('<a href="#elsewhere">The post</a>', "a");
    const tab = openTab(given, client);
    act(() => link.focus());
    act(() => tab.retarget(POST));
    expect(document.activeElement, "the pick was lost").toBe(tab.row(POST));
    await rest(100);
    expect(document.activeElement, "the landing took the focus back").toBe(tab.row(POST));
  });
});

test("a link back to the row the page opened on moves the focus to it, from another row and from the tree without a row in its address", async () => {
  await withoutTheWait(async () => {
    for (const between of [POST, null]) {
      const tab = await drawAfter(R3, () => undefined);
      expect(document.activeElement).toBe(tab.row(R3));
      const link = pageControl('<a href="#elsewhere">The row</a>', "a");
      act(() => link.focus());
      act(() => tab.retarget(between));
      if (between !== null) {
        await waitFor(() => expect(document.activeElement).toBe(tab.row(between)), SEEN);
        act(() => link.focus());
      }
      act(() => tab.retarget(R3));
      await waitFor(() => expect(document.activeElement).toBe(tab.row(R3)), SEEN);
      for (const unmount of unmounts.splice(0)) unmount();
    }
  });
});

test("the tree does not open on a question that was handed to another person", async () => {
  await withoutTheWait(async () => {
    for (const [person, opens] of [
      ["alice", true],
      ["bob", false],
    ] as const) {
      const given = { ...reads(), person };
      const tab = openTab(given, treeClient());
      await waitFor(() => expect(tab.box.contains(document.activeElement)).toBe(true), SEEN);
      expect(document.activeElement === tab.row(Q2), `the question waits on ${person}`).toBe(opens);
      expect(markedEntry() === Q2, `Contents marks the question of ${person}`).toBe(opens);
      unmounts.pop()?.();
    }
  });
});
