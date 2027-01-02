import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import {
  askReadOf,
  conversationPage,
  READ_MARK_ANSWERS,
  READER,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const POSTS = 40;

function longTree(): ConversationNode[] {
  const posts = Array.from({ length: POSTS }, (_, at) =>
    treeNode({
      author: [READER],
      id: `c-many-${at}`,
      kind: "comment",
      made_at: `2026-12-22T09:${String(at).padStart(2, "0")}:00Z`,
      text:
        at % 2 === 0 ? "Short note." : "A longer note that runs on past the end of a narrow row.",
    })
  );
  return [...sampleNodes(), ...posts];
}

async function withLongTree(body: (user: UserEvent) => Promise<void>): Promise<void> {
  const nodes = longTree();
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 0 } },
  });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json(sampleAsks(nodes))),
    http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
    http.get("/api/v2/users", () => Response.json({ items: [], limit: 200, offset: 0, total: 0 })),
    http.get("/api/v2/projects/:project/architecture", () =>
      Response.json({ components: [], edges: [] })
    ),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(sampleAsks(nodes), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER.id });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage(nodes);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async () => {
    throw new ApiError(503, { code: "UNAVAILABLE" });
  }) as never);
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey="CORE-1" />
      </KeymapProvider>
    </QueryClientProvider>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelectorAll("[role=treeitem]").length).toBeGreaterThan(POSTS)
    );
    await body(userEvent.setup());
  } finally {
    view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
}

function propsOf(element: HTMLElement): unknown {
  const name = Object.keys(element).find((key) => key.startsWith("__reactProps$"));
  if (name === undefined) throw new Error("React keeps no props on a drawn element");
  return Reflect.get(element, name);
}

function drawnProps(): Map<string, unknown> {
  const rows = document.querySelectorAll<HTMLElement>('[role="treeitem"]');
  return new Map([...rows].map((row) => [row.getAttribute("data-tree-row") ?? "", propsOf(row)]));
}

async function drawnAgainBy(user: UserEvent, letter: string): Promise<readonly string[]> {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) throw new Error("no field holds the caret");
  const before = drawnProps();
  const words = field.value;
  await user.keyboard(letter);
  await waitFor(() => expect(field.value).toBe(`${words}${letter}`));
  const after = drawnProps();
  expect(after.size, "a letter added or took away a row").toBe(before.size);
  return [...after].flatMap(([id, props]) => (before.get(id) === props ? [] : [id]));
}

function typedRow(): string {
  const row = document.activeElement?.closest("[data-tree-row]")?.getAttribute("data-tree-row");
  if (row == null) throw new Error("the field stands in no row");
  return row;
}

async function caretIn(): Promise<void> {
  await waitFor(() => expect(document.activeElement).toBeInstanceOf(HTMLTextAreaElement));
}

async function pressMenu(row: string, act: string, user: UserEvent): Promise<void> {
  const bullet = document.querySelector<HTMLElement>(`[data-tree-row="${row}"] [data-tree-bullet]`);
  if (bullet === null) throw new Error(`the tree draws no bullet for ${row}`);
  await user.click(bullet);
  const item = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[data-tree-menu-act="${act}"]`);
    if (found === null) throw new Error(`the menu offers no ${act}`);
    return found;
  });
  await user.click(item);
}

async function expectOnlyTypedRow(user: UserEvent): Promise<void> {
  const row = typedRow();
  for (const letter of ["t", "h", "e"]) {
    expect(await drawnAgainBy(user, letter), `the rows drawn again by ${letter}`).toEqual([row]);
  }
}

function treeProps(): unknown {
  const tree = document.querySelector<HTMLElement>('[role="tree"]');
  if (tree === null) throw new Error("the tab draws no tree");
  return propsOf(tree);
}

async function expectTreeNotDrawnAgain(user: UserEvent): Promise<void> {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) throw new Error("no field holds the caret");
  await user.keyboard("t");
  await waitFor(() => expect(field.value.endsWith("t")).toBe(true));
  for (const letter of ["h", "e"]) {
    const before = treeProps();
    const words = field.value;
    await user.keyboard(letter);
    await waitFor(() => expect(field.value).toBe(`${words}${letter}`));
    expect(treeProps() === before, `the letter ${letter} drew the whole tree again`).toBe(true);
  }
}

test("a letter in the blank line at the end of a long tree draws that line again and no other row", async () => {
  await withLongTree(async (user) => {
    const blank = document.querySelector<HTMLElement>("[data-tree-blank]");
    if (blank === null) throw new Error("the tree draws no blank line");
    await user.click(blank);
    await caretIn();
    await expectOnlyTypedRow(user);
  });
});

test("a letter after the first in the blank line at the end of a long tree leaves the tree undrawn", async () => {
  await withLongTree(async (user) => {
    const blank = document.querySelector<HTMLElement>("[data-tree-blank]");
    if (blank === null) throw new Error("the tree draws no blank line");
    await user.click(blank);
    await caretIn();
    await expectTreeNotDrawnAgain(user);
  });
});

test("a letter after the first in the reader's own row, opened to edit in a long tree, leaves the tree undrawn", async () => {
  await withLongTree(async (user) => {
    await pressMenu(`comment/c-many-${POSTS / 2}`, "edit", user);
    await caretIn();
    await expectTreeNotDrawnAgain(user);
  });
});

test("a letter in a line opened under a row in the middle of a long tree draws that line again and no other row", async () => {
  await withLongTree(async (user) => {
    await pressMenu(`comment/c-many-${POSTS / 2}`, "write", user);
    await caretIn();
    await expectOnlyTypedRow(user);
  });
});

test("letters in the reader's own row, opened to edit in a long tree, draw that row for the first and no row after it", async () => {
  await withLongTree(async (user) => {
    const row = `comment/c-many-${POSTS / 2}`;
    await pressMenu(row, "edit", user);
    await caretIn();
    const drawn: (readonly string[])[] = [];
    for (const letter of ["t", "h", "e"]) drawn.push(await drawnAgainBy(user, letter));
    expect(drawn).toEqual([[row], [], []]);
  });
});
