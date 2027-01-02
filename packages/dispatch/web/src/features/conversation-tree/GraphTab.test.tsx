import { beforeAll, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode, ConversationPage } from "./conversation-wire";
import GraphTab from "./GraphTab";
import { conversationPage, IDS, KEY, READ_MARK_ANSWERS, treeNode } from "./tree-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ROOT = treeNode({ child_count: 2, id: KEY, kind: "issue", text: "" });

const post = (id: string, hour: string, parent = ROOT, more: Partial<ConversationNode> = {}) =>
  treeNode(
    { id, kind: "comment", made_at: `2026-12-20T${hour}:00:00Z`, text: `Words of ${id}`, ...more },
    parent
  );

const WIDE = post("wide", "10", ROOT, { child_count: 3, children_cursor: "wide-2" });

const FIRST = [ROOT, WIDE, post("under-1", "11", WIDE)];

const MORE = [post("under-2", "12", WIDE), post("under-3", "13", WIDE)];

interface Server {
  readonly conversation?: readonly ConversationNode[];
  first: readonly ConversationNode[];
  branch: (branch: string) => Promise<ConversationPage>;
}

interface Drawn {
  readonly client: QueryClient;
  readonly goTo: (node: string | undefined) => void;
  readonly row: (id: string) => HTMLElement | null;
  readonly user: ReturnType<typeof userEvent.setup>;
}

async function withGraph(server: Server, body: (drawn: Drawn) => Promise<void>): Promise<void> {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, retryDelay: 1 } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([]))
  );
  const get = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query: { branch?: string; kind?: string; view?: string } = {}
  ) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    if (query.view !== undefined) return conversationPage(server.conversation ?? []);
    if (query.kind !== undefined) return conversationPage([]);
    return query.branch === undefined
      ? conversationPage(server.first)
      : server.branch(query.branch);
  }) as never);
  const drawn = (node: string | undefined) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <KeymapProvider>
          <input aria-label="Elsewhere" />
          <GraphTab
            issueKey={KEY}
            route={{ key: KEY, kind: "graph", ...(node === undefined ? {} : { node }) }}
            search=""
            visible
          />
        </KeymapProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(drawn(undefined));
  try {
    await screen.findByRole("tree", { name: "Graph" });
    await body({
      client,
      goTo: (node) => view.rerender(drawn(node)),
      row: (id) => view.container.querySelector(`[data-tree-row="graph/comment/${id}"]`),
      user: userEvent.setup(),
    });
  } finally {
    view.unmount();
    await act(() => Bun.sleep(0));
    get.mockRestore();
  }
}

const showMore = () => screen.getByRole("button", { name: /^Show more/u });

test("Show more puts the focus on the first row it brought, not on one that came by itself, and leaves a reader who went on where they are", async () => {
  for (const goesOn of [false, true]) {
    const held = Promise.withResolvers<void>();
    const server: Server = {
      branch: async () => {
        await held.promise;
        return conversationPage(MORE);
      },
      first: FIRST,
    };
    await withGraph(server, async ({ client, row, user }) => {
      server.first = [ROOT, post("live", "09"), ...FIRST.slice(1)];
      await client.invalidateQueries({
        queryKey: conversationTreeKey(KEY),
        refetchType: "none",
      });
      await user.click(showMore());
      const elsewhere = screen.getByRole("textbox", { name: "Elsewhere" });
      if (goesOn) await user.click(elsewhere);
      await act(async () => held.resolve());
      await waitFor(() => expect(row("under-3")).not.toBeNull());
      expect(row("live")).not.toBeNull();
      await act(() => Bun.sleep(0));
      expect(document.activeElement).toBe(goesOn ? elsewhere : row("under-2"));
    });
  }
});

test("a press that failed is not read again with the next one, and a second press while one is out reads nothing", async () => {
  const asked: string[] = [];
  const held = Promise.withResolvers<void>();
  const second = post("second", "14", ROOT, { child_count: 1, children_cursor: "second-2" });
  let refuse = true;
  const server: Server = {
    branch: async (branch) => {
      asked.push(branch);
      if (refuse) throw new ApiError(400, { code: "BAD_REQUEST" });
      await held.promise;
      return conversationPage(branch === "wide" ? MORE : [post("under-second", "15", second)]);
    },
    first: [...FIRST, second],
  };
  await withGraph(server, async ({ row, user }) => {
    const buttons = () => screen.getAllByRole("button", { name: /^Show more/u });
    await user.click(buttons()[0] as HTMLElement);
    await waitFor(() => expect(asked).toContain("wide"));
    await screen.findByRole("button", { name: "Retry" });
    asked.length = 0;
    refuse = false;
    await user.click(buttons()[1] as HTMLElement);
    await user.click(buttons()[0] as HTMLElement);
    await act(async () => held.resolve());
    await waitFor(() => expect(row("under-second")).not.toBeNull());
    expect(asked).toEqual(["second"]);
  });
});

test("when the search for the node of an address fails, the rows that are there stay with the failure and its Retry, which finds the node", async () => {
  let refuse = true;
  const server: Server = {
    branch: async () => {
      if (refuse) throw new ApiError(400, { code: "BAD_REQUEST" });
      return conversationPage(MORE);
    },
    first: FIRST,
  };
  await withGraph(server, async ({ goTo, row, user }) => {
    goTo("under-3");
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(row("wide")).not.toBeNull();
    refuse = false;
    await user.click(retry);
    await waitFor(() => expect(document.activeElement).toBe(row("under-3")));
  });
});

test("a check of the conversation that names no Fails when says so here too, and a check of a document, whose body holds it, does not", async () => {
  const check = treeNode({ id: IDS.c1, kind: "check", text: "Read back each write." }, ROOT);
  const written = treeNode(
    {
      id: `${KEY}/spec#c-one`,
      kind: "block",
      supertag: "check",
      text: ":::check{#c-one}\nRead back each write.\n:::",
    },
    ROOT
  );
  const server: Server = {
    branch: async () => conversationPage([]),
    conversation: [check],
    first: [ROOT, written],
  };
  await withGraph(server, async () => {
    const saysNone = (row: string) =>
      document.querySelector(`[data-tree-row="graph/${row}"] [data-tree-no-fails]`) !== null;
    await waitFor(() => expect(saysNone(`check/${check.id}`)).toBe(true));
    expect(saysNone(`block/${written.id}`)).toBe(false);
  });
});
