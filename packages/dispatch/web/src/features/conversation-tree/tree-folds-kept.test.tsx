import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import ConversationTreeTab from "./ConversationTreeTab";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { keptLinesSignedOut } from "./kept-lines";
import {
  askReadOf,
  conversationPage,
  KEY,
  READ_MARK_ANSWERS,
  sampleAsks,
  treeNode,
} from "./tree-fixtures";
import { keptFoldsEntry } from "./tree-folds";
import { TREE_WORDS } from "./tree-words";
import { keptLinesEntry } from "./unsaved-line";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  Reflect.deleteProperty(document, "visibilityState");
});

function pageIs(state: DocumentVisibilityState): void {
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
  act(() => {
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  });
}

const at = (minute: number) => `2026-12-20T10:${String(minute).padStart(2, "0")}:00Z`;

const post = (id: string, text: string, minute: number, parent: ConversationNode | null = null) =>
  treeNode({ id, kind: "comment", made_at: at(minute), text }, parent);

const P1 = "comment/c-p1";
const M1 = "comment/c-m1";
const T1 = "comment/c-t1";
const M2 = "comment/c-m2";
const P2 = "comment/c-p2";
const M3 = "comment/c-m3";
const T3 = "comment/c-t3";
const ASK = "ask/a-waits";
const UNDER_ASK = "comment/c-under-ask";

function projects({
  newest = false,
  added = false,
  waiting = false,
  heldOpen = false,
} = {}): ConversationNode[] {
  const p1 = post("c-p1", "Project one: the store", 1);
  const m1 = post("c-m1", "Milestone: readers agree", 2, p1);
  const t1 = post("c-t1", "Task: a lease per reader", newest ? 59 : 3, m1);
  const m2 = post("c-m2", "Milestone: the log keeps order", 4, p1);
  const p2 = post("c-p2", "Project two: the page", 20);
  const m3 = post("c-m3", "Milestone: nothing moves", 21, p2);
  const t3 = post("c-t3", "Task: fold by key", 22, m3);
  const more = added ? [post("c-new", "Milestone another person added", 30, p1)] : [];
  const ask = treeNode(
    { id: "a-waits", kind: "ask", made_at: at(23), text: "Which comes first?" },
    m3
  );
  const asked = waiting ? [ask] : [];
  const under = waiting && heldOpen ? [post("c-under-ask", "The store comes first.", 24, ask)] : [];
  return [p1, m1, t1, m2, p2, m3, t3, ...more, ...asked, ...under];
}

function levels(): ConversationNode[] {
  const top = post("c-top", "Priorities", 1);
  const a = post("c-a", "First project", 2, top);
  const a1 = post("c-a1", "Its milestone", 3, a);
  const b = post("c-b", "A project with nothing under it", 4, top);
  const c = post("c-c", "Third project", 5, top);
  const c1 = post("c-c1", "Its milestone", 6, c);
  const c2 = post("c-c2", "A task under it", 7, c1);
  const other = post("c-other", "Elsewhere", 30);
  return [top, a, a1, b, c, c1, c2, other];
}

interface Drawn {
  readonly row: (id: string) => HTMLElement;
  readonly rows: () => (string | null)[];
  readonly close: () => Promise<void>;
  readonly loadingFrame: () => void;
  readonly drawAgain: (target: string | null) => Promise<void>;
  readonly serve: (nodes: readonly ConversationNode[], held?: Promise<void>) => void;
  readonly readAgain: () => Promise<void>;
}

