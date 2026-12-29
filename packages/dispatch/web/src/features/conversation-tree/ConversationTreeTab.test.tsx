import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import ConversationTreeTab, { SAVE_PAUSE_MS } from "./ConversationTreeTab";
import type {
  ConversationPage,
  NodeOperation,
  NodeOperationsAnswer,
  NodeState,
} from "./conversation-wire";
import { IDS, KEY, samplePage } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const R1 = `requirement/${IDS.r1}`;
const C1 = `check/${IDS.c1}`;
const R3 = `requirement/${IDS.r3}`;
const R1_ADDRESS = `dispatch://requirement/${IDS.r1}`;
const C1_ADDRESS = `dispatch://check/${IDS.c1}`;

const STATE_AFTER: Record<NodeOperation["op"], NodeState> = {
  delete: "gone",
  restore: "proposed",
  settle: "settled",
  text: "proposed",
  unsettle: "proposed",
};

interface Server {
  page: ConversationPage;
  reads: number;
  sent: NodeOperation[][];
  refuse?: (ops: readonly NodeOperation[]) => ApiError | undefined;
}

function server(page: ConversationPage = samplePage()): Server {
  return { page, reads: 0, sent: [] };
}

function applyOps(given: Server, ops: readonly NodeOperation[]): NodeOperationsAnswer {
  const at = given.sent.length;
  const results = ops.map((op, index) => ({
    address: op.node,
    revision: String(1000 + at * 10 + index),
    state: STATE_AFTER[op.op],
  }));
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) => {
      const index = ops.findIndex((op) => op.node === `dispatch://${node.kind}/${node.id}`);
      const op = ops[index];
      const result = results[index];
      if (op === undefined || result === undefined) return node;
      return {
        ...node,
        revision: result.revision,
        state: result.state,
        ...(op.op === "text" ? { text: op.text } : {}),
      };
    }),
  };
  return { nodes: results };
}

function readOf(page: ConversationPage): ConversationPage {
  return { ...page, nodes: page.nodes.filter((node) => node.state !== "gone") };
}

async function withTree(
  given: Server,
  body: (tree: {
    readonly client: QueryClient;
    readonly row: (id: string) => HTMLElement;
    readonly user: ReturnType<typeof userEvent.setup>;
  }) => Promise<void>,
  { isClosed = false }: { readonly isClosed?: boolean } = {}
): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    given.reads += 1;
    return readOf(given.page);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (request: { body: unknown }) => {
    const { ops } = request.body as { ops: NodeOperation[] };
    given.sent.push(ops);
    const refusal = given.refuse?.(ops);
    if (refusal !== undefined) throw refusal;
    return applyOps(given, ops);
  }) as never);
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={isClosed} issueKey={KEY} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  try {
    await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
    await body({ client, row, user });
  } finally {
    view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
}

const stateOf = (row: HTMLElement) =>
  row.querySelector("[data-tree-state]")?.getAttribute("data-tree-state");
const noteOf = (row: HTMLElement) => row.querySelector("[data-tree-note]")?.textContent ?? "";
const button = (row: HTMLElement, name: string) => within(row).getByRole("button", { name });

test("Accept settles the proposal at its revision, leaves the focus on its row, and Ctrl+Z sends one unsettle", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.accept));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([{ node: R1_ADDRESS, op: "settle", revision: "41" }]);
    expect(document.activeElement).toBe(row(R1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]).toEqual([{ node: R1_ADDRESS, op: "unsettle", revision: "1010" }]);
  });
});

test("Reject of a requirement is one batch with the check that serves only it, both rows stay drawn rejected, and Ctrl+Z restores both in one batch", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.reject));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      { node: R1_ADDRESS, op: "delete", revision: "41" },
      { node: C1_ADDRESS, op: "delete", revision: "44" },
    ]);
    await waitFor(() => expect(given.reads).toBeGreaterThan(1));
    await waitFor(() => expect([stateOf(row(R1)), stateOf(row(C1))]).toEqual(["gone", "gone"]));
    expect(document.activeElement).toBe(row(R1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.map((op) => [op.node, op.op])).toEqual([
      [R1_ADDRESS, "restore"],
      [C1_ADDRESS, "restore"],
    ]);
  });
});

test("Edit saves the words after a pause and on leaving, and Ctrl+Z puts the old words back", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const before = samplePage().nodes.find((node) => node.id === IDS.r1)?.text ?? "";
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    const field = within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel });
    await user.type(field, " Always.");
    await act(() => Bun.sleep(SAVE_PAUSE_MS + 100));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      { node: R1_ADDRESS, op: "text", revision: "41", text: `${before} Always.` },
    ]);
    await user.type(field, " Twice.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.[0]).toMatchObject({ op: "text", text: `${before} Always. Twice.` });
    expect(within(row(R1)).queryByRole("textbox")).toBeNull();
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(3));
    expect(given.sent[2]?.[0]).toMatchObject({ node: R1_ADDRESS, op: "text", text: before });
  });
});

test("an edit refused as NODE_CHANGED keeps the field and its words open, with the note on the action line", async () => {
  const given = server();
  given.refuse = () =>
    new ApiError(409, {
      code: "NODE_CHANGED",
      error: "The node changed.",
      ...({ current_revision: "52", node: R1_ADDRESS } as object),
    });
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    const field = within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel });
    await user.type(field, " Mine.");
    await act(() => Bun.sleep(SAVE_PAUSE_MS + 100));
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    expect((field as HTMLTextAreaElement).value.endsWith(" Mine.")).toBe(true);
    expect(within(row(R1)).getByRole("textbox")).toBe(field);
  });
});