async function openTree(
  nodes: readonly ConversationNode[],
  {
    target = null,
    login = "alice",
    cached,
    held,
  }: {
    readonly target?: string | null;
    readonly login?: string;
    readonly cached?: readonly ConversationNode[];
    readonly held?: Promise<void>;
  } = {}
): Promise<Drawn> {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 1 } },
  });
  const asks = sampleAsks(nodes);
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json(asks)),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(asks, String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  if (cached !== undefined) {
    client.setQueryData(
      conversationTreeKey(KEY),
      { pageParams: [null], pages: [conversationPage([...cached])] },
      { updatedAt: Date.now() - 60_000 }
    );
  }
  let served = { held, nodes };
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    const answer = served;
    await answer.held;
    return conversationPage([...answer.nodes]);
  }) as never);
  const page = (shown: ReactNode) => (
    <QueryClientProvider client={client}>
      <KeymapProvider>{shown}</KeymapProvider>
    </QueryClientProvider>
  );
  const view = render(
    page(<ConversationTreeTab isClosed={false} issueKey={KEY} target={target} />)
  );
  const drawn = () =>
    waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
  await drawn();
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  const rows = () =>
    [...view.container.querySelectorAll("[data-tree-row]")].map((each) =>
      each.getAttribute("data-tree-row")
    );
  return {
    close: async () => {
      view.unmount();
      await act(() => Bun.sleep(0));
      get.mockRestore();
    },
    drawAgain: async (at) => {
      view.rerender(page(<ConversationTreeTab isClosed={false} issueKey={KEY} target={at} />));
      await drawn();
    },
    loadingFrame: () => view.rerender(page(<p>Loading issue…</p>)),
    readAgain: () =>
      act(async () => {
        await client.refetchQueries({ queryKey: conversationTreeKey(KEY) });
      }),
    row,
    rows,
    serve: (next, wait) => {
      served = { held: wait, nodes: next };
    },
  };
}

function everDrawn(id: string): () => boolean {
  const selector = `[data-tree-row="${id}"]`;
  let seen = false;
  const holds = (node: Node) =>
    node instanceof Element && (node.matches(selector) || node.querySelector(selector) !== null);
  const observer = new MutationObserver((records) => {
    for (const record of records) {
      if ([...record.addedNodes, ...record.removedNodes].some(holds)) seen = true;
    }
  });
  observer.observe(document.body, { childList: true, subtree: true });
  return () => {
    for (const record of observer.takeRecords()) {
      if ([...record.addedNodes, ...record.removedNodes].some(holds)) seen = true;
    }
    observer.disconnect();
    return seen || document.querySelector(selector) !== null;
  };
}

const kept = (login = "alice"): unknown =>
  JSON.parse(window.localStorage.getItem(keptFoldsEntry(login, KEY)) ?? "null");

const keep = (ids: readonly string[], login = "alice", issueKey = KEY) =>
  window.localStorage.setItem(keptFoldsEntry(login, issueKey), JSON.stringify(ids));

const foldMark = (row: HTMLElement): HTMLElement => {
  const mark = row.querySelector<HTMLElement>("[data-fold-mark]");
  if (mark === null) throw new Error("the row has no fold mark");
  return mark;
};

const menuActs = () =>
  [...(screen.queryByRole("menu")?.querySelectorAll("[data-tree-menu-act]") ?? [])].map((each) =>
    each.getAttribute("data-tree-menu-act")
  );

const menuItem = (words: string) =>
  screen.getByRole("menuitem", { name: new RegExp(`^${words}`, "u") });

async function openMenu(user: UserEvent, row: HTMLElement) {
  await user.click(row.querySelector<HTMLElement>("[data-tree-bullet]") ?? row);
  await waitFor(() => expect(menuActs()).not.toHaveLength(0));
}

test("a row the reader folded is folded when the page opens again, no frame draws what stands under it, a row another person added under it stays hidden, and the other project stays open", async () => {
  const user = userEvent.setup();
  const first = await openTree(projects());
  await user.click(foldMark(first.row(P1)));
  await waitFor(() => expect(first.rows()).not.toContain(M1));
  expect(first.rows()).toEqual([P1, P2, M3, T3]);
  await first.close();
  expect(kept()).toEqual([P1]);

  const drawnUnder = everDrawn(M1);
  const addedDrawn = everDrawn("comment/c-new");
  const again = await openTree(projects({ added: true }));
  await waitFor(() => expect(again.rows()).toContain(T3));
  expect(drawnUnder(), "the folded row's milestone is never drawn").toBe(false);
  expect(addedDrawn(), "a row added under the folded row is never drawn").toBe(false);
  expect(again.rows()).toEqual([P1, P2, M3, T3]);
  expect(again.row(P1).getAttribute("aria-expanded")).toBe("false");
  await again.close();
});

test("an unfold is kept too: the page opens again with the row open, and the entry is gone", async () => {
  keep([P1]);
  const user = userEvent.setup();
  const first = await openTree(projects());
  expect(first.rows()).toEqual([P1, P2, M3, T3]);
  await user.click(foldMark(first.row(P1)));
  await waitFor(() => expect(first.rows()).toContain(T1));
  await first.close();
  expect(kept()).toBeNull();

  const again = await openTree(projects());
  expect(again.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3]);
  await again.close();
});

test("a first visit opens everything: another person's folds and the reader's folds on another issue fold nothing", async () => {
  keep([P1, P2], "bob");
  keep([P1, P2], "alice", "CORE-2");
  const tree = await openTree(projects());
  expect(tree.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3]);
  await tree.close();
});

const documentFolds = (login = "alice") => `${keptLinesEntry(login, KEY)}:doc:spec:folds`;

test("the ids the tree no longer holds leave the entry when the page opens, and a document's folds under the same person and issue stay", async () => {
  keep([P1, "comment/c-gone"]);
  window.localStorage.setItem(documentFolds(), JSON.stringify(["block/b-1"]));
  const tree = await openTree(projects());
  await waitFor(() => expect(kept()).toEqual([P1]));
  await tree.close();
  expect(window.localStorage.getItem(documentFolds())).toBe(JSON.stringify(["block/b-1"]));
});

const NEW_ROOT = "comment/c-new-root";
const NEW_CHILD = "comment/c-new-child";

function withNewRoot(): ConversationNode[] {
  const root = post("c-new-root", "Project three: the log", 40);
  return [...projects(), root, post("c-new-child", "Milestone: one writer", 41, root)];
}

test("a fold kept for a row the cached tree does not hold yet stays kept while the read of the tree is out, after its answer brings the row folded, and when the page opens again", async () => {
  keep([NEW_ROOT]);
  const answer = Promise.withResolvers<void>();
  const tree = await openTree(withNewRoot(), { cached: projects(), held: answer.promise });
  expect(tree.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3]);
  await act(() => Bun.sleep(0));
  expect(kept(), "the cached tree took the fold away").toEqual([NEW_ROOT]);

  await act(async () => {
    answer.resolve();
    await answer.promise;
  });
  await waitFor(() => expect(tree.rows()).toContain(NEW_ROOT));
  expect(tree.rows()).not.toContain(NEW_CHILD);
  expect(tree.row(NEW_ROOT).getAttribute("aria-expanded")).toBe("false");
  await act(() => Bun.sleep(0));
  expect(kept(), "the answer took the fold away").toEqual([NEW_ROOT]);
  await tree.close();

  const again = await openTree(withNewRoot());
  expect(again.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3, NEW_ROOT]);
  expect(again.row(NEW_ROOT).getAttribute("aria-expanded")).toBe("false");
  await again.close();
});

const PROJECT_ONE = ["c-p1", "c-m1", "c-t1", "c-m2"];

test("a row that a read of the tree no longer holds loses its kept fold, though the cached tree held it", async () => {
  keep([P1, P2]);
  const answer = Promise.withResolvers<void>();
  const left = projects().filter((node) => !PROJECT_ONE.includes(node.id));
  const tree = await openTree(left, { cached: projects(), held: answer.promise });
  expect(tree.rows()).toEqual([P1, P2]);
  await act(() => Bun.sleep(0));
  expect(kept()).toEqual([P1, P2]);

  await act(async () => {
    answer.resolve();
    await answer.promise;
  });
  await waitFor(() => expect(tree.rows()).toEqual([P2]));
  await act(() => Bun.sleep(0));
  expect(kept(), "the read kept the fold of a row it does not hold").toEqual([P2]);
  await tree.close();
});

test("a hidden page trims no kept fold on a fresh read of the tree; shown again, it trims after the read that follows its return, not against the read it made while hidden", async () => {
  keep([P1, P2]);
  const left = projects().filter((node) => !PROJECT_ONE.includes(node.id));
  const tree = await openTree(projects());
  await act(() => Bun.sleep(0));
  expect(kept()).toEqual([P1, P2]);

  pageIs("hidden");
  tree.serve(left);
  await tree.readAgain();
  await waitFor(() => expect(tree.rows()).toEqual([P2]));
  await act(() => Bun.sleep(2));
  expect(kept(), "a hidden page trimmed the kept folds").toEqual([P1, P2]);

  const answer = Promise.withResolvers<void>();
  tree.serve(left, answer.promise);
  pageIs("visible");
  await act(() => Bun.sleep(2));
  expect(kept(), "the return trimmed against the read made while hidden").toEqual([P1, P2]);
  await act(async () => {
    answer.resolve();
    await answer.promise;
  });
  await waitFor(() => expect(kept(), "the read after the return trimmed nothing").toEqual([P2]));
  await tree.close();
});