test("a refused reject notes the row acted on, not the check it carried, keeps both rows, and the note goes when the next act on that row succeeds", async () => {
  const given = server();
  let refusing = true;
  given.refuse = () =>
    refusing
      ? new ApiError(403, { code: "FORBIDDEN", error: "Only the owners may reject." })
      : undefined;
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.reject));
    await waitFor(() => expect(noteOf(row(R1))).toBe("Only the owners may reject."));
    expect(noteOf(row(C1))).toBe("");
    expect([stateOf(row(R1)), stateOf(row(C1))]).toEqual(["proposed", "proposed"]);
    refusing = false;
    await user.click(button(row(R1), TREE_WORDS.acts.accept));
    await waitFor(() => expect(noteOf(row(R1))).toBe(""));
  });
});

test("REQUIREMENT_HAS_CHECKS shows its note and reads the tree again, without sending again", async () => {
  const given = server();
  given.refuse = () =>
    new ApiError(409, {
      code: "REQUIREMENT_HAS_CHECKS",
      error: "The requirement has checks.",
      ...({ checks: [C1_ADDRESS] } as object),
    });
  await withTree(given, async ({ row, user }) => {
    const readsBefore = given.reads;
    await user.click(button(row(R3), TREE_WORDS.acts.reject));
    await waitFor(() => expect(noteOf(row(R3))).toBe(TREE_WORDS.notes.hasChecks));
    await waitFor(() => expect(given.reads).toBeGreaterThan(readsBefore));
    expect(given.sent).toHaveLength(1);
  });
});

test("an undo refused as NODE_CHANGED says it was not undone", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.accept));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    given.refuse = () => new ApiError(409, { code: "NODE_CHANGED", error: "The node changed." });
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.undoChanged));
  });
});

test("a read again keeps the selection, the folds, the open field with its words, and the focus", async () => {
  const given = server();
  await withTree(given, async ({ client, row, user }) => {
    const answer = `ask/${IDS.q1}/answer`;
    const mark = row(answer).querySelector<HTMLElement>("[data-fold-mark]");
    if (mark === null) throw new Error("the answer row has no fold mark");
    await user.click(mark);
    expect(row(answer).getAttribute("aria-expanded")).toBe("false");
    await user.click(button(row(R3), TREE_WORDS.acts.edit));
    const field = within(row(R3)).getByRole("textbox");
    await user.type(field, " Kept.");
    const readsBefore = given.reads;
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["conversation-tree", KEY] });
    });
    await waitFor(() => expect(given.reads).toBeGreaterThan(readsBefore));
    expect(row(R3).getAttribute("aria-selected")).toBe("true");
    expect(row(answer).getAttribute("aria-expanded")).toBe("false");
    expect(within(row(R3)).getByRole("textbox")).toBe(field);
    expect((field as HTMLTextAreaElement).value.endsWith(" Kept.")).toBe(true);
    expect(document.activeElement).toBe(field);
  });
});

test("j and k move the selection, a accepts and r rejects the selected proposal", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(row(R1).querySelector<HTMLElement>(":scope > div") ?? row(R1));
    expect(row(R1).getAttribute("aria-selected")).toBe("true");
    await user.keyboard("j");
    expect(row(C1).getAttribute("aria-selected")).toBe("true");
    await user.keyboard("k");
    expect(row(R1).getAttribute("aria-selected")).toBe("true");
    await user.keyboard("a");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]?.[0]).toMatchObject({ node: R1_ADDRESS, op: "settle" });
    await user.keyboard("j");
    await user.keyboard("r");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]).toEqual([{ node: C1_ADDRESS, op: "delete", revision: "44" }]);
  });
});

test("a reader who may not settle sees the proposals and their state, and no action", async () => {
  const given = server(samplePage({ may_settle: false, may_write: false }));
  await withTree(given, async ({ row }) => {
    expect(row(R1).querySelectorAll("button")).toHaveLength(0);
    expect(stateOf(row(R1))).toBe("proposed");
  });
});

test("an issue with no question or post shows the empty state", async () => {
  const given = server(samplePage({ nodes: [] }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const get = spyOn(api, "get").mockImplementation((async () => given.page) as never);
  const view = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <ConversationTreeTab isClosed={false} issueKey={KEY} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(view.getByText(TREE_WORDS.empty)).toBeTruthy());
    expect(view.container.querySelector("[role=tree]")).toBeNull();
  } finally {
    view.unmount();
    get.mockRestore();
  }
});

test("a comment on a document's text shows the quoted words on one line above its own, with a link to the document", async () => {
  const page = samplePage();
  const given = server({
    ...page,
    nodes: page.nodes.map((node) =>
      node.id === IDS.post
        ? {
            ...node,
            on: {
              document: `dispatch://${KEY}/artifact/notes-md`,
              quote: "The map stays quiet.",
              slug: "notes-md",
            },
          }
        : node
    ),
  });
  await withTree(given, async ({ row }) => {
    const post = row(`${page.nodes.find((node) => node.id === IDS.post)?.kind}/${IDS.post}`);
    const quotes = document.querySelectorAll("[data-tree-quote]");
    expect(quotes).toHaveLength(1);
    const quote = within(post).getByText("The map stays quiet.");
    expect(quote.closest("[data-tree-quote]")).not.toBeNull();
    expect(within(post).getByRole("link", { name: "notes-md" }).getAttribute("href")).toBe(
      `/issues/${KEY}/artifacts/notes-md`
    );
  });
});