test("signing out removes the person's folds of the tree and of a document with the rest of what the tree keeps for them, and no other person's", () => {
  keep([P1]);
  keep([P1], "bob");
  window.localStorage.setItem(documentFolds(), JSON.stringify(["block/b-1"]));
  window.localStorage.setItem(documentFolds("bob"), JSON.stringify(["block/b-1"]));
  keptLinesSignedOut("alice");
  expect(kept()).toBeNull();
  expect(window.localStorage.getItem(documentFolds())).toBeNull();
  expect(kept("bob")).toEqual([P1]);
  expect(window.localStorage.getItem(documentFolds("bob"))).toBe(JSON.stringify(["block/b-1"]));
});

test("an address to a row under folded rows opens their path and puts the focus on it, and the folds come back when the page opens without the address", async () => {
  keep([P1, M1]);
  const drawnHidden = everDrawn(T1);
  const addressed = await openTree(projects(), { target: T1 });
  expect(addressed.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3]);
  await waitFor(() => expect(document.activeElement).toBe(addressed.row(T1)));
  expect(drawnHidden()).toBe(true);
  expect(kept()).toEqual([P1, M1]);
  await addressed.close();

  const plain = await openTree(projects());
  expect(plain.rows()).toEqual([P1, P2, M3, T3]);
  await plain.close();
});

test("the path to the first question that waits on the reader is open when the page opens, the focus stands on it, and the fold is still kept", async () => {
  keep([P2]);
  const tree = await openTree(projects({ waiting: true }));
  expect(tree.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3, ASK]);
  await waitFor(() => expect(document.activeElement).toBe(tree.row(ASK)));
  expect(kept()).toEqual([P2]);
  await tree.close();
});

test("the reader's folds stay when the page takes the tree down for its Loading frame and draws it again at the address of another row, and the focus lands on that row", async () => {
  const user = userEvent.setup();
  const tree = await openTree(projects({ heldOpen: true, waiting: true }));
  expect(tree.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3, ASK, UNDER_ASK]);
  await user.click(foldMark(tree.row(ASK)));
  await user.click(foldMark(tree.row(P1)));
  await waitFor(() => expect(tree.rows()).toEqual([P1, P2, M3, T3, ASK]));

  tree.loadingFrame();
  expect(tree.rows()).toEqual([]);
  const milestoneDrawn = everDrawn(M1);
  const answerDrawn = everDrawn(UNDER_ASK);
  await tree.drawAgain(T3);
  expect(tree.rows()).toEqual([P1, P2, M3, T3, ASK]);
  expect(milestoneDrawn(), "the folded project's milestone is never drawn").toBe(false);
  expect(answerDrawn(), "the row under the folded question is never drawn").toBe(false);
  expect([P1, ASK].map((id) => tree.row(id).getAttribute("aria-expanded"))).toEqual([
    "false",
    "false",
  ]);
  await waitFor(() => expect(document.activeElement).toBe(tree.row(T3)));
  expect(tree.row(T3).getAttribute("aria-selected")).toBe("true");
  await tree.close();
});

test("with nothing waiting, the focus stands on the folded row that holds the newest row, never on a hidden row, and the fold stays", async () => {
  keep([P1]);
  const tree = await openTree(projects({ newest: true }));
  await waitFor(() => expect(document.activeElement).toBe(tree.row(P1)));
  expect(tree.rows()).toEqual([P1, P2, M3, T3]);
  await tree.close();
});

test("Fold the rows under it folds each row under it that has rows; Unfold all under it opens the row and every row under it; both are kept over a reload", async () => {
  const user = userEvent.setup();
  const top = "comment/c-top";
  const [a, a1, b, c, c1, c2, other] = ["a", "a1", "b", "c", "c1", "c2", "other"].map(
    (id) => `comment/c-${id}`
  ) as [string, string, string, string, string, string, string];
  const first = await openTree(levels());
  await openMenu(user, first.row(top));
  expect(menuActs()).toContain("foldUnder");
  expect(menuActs()).not.toContain("unfoldUnder");
  await user.click(menuItem(TREE_WORDS.menu.foldUnder));
  await waitFor(() => expect(first.rows()).toEqual([top, a, b, c, other]));
  expect([a, c].map((id) => first.row(id).getAttribute("aria-expanded"))).toEqual([
    "false",
    "false",
  ]);
  expect(first.row(top).getAttribute("aria-expanded")).toBe("true");
  await first.close();
  expect(kept()).toEqual([a, c]);

  const again = await openTree(levels());
  expect(again.rows()).toEqual([top, a, b, c, other]);
  await openMenu(user, again.row(top));
  expect(menuActs()).toContain("unfoldUnder");
  expect(menuActs(), "nothing under it is left to fold one level").not.toContain("foldUnder");
  await user.click(menuItem(TREE_WORDS.menu.unfoldUnder));
  await waitFor(() => expect(again.rows()).toEqual([top, a, a1, b, c, c1, c2, other]));
  await again.close();
  expect(kept()).toBeNull();

  keep([top, c1]);
  const deep = await openTree(levels());
  expect(deep.rows()).toEqual([top, other]);
  await openMenu(user, deep.row(top));
  await user.click(menuItem(TREE_WORDS.menu.unfoldUnder));
  await waitFor(() => expect(deep.rows()).toEqual([top, a, a1, b, c, c1, c2, other]));
  await deep.close();
  expect(kept()).toBeNull();
});

test("a row with no row under it that has rows offers neither command, and the words carry no tooltip", async () => {
  const user = userEvent.setup();
  const tree = await openTree(levels());
  await openMenu(user, tree.row("comment/c-a"));
  expect(menuActs()).not.toContain("foldUnder");
  expect(menuActs()).not.toContain("unfoldUnder");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
  await openMenu(user, tree.row("comment/c-top"));
  const item = menuItem(TREE_WORDS.menu.foldUnder);
  expect(item.getAttribute("title")).toBeNull();
  expect(item.querySelector("[title]")).toBeNull();
  await tree.close();
});

test("Shift+ArrowLeft folds the rows under the focused row one level, Shift+ArrowRight unfolds all under it, and both are kept", async () => {
  const user = userEvent.setup();
  const top = "comment/c-top";
  const tree = await openTree(levels());
  act(() => tree.row(top).focus());
  await waitFor(() => expect(tree.row(top).getAttribute("aria-selected")).toBe("true"));
  await user.keyboard("{Shift>}{ArrowLeft}{/Shift}");
  await waitFor(() =>
    expect(tree.rows()).toEqual([
      top,
      "comment/c-a",
      "comment/c-b",
      "comment/c-c",
      "comment/c-other",
    ])
  );
  expect(document.activeElement).toBe(tree.row(top));
  expect(kept()).toEqual(["comment/c-a", "comment/c-c"]);
  await user.keyboard("{Shift>}{ArrowRight}{/Shift}");
  await waitFor(() => expect(tree.rows()).toHaveLength(8));
  expect(document.activeElement).toBe(tree.row(top));
  expect(kept()).toBeNull();
  await tree.close();
});

test("z unfolds every row, also one the page opened for an address, and drops the entry", async () => {
  keep([P1, M3]);
  const user = userEvent.setup();
  const tree = await openTree(projects(), { target: T1 });
  await waitFor(() => expect(document.activeElement).toBe(tree.row(T1)));
  await user.keyboard("z");
  await waitFor(() => expect(tree.rows()).toEqual([P1, M1, T1, M2, P2, M3, T3]));
  expect(kept()).toBeNull();
  await tree.close();
});

test("a storage that refuses every write still folds and unfolds the row on the page", async () => {
  const refused = spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("It is full.", "QuotaExceededError");
  });
  try {
    const user = userEvent.setup();
    const tree = await openTree(projects());
    await user.click(foldMark(tree.row(P1)));
    await waitFor(() => expect(tree.rows()).toEqual([P1, P2, M3, T3]));
    await user.click(foldMark(tree.row(P1)));
    await waitFor(() => expect(tree.rows()).toContain(T1));
    await tree.close();
  } finally {
    refused.mockRestore();
  }
});
