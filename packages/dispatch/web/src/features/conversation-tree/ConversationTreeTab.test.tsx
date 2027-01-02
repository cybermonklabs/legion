import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DisplayTree, IssueAskRow } from "@legion/contracts";
import { type InfiniteData, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { comeBackFromAnotherPage } from "../../__tests__/came-back";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { refusal } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { trackQueryFetches } from "../../api/query-refresh";
import { pressOfSave, pressSaveStarts } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, useKeymap, useKeymapScope } from "../../hooks/keymap";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NODE_STATE_WORDS, sentenceCase } from "../issue-page/page-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ShortcutHelp } from "../shell/ShortcutHelp";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { SendStoppedError } from "../writes/keyed-write";
import ConversationTreeTab from "./ConversationTreeTab";
import { conversationTreeKey } from "./conversation-tree-key";
import type {
  ConversationNode,
  ConversationPage,
  NodeOperation,
  NodeOperationResult,
  NodeOperationsAnswer,
} from "./conversation-wire";
import {
  AGENT,
  answered,
  askReadOf,
  conversationPage,
  IDS,
  KEY,
  READ_MARK_ANSWERS,
  READER,
  sampleAsks,
  sampleNodes,
  samplePage,
  treeNode,
} from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import { CursorsRefusedError } from "./useConversationTree";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
});

const R1 = `requirement/${IDS.r1}`;
const C1 = `check/${IDS.c1}`;
const R3 = `requirement/${IDS.r3}`;
const R1_ADDRESS = `dispatch://requirement/${IDS.r1}`;
const R2 = `requirement/${IDS.r2}`;
const R2_ADDRESS = `dispatch://requirement/${IDS.r2}`;
const C1_ADDRESS = `dispatch://check/${IDS.c1}`;

const ANSWER_STATE: Record<NodeOperation["op"], NodeOperationResult["state"]> = {
  delete: "gone",
  move: "proposed",
  set: "proposed",
  restore: "proposed",
  settle: "settled",
  text: "proposed",
  unsettle: "proposed",
};

const REJECTED_AT = "2026-12-22T09:00:00Z";

interface Server {
  page: ConversationPage;
  reads: number;
  fails?: Error | undefined;
  sent: NodeOperation[][];
  refuse?: (ops: readonly NodeOperation[]) => Error | undefined;
  answerAfter?: Promise<void>;
  readAfter?: Promise<void>;
  asks?: IssueAskRow[];
  held?: Promise<void>;
  refuseAsks?: boolean;
  asksHeld?: Promise<void>;
}

function server(page: ConversationPage = samplePage()): Server {
  return { page, reads: 0, sent: [] };
}

function applyOps(given: Server, ops: readonly NodeOperation[]): NodeOperationsAnswer {
  const at = given.sent.length;
  const results = ops.map((op, index) => ({
    address: op.node,
    revision: String(1000 + at * 10 + index),
    state: ANSWER_STATE[op.op],
  }));
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) => {
      const index = ops.findIndex((op) => op.node === `dispatch://${node.kind}/${node.id}`);
      const op = ops[index];
      const result = results[index];
      if (op === undefined || result === undefined) return node;
      if (op.op === "delete") {
        return {
          ...node,
          rejected_at: REJECTED_AT,
          rejected_by: READER,
          revision: result.revision,
          state: "rejected",
        };
      }
      const { rejected_at: _at, rejected_by: _by, ...standing } = node;
      return {
        ...standing,
        revision: result.revision,
        state: result.state,
        ...(op.op === "text" ? { text: op.text, text_tree: undefined } : {}),
      };
    }),
  };
  return { nodes: results };
}

async function withTree(
  given: Server,
  body: (tree: {
    readonly client: QueryClient;
    readonly row: (id: string) => HTMLElement;
    readonly user: ReturnType<typeof userEvent.setup>;
    readonly retarget: (target: string | null) => void;
    readonly show: (visible: boolean) => void;
    readonly leave: () => void;
    readonly leavePage: () => void;
  }) => Promise<void>,
  {
    isClosed = false,
    target: openedAt = null,
    waitForTree = true,
  }: {
    readonly isClosed?: boolean;
    readonly target?: string | null;
    readonly waitForTree?: boolean;
  } = {}
): Promise<void> {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 1 } },
  });
  const asks = () => given.asks ?? sampleAsks(given.page.nodes);
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", async () => {
      await given.asksHeld;
      return given.refuseAsks === true
        ? Response.json(
            { code: "INTERNAL", error: "the questions could not be read" },
            { status: 500 }
          )
        : Response.json(asks());
    }),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(asks(), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    given.reads += 1;
    await given.readAfter;
    if (given.fails !== undefined) throw given.fails;
    return given.page;
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (request: { body: unknown }) => {
    const { ops } = request.body as { ops: NodeOperation[] };
    given.sent.push(ops);
    await given.held;
    const refusal = given.refuse?.(ops);
    await given.answerAfter;
    if (refusal !== undefined) throw refusal;
    return applyOps(given, ops);
  }) as never);
  const user = userEvent.setup();
  let at = openedAt;
  let shown = true;
  const drawn = () => (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <main>
          <ConversationTreeTab isClosed={isClosed} issueKey={KEY} target={at} visible={shown} />
        </main>
        <SelectedWordsBar />
      </KeymapProvider>
    </QueryClientProvider>
  );
  const view = render(drawn());
  const retarget = (target: string | null) => {
    at = target;
    view.rerender(drawn());
  };
  const show = (visible: boolean) => {
    shown = visible;
    view.rerender(drawn());
  };
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  try {
    if (waitForTree) {
      await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
    }
    await body({
      client,
      leave: view.unmount,
      leavePage: view.unmount,
      retarget,
      row,
      show,
      user,
    });
  } finally {
    view.unmount();
    await act(() => Bun.sleep(0));
    get.mockRestore();
    send.mockRestore();
  }
}

const stateOf = (row: HTMLElement) => row.getAttribute("data-tree-state");
const labelStateOf = (row: HTMLElement) => row.querySelector("[data-tree-label] [data-node-state]");
const statusOf = (row: HTMLElement) => labelStateOf(row)?.textContent ?? "";
const openStateOf = (row: HTMLElement) => labelStateOf(row)?.getAttribute("data-node-state");
const noteOf = (row: HTMLElement) => row.querySelector("[data-tree-note]")?.textContent ?? "";
const menuHeadOf = async (
  row: HTMLElement,
  user: ReturnType<typeof userEvent.setup>
): Promise<() => string> => {
  await user.click(button(row, TREE_WORDS.menu.label));
  const menu = await screen.findByRole("menu");
  return () => menu.querySelector("[data-tree-menu-head]")?.textContent ?? "";
};
const button = (row: HTMLElement, name: string) => within(row).getByRole("button", { name });
const drawnRows = () =>
  [...document.querySelectorAll("[data-tree-row]")].map((each) =>
    each.getAttribute("data-tree-row")
  );

test("a later read with no answer leaves the tree as it is, and a refused one gives its place to the error, with no Retry, until a later read brings the rows, the fold and the words being typed back", async () => {
  const given = server();
  await withTree(given, async ({ client, row, user }) => {
    const readAgain = async (fails?: ApiError) => {
      given.fails = fails;
      await act(() => client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    };
    const comeBack = async () => {
      expect(await screen.findByText(TREE_WORDS.failed)).not.toBeNull();
      expect(drawnRows()).toEqual([]);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      await readAgain();
      await waitFor(() => expect(screen.queryByText(TREE_WORDS.failed)).toBeNull());
    };
    const noAnswer = new ApiError(503, { code: "DATABASE_BUSY" });
    const refusal = new ApiError(403, { code: "FORBIDDEN" });
    const whole = drawnRows();
    await user.click(row(R3));
    await user.keyboard("{ArrowLeft}");
    const folded = drawnRows();
    expect(folded.length).toBeLessThan(whole.length);

    await readAgain(noAnswer);
    expect(screen.queryByText(TREE_WORDS.failed)).toBeNull();
    expect(drawnRows()).toEqual(folded);
    expect(row(R3)).toHaveFocus();

    act(() => row(R3).blur());
    await readAgain(refusal);
    await comeBack();
    expect(drawnRows()).toEqual(folded);

    await user.click(row(R1));
    await user.keyboard("e");
    await user.keyboard(" And it says why.");
    const words = () =>
      screen.getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel }).value;
    const typed = words();
    expect(typed).toEndWith(" And it says why.");
    await readAgain(refusal);
    await comeBack();
    expect(words()).toBe(typed);
    expect(given.sent, "the refused read saved nothing").toEqual([]);
  });
});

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

test("Reopen in the menu of an accepted proposal sends one unsettle at its revision, the row waits again in its place, and Ctrl+Z accepts it again", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const before = drawnRows();
    expect(stateOf(row(R2))).toBe("settled");
    await user.click(button(row(R2), TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).toContain("reopen"));
    await user.click(screen.getByRole("menuitem", { name: /^Reopen/ }));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([{ node: R2_ADDRESS, op: "unsettle", revision: "47" }]);
    await waitFor(() => expect(stateOf(row(R2))).toBe("proposed"));
    expect(within(row(R2)).getByRole("button", { name: TREE_WORDS.acts.accept })).toBeTruthy();
    expect(drawnRows(), "no row moved").toEqual(before);
    expect(document.activeElement).toBe(row(R2));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]).toEqual([{ node: R2_ADDRESS, op: "settle", revision: "1010" }]);
    await waitFor(() => expect(stateOf(row(R2))).toBe("settled"));

    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).not.toHaveLength(0));
    expect(menuActs(), "a proposal that waits has nothing to reopen").not.toContain("reopen");
  });
});

test("a reader who may not settle gets no Reopen on an accepted proposal", async () => {
  const given = server(samplePage({ may_settle: false, may_write: false }));
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R2), TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).not.toHaveLength(0));
    expect(menuActs()).not.toContain("reopen");
  });
});

test("Reject of a requirement is one batch with the check that serves only it, both rows stay drawn rejected, and Ctrl+Z restores both in one batch", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const before = drawnRows();
    await user.click(button(row(R1), TREE_WORDS.acts.reject));
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      { node: R1_ADDRESS, op: "delete", revision: "41" },
      { node: C1_ADDRESS, op: "delete", revision: "44" },
    ]);
    await waitFor(() => expect(given.reads).toBeGreaterThan(1));
    await waitFor(() =>
      expect([statusOf(row(R1)), statusOf(row(C1))]).toEqual([
        sentenceCase(TREE_WORDS.states.rejected),
        sentenceCase(TREE_WORDS.states.rejected),
      ])
    );
    expect([stateOf(row(R1)), stateOf(row(C1))]).toEqual(["rejected", "rejected"]);
    expect(drawnRows()).toEqual(before);
    for (const id of [R1, C1]) {
      for (const act of Object.values(TREE_WORDS.acts)) {
        expect(within(row(id)).queryByRole("button", { name: act })).toBeNull();
      }
    }
    expect(document.activeElement).toBe(row(R1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.map((op) => [op.node, op.op])).toEqual([
      [R1_ADDRESS, "restore"],
      [C1_ADDRESS, "restore"],
    ]);
    await waitFor(() =>
      expect([stateOf(row(R1)), stateOf(row(C1))]).toEqual(["proposed", "proposed"])
    );
  });
});

test("a requirement that is gone reads rejected in its label, as the server's word for it says", async () => {
  const page = samplePage();
  const nodes = page.nodes.map((node) =>
    node.id === IDS.r1 ? { ...node, state: "gone" as const } : node
  );
  await withTree(server({ ...page, nodes }), async ({ row }) => {
    await waitFor(() => expect(stateOf(row(R1))).toBe("gone"));
    expect(statusOf(row(R1))).toStartWith(sentenceCase(TREE_WORDS.rejected));
  });
});

test("an agent's row is named in its menu's head by the title the issue's asks carry for its session, as the Inbox names it, though its own node carries none, and no name stands under its words", async () => {
  const given = server();
  const titled = { ...AGENT, origin: { session_title: "Architect of the log" } };
  given.asks = sampleAsks(given.page.nodes).map((ask) => ({ ...ask, author: titled }));
  expect(given.page.nodes.find((node) => node.id === IDS.reply2)?.author).toEqual([AGENT]);
  await withTree(given, async ({ row, user }) => {
    const reply = row(`comment/${IDS.reply2}`);
    const head = await menuHeadOf(reply, user);
    await waitFor(() => expect(head()).toMatch(/^post · Architect of the log · /));
    expect(reply.querySelector("[data-tree-fields]")?.textContent).toBe("");
  });
});

test("a question closed with no answer draws Declined in its label, who closed it and when only in its menu's head, the reason under it, no options, no open mark, and Enter opens no answer", async () => {
  const page = samplePage();
  const reason = "The map keeps its width for now; we look again after the first week.";
  const closedAt = "2026-12-22T10:00:00Z";
  const given = server({
    ...page,
    nodes: page.nodes.map((node) =>
      node.id === IDS.q2
        ? { ...node, resolution: { at: closedAt, by: READER, kind: "declined" as const, reason } }
        : node
    ),
  });
  await withTree(given, async ({ row, user }) => {
    await waitFor(() =>
      expect(row(`ask/${IDS.q1}`).querySelector("[data-ask-option-label]")).not.toBeNull()
    );
    const q2 = row(`ask/${IDS.q2}`);
    expect(statusOf(q2)).toBe(TREE_WORDS.closed.declined);
    const head = await menuHeadOf(q2, user);
    expect(head()).toMatch(
      new RegExp(`${TREE_WORDS.closed.declined} ${TREE_WORDS.by} ${READER.id} · `)
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(q2.querySelector("[data-tree-reason]")?.textContent).toBe(reason);
    expect(q2.querySelector("[data-ask-option-label]")).toBeNull();
    expect(openStateOf(q2)).toBe("declined");
    await user.click(within(q2).getByText(page.nodes.find((n) => n.id === IDS.q2)?.text ?? ""));
    await waitFor(() => expect(q2.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Enter}");
    expect(q2.querySelector("[data-tree-answering]")).toBeNull();
  });
});

test("an open question the person asked back on says asked back in its label, not open, and its card draws no turn line", async () => {
  const waiting = server();
  await withTree(waiting, async ({ row }) => {
    const q2 = row(`ask/${IDS.q2}`);
    await waitFor(() => expect(openStateOf(q2)).toBe("unanswered"));
    expect(statusOf(q2)).toBe(NODE_STATE_WORDS.ask.open);
  });
  const given = server();
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2 ? { ...ask, waiting_on: "agent" } : ask
  );
  await withTree(given, async ({ row }) => {
    const q2 = row(`ask/${IDS.q2}`);
    await waitFor(() => expect(openStateOf(q2)).toBe("asked-back"));
    expect(statusOf(q2)).toBe(sentenceCase(TREE_WORDS.askedBack));
    expect(within(q2).queryByTestId(`turn-${IDS.q2}`), "the card draws no turn line").toBeNull();
  });
});

test("Contents marks an open question as waiting for the person until the person asks back on it", async () => {
  const marked = () =>
    document.querySelector(
      `[data-tree-map="ask/${IDS.q2}"] [role=img][aria-label="${TREE_WORDS.waits}"]`
    );
  await withTree(server(), async () => {
    await waitFor(() => expect(marked()).not.toBeNull());
  });
  const given = server();
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2 ? { ...ask, waiting_on: "agent" } : ask
  );
  await withTree(given, async () => {
    await waitFor(() => expect(marked()).toBeNull());
  });
});

const EDIT_PAUSE_MS = 1100;

test("Edit saves the words when the writer leaves the row, never after a pause, and Ctrl+Z puts the old words back", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const before = samplePage().nodes.find((node) => node.id === IDS.r1)?.text ?? "";
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    const field = within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel });
    await user.type(field, " Always.");
    await act(() => Bun.sleep(EDIT_PAUSE_MS));
    expect(given.sent, "a pause mid-sentence stored half a requirement").toHaveLength(0);
    await user.type(field, " Twice.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      { node: R1_ADDRESS, op: "text", revision: "41", text: `${before} Always. Twice.` },
    ]);
    expect(within(row(R1)).queryByRole("textbox")).toBeNull();
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.[0]).toMatchObject({ node: R1_ADDRESS, op: "text", text: before });
  });
});

test("words typed into a row that is being edited are saved when the page is left without leaving the row first, and a row left as it was sends nothing", async () => {
  for (const typed of [" Always.", ""]) {
    const given = server();
    await withTree(given, async ({ leavePage, row, user }) => {
      const before = samplePage().nodes.find((node) => node.id === IDS.r1)?.text ?? "";
      await user.click(button(row(R1), TREE_WORDS.acts.edit));
      const field = within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel });
      if (typed !== "") await user.type(field, typed);
      leavePage();
      await act(() => Bun.sleep(50));
      expect(given.sent).toEqual(
        typed === ""
          ? []
          : [[{ node: R1_ADDRESS, op: "text", revision: "41", text: `${before}${typed}` }]]
      );
    });
  }
});

const OTHER_WORDS = "Another writer saved these words first.";

function changedMeanwhile(given: Server, words = OTHER_WORDS): void {
  given.refuse = (ops) => {
    const stale = ops.some(
      (op) => op.op === "text" && op.node === R1_ADDRESS && op.revision !== "52"
    );
    if (!stale) return undefined;
    given.page = {
      ...given.page,
      nodes: given.page.nodes.map((node) =>
        node.id === IDS.r1
          ? {
              ...node,
              revision: "52",
              text: words,
              text_tree: displayTree(words) as DisplayTree,
            }
          : node
      ),
    };
    return new ApiError(409, {
      code: "NODE_CHANGED",
      error: "The node changed.",
      ...({ current_revision: "52", node: R1_ADDRESS } as object),
    });
  };
}

function holdAnswers(given: Server): () => void {
  const { promise, resolve } = Promise.withResolvers<void>();
  given.answerAfter = promise;
  return () => act(() => resolve());
}

const editorOf = (row: HTMLElement) =>
  within(row).getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });

const textOf = (ops: readonly NodeOperation[] | undefined) =>
  ops?.map((op) => (op.op === "text" ? [op.revision, op.text] : [op.op]));

test("an edit refused as NODE_CHANGED closes its row, which keeps the note and draws the writer's words; opened again the field holds them, left unchanged it sends nothing, and changed words go once at the newer revision", async () => {
  const given = server();
  changedMeanwhile(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Mine.");
    const mine = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    await waitFor(() => expect(given.reads).toBeGreaterThan(1));
    expect(within(row(R1)).queryByRole("textbox"), "the refusal opened the field again").toBeNull();
    expect(document.activeElement).toBe(row(R1));
    expect(wordsOf(row(R1)).textContent).toBe(mine);
    expect(button(row(R1), TREE_WORDS.acts.edit)).toBeDefined();
    for (const act of [TREE_WORDS.acts.accept, TREE_WORDS.acts.reject]) {
      expect(within(row(R1)).queryByRole("button", { name: act }), act).toBeNull();
    }
    await user.keyboard("ar{Shift>}{Tab}{/Shift}n");
    expect(given.sent, "an act went out over words that are not saved").toHaveLength(1);
    expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged);
    expect(wordsOf(row(R1)).textContent).toBe(mine);

    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    expect(editorOf(row(R1)).value).toBe(mine);
    await user.keyboard("{Escape}");
    expect(within(row(R1)).queryByRole("textbox")).toBeNull();
    await act(() => Bun.sleep(50));
    expect(given.sent, "unchanged words were sent again").toHaveLength(1);
    expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged);
    expect(wordsOf(row(R1)).textContent).toBe(mine);

    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Twice.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]).toEqual([
      { node: R1_ADDRESS, op: "text", revision: "52", text: `${mine} Twice.` },
    ]);
    await waitFor(() => expect(noteOf(row(R1))).toBe(""));
    expect(wordsOf(row(R1)).textContent).toBe(`${mine} Twice.`);
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    expect(editorOf(row(R1)).value).toBe(`${mine} Twice.`);
  });
});

test("a refused edit whose field is emptied gives the row back to the words the server holds", async () => {
  const given = server();
  changedMeanwhile(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Mine.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.clear(editorOf(row(R1)));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(wordsOf(row(R1)).textContent).toBe(OTHER_WORDS));
    expect(noteOf(row(R1))).toBe("");
    expect(button(row(R1), TREE_WORDS.acts.accept)).toBeDefined();
    expect(given.sent).toHaveLength(1);
  });
});

test("a read that was out when a save ended without an answer does not judge its words; the read after it does", async () => {
  const given = server();
  given.refuse = () => new SendStoppedError();
  await withTree(given, async ({ client, row, user }) => {
    const older = Promise.withResolvers<void>();
    const newer = Promise.withResolvers<void>();
    given.readAfter = older.promise;
    await act(async () => void client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(given.reads).toBe(2));
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Mine.");
    const mine = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(row(R1))).toContain("yours stay here, not saved"));

    given.readAfter = newer.promise;
    await act(async () => older.resolve());
    await waitFor(() => expect(given.reads).toBe(3));
    await act(() => Bun.sleep(50));
    expect(noteOf(row(R1))).toContain("yours stay here, not saved");

    given.page = {
      ...given.page,
      nodes: given.page.nodes.map((node) =>
        node.id === IDS.r1
          ? { ...node, revision: "60", text: mine, text_tree: displayTree(mine) as DisplayTree }
          : node
      ),
    };
    await act(async () => newer.resolve());
    await waitFor(() => expect(noteOf(row(R1))).toBe(""));
    expect(wordsOf(row(R1)).textContent).toBe(mine);
  });
});

test("words that turn out to be stored after their save ended without an answer lose their note at the next read", async () => {
  const given = server();
  given.refuse = (ops) => {
    applyOps(
      given,
      ops.map((op) => (op.op === "text" ? { ...op, text: op.text.trim() } : op))
    );
    return new SendStoppedError();
  };
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Mine. ");
    const mine = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.reads).toBeGreaterThan(1));
    await waitFor(() => expect(noteOf(row(R1))).toBe(""));
    expect(wordsOf(row(R1)).textContent).toBe(mine.trim());
  });
});

test("a refusal that comes while the row is open again keeps every word of the field in the closed row, also those typed after the note, and sends them only once they are changed", async () => {
  const given = server();
  changedMeanwhile(given);
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    await user.keyboard("e");
    await user.type(editorOf(row(R1)), " Second");
    answer();
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    await user.keyboard(" and third.");
    const typed = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await act(() => Bun.sleep(50));
    expect(given.sent, "the words went over somebody else's").toHaveLength(1);
    expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged);
    expect(wordsOf(row(R1)).textContent).toBe(typed);

    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Fourth.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(textOf(given.sent[1])).toEqual([["52", `${typed} Fourth.`]]);
  });
});

test("words typed on after a refusal stay in the row with the note also when somebody else had stored exactly the words that were refused", async () => {
  const given = server();
  const before = given.page.nodes.find((node) => node.id === IDS.r1)?.text ?? "";
  changedMeanwhile(given, `${before} First.`);
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    await user.keyboard("e");
    await user.type(editorOf(row(R1)), " Second.");
    const typed = editorOf(row(R1)).value;
    const { reads } = given;
    answer();
    await waitFor(() => expect(given.reads).toBeGreaterThan(reads));
    await act(() => Bun.sleep(50));
    await user.keyboard("{Escape}");
    expect(wordsOf(row(R1)).textContent).toBe(typed);
    expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged);
    await user.keyboard("e");
    expect(editorOf(row(R1)).value).toBe(typed);
    await user.keyboard("{Escape}");
  });
});

const SECOND_SAVES = [
  {
    ends: "changed meanwhile",
    errorOf: () => {
      const again = { current_revision: "63", node: R1_ADDRESS };
      return new ApiError(409, {
        code: "NODE_CHANGED",
        error: "It changed.",
        ...(again as object),
      });
    },
    reread: "answered",
  },
  { ends: "without an answer", errorOf: () => new SendStoppedError(), reread: "answered" },
  { ends: "without an answer", errorOf: () => new SendStoppedError(), reread: "refused" },
  {
    ends: "without an answer",
    errorOf: () => new SendStoppedError(),
    reread: "refused as another row is stored",
  },
] as const;

for (const { ends, errorOf, reread } of SECOND_SAVES) {
  test(`words refused once and then put back to an older copy of the row stay with their note when that second save ends ${ends}, the older copy is drawn, and the read after it is ${reread}`, async () => {
    const given = server();
    const old = given.page;
    const original = old.nodes.find((node) => node.id === IDS.r1)?.text ?? "";
    changedMeanwhile(given);
    const first = given.refuse;
    given.refuse = (ops) => first?.(ops) ?? errorOf();
    await withTree(given, async ({ client, row, user }) => {
      await user.click(button(row(R1), TREE_WORDS.acts.edit));
      await user.type(editorOf(row(R1)), " Mine.");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
      await waitFor(() => expect(given.reads).toBeGreaterThan(1));
      const read = Promise.withResolvers<void>();
      given.readAfter = read.promise;
      await user.click(button(row(R1), TREE_WORDS.acts.edit));
      await user.clear(editorOf(row(R1)));
      await user.type(editorOf(row(R1)), original);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(given.reads).toBeGreaterThan(2));
      expect(textOf(given.sent[1])).toEqual([["52", original]]);
      const stop = client.getQueryCache().subscribe((event) => {
        if (reread !== "refused as another row is stored") return;
        if (event.type !== "updated" || event.action.type !== "error") return;
        client.setQueryData<InfiniteData<ConversationPage>>(conversationTreeKey(KEY), (now) =>
          now === undefined ? now : { ...now }
        );
      });
      await act(async () => {
        client.setQueryData<InfiniteData<ConversationPage>>(conversationTreeKey(KEY), (now) =>
          now === undefined ? now : { ...now, pages: [old] }
        );
        await Bun.sleep(20);
        if (reread === "answered") read.resolve();
        else read.reject(new ApiError(403, { code: "FORBIDDEN", error: "Not yours." }));
      });
      const ended = reread === "refused" ? "error" : "success";
      await waitFor(() => {
        const state = client.getQueryState(conversationTreeKey(KEY));
        expect([state?.fetchStatus, state?.status]).toEqual(["idle", ended]);
      });
      stop();
      await act(async () => {
        await Bun.sleep(50);
        given.readAfter = undefined;
        await client.invalidateQueries({ queryKey: conversationTreeKey(KEY) });
      });
      expect(wordsOf(row(R1)).textContent).toBe(original);
      expect(noteOf(row(R1))).toMatch(/not saved/iu);
    });
  });
}

test("a row opened again before its save is answered holds the words it sent, and its second words wait for that answer and go out at the revision it brought", async () => {
  const given = server();
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    const first = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));

    await user.keyboard("e");
    expect(editorOf(row(R1)).value).toBe(first);
    await user.type(editorOf(row(R1)), " Second.");
    await user.keyboard("{Escape}");
    await act(() => Bun.sleep(50));
    expect(given.sent, "the second save did not wait for the first answer").toHaveLength(1);
    await user.keyboard("e");
    expect(editorOf(row(R1)).value).toBe(`${first} Second.`);
    await user.keyboard("{Escape}");

    answer();
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(textOf(given.sent[1])).toEqual([["1010", `${first} Second.`]]);
    await waitFor(() => expect(wordsOf(row(R1)).textContent).toBe(`${first} Second.`));
    expect(noteOf(row(R1))).toBe("");
    await act(() => Bun.sleep(50));
    expect(given.sent).toHaveLength(2);
  });
});

test("a row opened again before its save is answered and put back to the words it sent sends nothing more", async () => {
  const given = server();
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    const first = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    for (const words of [" Second.", ""]) {
      await user.keyboard("e");
      await user.clear(editorOf(row(R1)));
      await user.type(editorOf(row(R1)), `${first}${words}`);
      await user.keyboard("{Escape}");
    }
    answer();
    await waitFor(() => expect(wordsOf(row(R1)).textContent).toBe(first));
    await act(() => Bun.sleep(50));
    expect(given.sent).toHaveLength(1);
    expect(noteOf(row(R1))).toBe("");
  });
});

test("when somebody else changed the row, the second words that waited for the refused save are kept in the row and not sent until their writer changes them", async () => {
  const given = server();
  changedMeanwhile(given);
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    await user.keyboard("e");
    await user.type(editorOf(row(R1)), " Second.");
    const second = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    answer();
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    expect(wordsOf(row(R1)).textContent).toBe(second);

    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    expect(editorOf(row(R1)).value).toBe(second);
    await user.keyboard("{Escape}");
    await act(() => Bun.sleep(50));
    expect(given.sent, "the waiting words went over somebody else's").toHaveLength(1);

    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Third.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(textOf(given.sent[1])).toEqual([["52", `${second} Third.`]]);
  });
});

test("words that wait for an answer go out also after their writer left the tree", async () => {
  const given = server();
  const answer = holdAnswers(given);
  await withTree(given, async ({ leave, row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " First.");
    const first = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    await user.keyboard("e");
    await user.type(editorOf(row(R1)), " Second.");
    await user.keyboard("{Escape}");
    leave();
    answer();
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(textOf(given.sent[1])).toEqual([["1010", `${first} Second.`]]);
  });
});

test("a refusal that comes while the writer types in another row leaves that field, its words and the focus alone, and the refused words stand in their own row", async () => {
  const given = server();
  changedMeanwhile(given);
  const answer = holdAnswers(given);
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.acts.edit));
    await user.type(editorOf(row(R1)), " Mine.");
    const mine = editorOf(row(R1)).value;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    act(() => row(R3).focus());
    await waitFor(() => expect(row(R3).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const open = editorOf(row(R3));
    const before = open.value;
    await user.keyboard("Half");
    answer();
    await waitFor(() => expect(noteOf(row(R1))).toBe(TREE_WORDS.notes.textChanged));
    await user.keyboard(" and the rest.");
    expect(document.activeElement, "the refusal took the focus").toBe(open);
    expect(open.value).toBe(`${before}Half and the rest.`);
    expect(within(row(R1)).queryByRole("textbox")).toBeNull();
    expect(wordsOf(row(R1)).textContent).toBe(mine);
  });
});

test("an edit of an accepted proposal goes out at its revision when the writer leaves the row, the row waits again in its place with the new words, and Ctrl+Z puts the old words back", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const before = drawnRows();
    const words = samplePage().nodes.find((node) => node.id === IDS.r2)?.text ?? "";
    expect(stateOf(row(R2))).toBe("settled");
    act(() => row(R2).focus());
    await waitFor(() => expect(row(R2).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    const field = within(row(R2)).getByRole("textbox", { name: TREE_WORDS.editLabel });
    await user.type(field, " Again.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      { node: R2_ADDRESS, op: "text", revision: "47", text: `${words} Again.` },
    ]);
    await waitFor(() => expect(stateOf(row(R2))).toBe("proposed"));
    expect(row(R2).textContent).toContain(`${words} Again.`);
    expect(drawnRows(), "no row moved").toEqual(before);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.[0]).toMatchObject({ node: R2_ADDRESS, op: "text", text: words });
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

test("keys alone answer a question as in the Inbox: a digit picks that option and focuses it, the arrows move the choice, Enter puts the caret in the answer field, and Ctrl+Enter sends", async () => {
  const given = server();
  const three = ["The first way", "The second way", "The third way"];
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2 ? { ...ask, options: three.map((label) => ({ label })) } : ask
  );
  const answers: unknown[][] = [];
  const answer = spyOn(api, "answerAsk").mockImplementation((async (...call: unknown[]) => {
    answers.push(call);
    const ask = given.asks?.find((each) => each.id === IDS.q2);
    return { ...ask, state: "answered" };
  }) as never);
  try {
    await withTree(given, async ({ row, user }) => {
      const q2 = row(`ask/${IDS.q2}`);
      const radio = (name: string) => within(q2).getByRole("radio", { name });
      await waitFor(() =>
        expect(within(q2).queryAllByRole("radio", { name: three[2] })).toHaveLength(1)
      );
      await user.click(
        within(q2).getByText(given.page.nodes.find((n) => n.id === IDS.q2)?.text ?? "")
      );
      await waitFor(() => expect(q2.getAttribute("aria-selected")).toBe("true"));
      await user.keyboard("2");
      await waitFor(() => expect(document.activeElement).toBe(radio("The second way")));
      expect((radio("The second way") as HTMLInputElement).checked).toBe(true);
      await user.keyboard("{ArrowDown}");
      expect(document.activeElement).toBe(radio("The third way"));
      expect((radio("The third way") as HTMLInputElement).checked).toBe(true);
      await user.keyboard("{ArrowUp}");
      expect(document.activeElement).toBe(radio("The second way"));
      expect(q2.getAttribute("aria-selected")).toBe("true");
      await user.keyboard("{Enter}");
      const field = q2.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
      await waitFor(() => expect(document.activeElement).toBe(field));
      expect(answers).toHaveLength(0);
      await user.keyboard("Because it reads well.");
      await user.keyboard("{Control>}{Enter}{/Control}");
      await waitFor(() => expect(answers).toHaveLength(1));
      expect(answers[0]?.[0]).toBe(IDS.q2);
      expect(answers[0]?.[1]).toMatchObject({ selected: ["The second way"] });
      expect(JSON.stringify(answers[0]?.[1])).toContain("Because it reads well.");
    });
  } finally {
    answer.mockRestore();
  }
});

test.each([
  {
    name: "the mouse",
    press: async (user: Hand, form: HTMLElement) => {
      const answer = form.querySelector<HTMLElement>("[data-ask-action]");
      if (answer === null) throw new Error("the form draws no Answer");
      await user.click(answer);
    },
  },
  { name: "Ctrl+Enter", press: (user: Hand) => user.keyboard("{Control>}{Enter}{/Control}") },
])(
  "after Answer by $name the focus goes from the form to the answer's row, not to the question's",
  async ({ press }) => {
    const given = server();
    given.asks = sampleAsks(given.page.nodes).map((ask) =>
      ask.id === IDS.q2 ? { ...ask, options: [{ label: "The first way" }] } : ask
    );
    const answer = spyOn(api, "answerAsk").mockImplementation((async () => {
      const ask = given.asks?.find((each) => each.id === IDS.q2);
      return { ...ask, state: "answered" };
    }) as never);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await withTree(given, async ({ row, user }) => {
        const q2 = row(`ask/${IDS.q2}`);
        const field = () => q2.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
        await waitFor(() => expect(field()).not.toBeNull());
        const words = given.page.nodes.find(({ id }) => id === IDS.q2)?.text ?? "";
        await user.click(within(q2).getByText(words));
        await waitFor(() => expect(q2.getAttribute("aria-selected")).toBe("true"));
        await user.keyboard("1{Enter}");
        await waitFor(() => expect(document.activeElement).toBe(field()));
        await user.keyboard("Because it reads well.");
        await press(user, q2);
        await waitFor(() => expect(answer).toHaveBeenCalledTimes(1), { timeout: 2_000 });
        const answerRow = await waitFor(() => row(`ask/${IDS.q2}/answer`));
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(answerRow);
        expect(answerRow.getAttribute("aria-selected")).toBe("true");
      });
    } finally {
      stopFocusFixup();
      answer.mockRestore();
    }
  }
);

test("an open question's Answer button stands in the place its row keeps for it, outside the answer box: Tab reaches it right after the field, the tree's keys leave it alone, a refused press says why, and a click sends the answer once however often it is pressed on the way", async () => {
  const given = server();
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2 ? { ...ask, options: [{ label: "One way" }, { label: "Another way" }] } : ask
  );
  const answers: unknown[][] = [];
  const reply = Promise.withResolvers<unknown>();
  const answer = spyOn(api, "answerAsk").mockImplementation((async (...call: unknown[]) => {
    answers.push(call);
    return reply.promise;
  }) as never);
  try {
    await withTree(given, async ({ row, user }) => {
      const q2 = row(`ask/${IDS.q2}`);
      const field = await waitFor(() => {
        const found = q2.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
        if (found === null) throw new Error("the question draws no answer field");
        return found;
      });
      const place = q2.querySelector<HTMLElement>("[data-tree-answer-actions]");
      if (place === null) throw new Error("the row keeps no place for the Answer button");
      expect(
        within(place).getAllByRole("button").length,
        "the row's place holds the answer's buttons"
      ).toBeGreaterThan(0);
      expect(
        q2.querySelector("[data-tree-answering]")?.querySelector("button[data-control]"),
        "no answer button stands in the answer box"
      ).toBeFalsy();
      expect(place.className, "the buttons are hidden until the person answers").toContain(
        "invisible"
      );

      await user.click(within(q2).getByRole("radio", { name: "Other" }));
      await waitFor(() => expect(document.activeElement).toBe(field));
      await waitFor(() => expect(place.className).not.toContain("invisible"));
      const press = within(place).getByRole("button", { name: "Answer" });
      await user.tab();
      expect(document.activeElement, "Tab goes from the field to Answer").toBe(press);
      await user.keyboard("j");
      expect(document.activeElement, "a tree key pressed on Answer moves no selection").toBe(press);
      await user.keyboard("{Enter}");
      const reason = (press.getAttribute("aria-describedby") ?? "").split(" ")[0] ?? "";
      const said = document.getElementById(reason);
      expect(said?.textContent, "the refused press says why").toBe(ASK_FORM_WORDS.refused.answer);
      expect(said?.classList.contains("sr-only"), "and says it where it can be read").toBe(false);
      expect(document.activeElement, "the refused press keeps the focus").toBe(press);
      expect(answers).toEqual([]);

      await user.click(field);
      await user.keyboard("Because it reads well.");
      const action = () => {
        const found = place.querySelector<HTMLButtonElement>("[data-ask-action]");
        if (found === null) throw new Error("the place holds no Answer action");
        return found;
      };
      await user.click(action());
      await waitFor(() => expect(answers, "a click on Answer sends the answer").toHaveLength(1));
      await user.click(action());
      expect(answers, "a second click while the answer is on its way sends nothing").toHaveLength(
        1
      );
      expect(answers[0]?.[0]).toBe(IDS.q2);
      expect(JSON.stringify(answers[0]?.[1])).toContain("Because it reads well.");
      const asked = given.asks?.find((each) => each.id === IDS.q2);
      reply.resolve({ ...asked, state: "answered" });
      await waitFor(() => expect(q2.querySelector("[data-tree-answering]")).toBeNull());
      expect(answers).toHaveLength(1);
    });
  } finally {
    answer.mockRestore();
  }
});

test("Define in an open question's menu takes words selected in the question its row draws, and from there into an option, and sends what the card sends: those words and the ask", async () => {
  const given = server();
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2 ? { ...ask, options: [{ label: "One way" }, { label: "Another way" }] } : ask
  );
  const question = given.page.nodes.find((node) => node.id === IDS.q2)?.text ?? "";
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  try {
    await withTree(given, async ({ row, user }) => {
      const q2 = row(`ask/${IDS.q2}`);
      await user.click(await within(q2).findByRole("radio", { name: "One way" }));
      const place = q2.querySelector<HTMLElement>("[data-tree-answer-actions]");
      if (place === null) throw new Error("the row keeps no place for the Answer button");
      const chevron = within(place).getByRole("button", { name: "More actions" });
      const defineItem = () =>
        within(document.body).getByRole("menuitem", { name: "Define selected words" });
      const words = within(q2).getByText(question);
      const option = q2.querySelector("[data-ask-option-label]");
      if (option === null) throw new Error("the answer draws no option");
      const selectAndOpen = async (to: Node, offset: number) => {
        act(() => chevron.focus());
        const range = document.createRange();
        range.setStart(words, 0);
        range.setEnd(to, offset);
        window.getSelection()?.removeAllRanges();
        window.getSelection()?.addRange(range);
        await user.click(chevron);
      };

      await selectAndOpen(words, words.childNodes.length);
      expect(defineItem(), "words of the question the row draws").toHaveAttribute(
        "aria-disabled",
        "false"
      );
      await user.click(defineItem());
      expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
        { ask_id: IDS.q2, words: [question] },
      ]);
      expect(document.querySelector("[data-define-popover]")).not.toBeNull();
      await user.keyboard("{Escape}");

      await selectAndOpen(option, option.childNodes.length);
      expect(defineItem(), "from the question's words into an option").toHaveAttribute(
        "aria-disabled",
        "false"
      );
      await user.keyboard("{Escape}");
    });
  } finally {
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
});

test("an editor the reader opens right after a line closes keeps the focus, however late the next frame comes", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.activeElement?.closest("[data-tree-line]")).not.toBeNull());
    const releaseFrames = holdFrames();
    let editor: HTMLElement;
    try {
      await user.keyboard("{Escape}");
      expect(document.querySelector("[data-tree-line]")).toBeNull();
      act(() => row(R3).focus());
      await user.keyboard("e");
      editor = within(row(R3)).getByRole("textbox");
      expect(document.activeElement).toBe(editor);
    } finally {
      await releaseFrames();
    }
    expect(within(row(R3)).queryByRole("textbox"), "the editor stays open").toBe(editor);
    expect(document.activeElement).toBe(editor);
  });
});

test("after Escape discards an empty draft, a second Escape leaves focus outside the tree through the next frame", async () => {
  const given = server(
    conversationPage([
      treeNode({ id: IDS.post, kind: "comment", text: "The first post." }),
      treeNode({ id: "c-post-2", kind: "comment", rank: "a1", text: "The last post." }),
    ])
  );
  await withTree(given, async ({ row, user }) => {
    const after = screen.getByRole("button", { name: TREE_WORDS.blankLine });
    const previous = row(POST);
    await pick(user, previous);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.activeElement?.closest("[data-tree-line]")).not.toBeNull());

    const releaseFrames = holdFrames();
    try {
      await user.keyboard("{Escape}");
      expect(document.activeElement).toBe(previous);
      await user.keyboard("{Escape}");
      expect(document.activeElement).toBe(after);
    } finally {
      await releaseFrames();
    }
    expect(document.activeElement).toBe(after);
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

function PageKeys() {
  const [tab, setTab] = useState("conversation");
  const [labels, setLabels] = useState(0);
  useKeymapScope("issue");
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "page-spec-tab",
      keys: "t s",
      label: "Spec tab",
      run: () => setTab("spec"),
    },
    {
      effect: "moves nothing",
      id: "page-labels",
      keys: "l",
      label: "Edit labels",
      run: () => setLabels((count) => count + 1),
    },
  ]);
  return <output data-page-labels={labels} data-page-tab={tab} />;
}

test("on a focused row a page chord runs: t s opens its tab; after t, a page key that continues no chord does nothing, and j still moves to the next row", async () => {
  const page = render(<PageKeys />);
  const shown = (name: string) =>
    page.container.querySelector("output")?.getAttribute(`data-page-${name}`);
  try {
    const given = server();
    await withTree(given, async ({ row, user }) => {
      await pick(user, row(R1));
      await user.keyboard("tl");
      expect(appKeymap.pending()).toBe("");
      expect(document.activeElement).toBe(row(R1));
      expect([shown("tab"), shown("labels")]).toEqual(["conversation", "0"]);
      await user.keyboard("tj");
      expect(row(C1).getAttribute("aria-selected")).toBe("true");
      await user.keyboard("ts");
      await waitFor(() => expect(shown("tab")).toBe("spec"));
      expect(shown("labels")).toBe("0");
      expect(given.sent).toEqual([]);
    });
  } finally {
    page.unmount();
  }
});

test("r on a row that is not a proposal opens a new row under it, as Enter and Write under it do; where nothing may stand under the row, and in the new row's field, r opens nothing", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const lines = () => [...document.querySelectorAll<HTMLElement>("[data-tree-line]")];
    for (const parent of [POST, R2]) {
      await pick(user, row(parent));
      await user.keyboard("r");
      await waitFor(() => expect(lines().map((line) => line.dataset.treeParent)).toEqual([parent]));
      const [line] = lines();
      if (line === undefined) throw new Error(`r opened no row under ${parent}`);
      expect(line.getAttribute("aria-level")).toBe(
        String(Number(row(parent).getAttribute("aria-level")) + 1)
      );
      const field = within(line).getByRole<HTMLTextAreaElement>("textbox", {
        name: TREE_WORDS.fieldLabel,
      });
      await waitFor(() => expect(document.activeElement).toBe(field));
      await user.keyboard("r");
      expect(field.value).toBe("r");
      expect(lines()).toHaveLength(1);
      await user.clear(field);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(lines()).toEqual([]));
    }
    await pick(user, row(Q2));
    await user.keyboard("r");
    await act(() => Bun.sleep(0));
    expect(lines()).toEqual([]);
    expect(given.sent).toEqual([]);
  });
});

test("on a narrow touch screen a first tap beside a row's words only selects it and moves no row, a second opens a line under it, and one tap on the words of a row the reader may edit opens its editor with the caret in it", async () => {
  const testWindow = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: 800 });
  try {
    const given = server();
    await withTree(given, async ({ row, user }) => {
      const before = drawnRows();
      const beside = row(R1).querySelector<HTMLElement>("[data-tree-fields]") ?? row(R1);
      await user.pointer({ keys: "[TouchA]", target: beside });
      expect(row(R1).getAttribute("aria-selected")).toBe("true");
      expect(row(R1).querySelector("[data-tree-editor]")).toBeNull();
      expect(drawnRows()).toEqual(before);
      await user.pointer({ keys: "[TouchA]", target: beside });
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>(
          `[data-tree-line][data-tree-parent="${R1}"]`
        );
        if (found === null) throw new Error(`the tree draws no line under ${R1}`);
        return found;
      });
      expect(document.activeElement).toBe(
        within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
      );
      expect(line.getAttribute("aria-level")).toBe(
        String(Number(row(R1).getAttribute("aria-level")) + 1)
      );
      expect(drawnRows().filter((id) => id !== line.getAttribute("data-tree-row"))).toEqual(before);
      const words = row(R3).querySelector<HTMLElement>("[data-tree-words]") ?? row(R3);
      await user.pointer({ keys: "[TouchA]", target: words });
      expect(document.activeElement).toBe(row(R3).querySelector("[data-tree-editor]"));
      expect(row(R3).getAttribute("aria-selected")).toBe("true");
    });
  } finally {
    testWindow.happyDOM.setViewport({ width: was });
  }
});

test("a reader who may not settle sees the proposals and their state, and no action", async () => {
  const given = server(samplePage({ may_settle: false, may_write: false }));
  await withTree(given, async ({ row, user }) => {
    for (const act of Object.values(TREE_WORDS.acts)) {
      expect(within(row(R1)).queryByRole("button", { name: act })).toBeNull();
    }
    expect(stateOf(row(R1))).toBe("proposed");
    await user.click(button(row(R1), TREE_WORDS.menu.label));
    const menu = await screen.findByRole("menu");
    expect(
      [...menu.querySelectorAll("[data-tree-menu-act]")].map((each) => each.textContent)
    ).toEqual([`${TREE_WORDS.menu.fold}←`, `${TREE_WORDS.menu.zoom}.`]);
  });
});

test("an issue with no question or post opens one empty row at the root, with the caret in it", async () => {
  const given = server(samplePage({ nodes: [] }));
  await withTree(given, async () => {
    const tree = screen.getByRole("tree", { name: TREE_WORDS.treeLabel });
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(tree).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
      )
    );
    const rows = tree.querySelectorAll("[data-tree-row]");
    expect(rows).toHaveLength(1);
    expect(rows[0]?.hasAttribute("data-tree-line")).toBe(true);
    expect(rows[0]?.getAttribute("aria-level")).toBe("1");
    expect(within(tree).queryAllByRole("button")).toHaveLength(0);
    expect(given.reads).toBe(1);
  });
});

test("a first read of the tree that fails shows the error in the tree's place with Retry, and Retry reads the tree", async () => {
  const given = server();
  given.fails = new Error("the tree read failed");
  await withTree(
    given,
    async ({ user }) => {
      const failed = await screen.findByText(TREE_WORDS.failed);
      expect(document.querySelector("[role=tree]")).toBeNull();
      const reads = given.reads;
      given.fails = undefined;
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(document.querySelector("[role=tree]")).not.toBeNull());
      expect(failed.isConnected, "the error stayed after the tree was read").toBe(false);
      expect(given.reads).toBe(reads + 1);
    },
    { waitForTree: false }
  );
});

for (const [named, failure, retries] of [
  [
    "whose cursor was refused to the last",
    new CursorsRefusedError(new ApiError(400, { code: "INVALID_QUERY" })),
    1,
  ],
  ["whose first page was refused", new ApiError(400, { code: "INVALID_QUERY" }), 0],
  ["that Dispatch refuses the reader", new ApiError(403, { code: "FORBIDDEN" }), 0],
] as const) {
  test(`a read of the tree ${named} ${retries === 1 ? "offers Retry in the tree's place, and a later one leaves the rows" : "offers no Retry, and a later one takes the rows away"}`, async () => {
    const given = server();
    given.fails = failure;
    await withTree(
      given,
      async () => {
        await screen.findByText(TREE_WORDS.failed);
        expect(screen.queryAllByRole("button", { name: "Retry" })).toHaveLength(retries);
      },
      { waitForTree: false }
    );
    const later = server();
    await withTree(later, async ({ client }) => {
      const rows = drawnRows();
      later.fails = failure;
      await act(() => client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
      expect(client.getQueryState(conversationTreeKey(KEY))?.status, "the read did not fail").toBe(
        "error"
      );
      expect(drawnRows()).toEqual(retries === 1 ? rows : []);
      expect(screen.queryAllByText(TREE_WORDS.failed)).toHaveLength(retries === 1 ? 0 : 1);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    });
  });
}

test("an open question whose answer box could not be read says so where the box stands, with Retry, and Retry draws the box and keeps the focus in the question", async () => {
  const given = server();
  given.refuseAsks = true;
  await withTree(given, async ({ row, user }) => {
    const question = row(`ask/${IDS.q2}`);
    const line = await waitFor(() => {
      const found = within(question)
        .queryByText(TREE_WORDS.answerFailed)
        ?.closest<HTMLElement>("[role=alert]");
      if (found == null) throw new Error("no line says that the answer box could not be read");
      return found;
    });
    expect(question.querySelector("[data-tree-answering]")).toBeNull();
    const retry = within(line.parentElement as HTMLElement).getByRole("button", {
      name: "Retry",
    });
    const answer = Promise.withResolvers<void>();
    const stopFixup = emulateChromiumFocusFixup();
    try {
      given.refuseAsks = false;
      given.asksHeld = answer.promise;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveTextContent("Retrying…"));
      expect(retry).toHaveFocus();
      answer.resolve();
      await waitFor(() => expect(question.querySelector("[data-tree-answering]")).not.toBeNull());
      expect(within(question).queryByText(TREE_WORDS.answerFailed)).toBeNull();
      await afterFrameAndTasks();
      expect(question).toContainElement(document.activeElement as HTMLElement);
    } finally {
      answer.resolve();
      stopFixup();
    }
  });
});

test("an open question that came after the questions were read says so where its answer box stands when the next read of them fails, with Retry, and Retry draws the box", async () => {
  const given = server();
  const every = given.page;
  const without = (id: string) => every.nodes.filter((node) => node.id !== id);
  given.page = { ...every, nodes: without(IDS.q2) };
  await withTree(given, async ({ client, row, user }) => {
    const asked = issueAsksQuery(KEY).queryKey;
    await waitFor(() => expect(client.getQueryState(asked)?.status).toBe("success"));
    given.refuseAsks = true;
    given.page = every;
    await act(async () => {
      await client.refetchQueries({ queryKey: conversationTreeKey(KEY) });
      await client.refetchQueries({ queryKey: asked });
    });
    expect(client.getQueryState(asked)?.status, "the read did not fail").toBe("error");
    const question = row(`ask/${IDS.q2}`);
    const line = await waitFor(() => {
      const found = within(question)
        .queryByText(TREE_WORDS.answerFailed)
        ?.closest<HTMLElement>("[role=alert]");
      if (found == null) throw new Error("no line says that the answer box could not be read");
      return found;
    });
    given.refuseAsks = false;
    await user.click(
      within(line.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(question.querySelector("[data-tree-answering]")).not.toBeNull());
    expect(within(question).queryByText(TREE_WORDS.answerFailed)).toBeNull();
  });
});

test("an open question keeps its answer box and the focus in it when Dispatch refuses the questions after a save", async () => {
  await withTree(server(), async ({ client, row }) => {
    trackQueryFetches(client);
    const question = row(`ask/${IDS.q2}`);
    const field = await waitFor(() => {
      const found = question.querySelector<HTMLElement>("[data-ask-answer]");
      if (found === null) throw new Error("the open question drew no answer box");
      return found;
    });
    const stopFocusFixup = emulateChromiumFocusFixup();
    const refused = spyOn(api, "listIssueAsks").mockRejectedValue(refusal());
    try {
      const lands = pressSaveStarts(pressOfSave());
      act(() => lands(true));
      act(() => field.focus());
      await act(() => client.refetchQueries({ queryKey: issueAsksQuery(KEY).queryKey }));
      await act(afterFrameAndTasks);
      expect(refused).toHaveBeenCalled();
      expect(field).toHaveFocus();
    } finally {
      refused.mockRestore();
      stopFocusFixup();
    }
  });
});

test("an answer box read before stays as it is when a later read of the questions fails", async () => {
  const given = server();
  await withTree(given, async ({ client, row }) => {
    const question = row(`ask/${IDS.q2}`);
    const form = await waitFor(() => {
      const found = question.querySelector("[data-tree-answering]");
      if (found === null) throw new Error("the open question drew no answer box");
      return found;
    });
    const field = form.querySelector("[data-ask-answer]");
    expect(field, "the answer box holds no field").not.toBeNull();
    given.refuseAsks = true;
    const asked = issueAsksQuery(KEY).queryKey;
    await act(async () => {
      await client.refetchQueries({ queryKey: asked });
    });
    expect(client.getQueryState(asked)?.status, "the read did not fail").toBe("error");
    expect(question.querySelector("[data-tree-answering]")).toBe(form);
    expect(form.querySelector("[data-ask-answer]"), "the field left the answer box").toBe(field);
    expect(within(question).queryByText(TREE_WORDS.answerFailed)).toBeNull();
  });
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

const POST = `comment/${IDS.post}`;
const REPLY2 = `comment/${IDS.reply2}`;
const C2 = `check/${IDS.c2}`;

const crumbs = () =>
  [...document.querySelectorAll("[data-tree-crumb]")].map((each) => each.textContent ?? "");

const crumbHere = () => document.querySelector("[data-tree-crumb-here]")?.textContent ?? "";

async function pick(_user: ReturnType<typeof userEvent.setup>, row: HTMLElement): Promise<void> {
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
}

test("a row the reader zooms into with . is the tree, with the breadcrumb above it; , and the crumb go back out", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const whole = drawnRows();
    await pick(user, row(R3));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()).toEqual([R3, C2]));
    expect(row(R3).getAttribute("aria-level")).toBe("1");
    expect(crumbs()).toEqual([
      TREE_WORDS.wholeTree,
      expect.stringContaining("The map on the left"),
    ]);
    expect(crumbHere()).toContain("The map marks each root");
    expect(document.activeElement).toBe(row(R3));

    await user.keyboard(",");
    await waitFor(() => expect(drawnRows()).toEqual([POST, REPLY2, R3, C2]));
    expect(crumbs()).toEqual([TREE_WORDS.wholeTree]);
    expect(crumbHere()).toContain("The map on the left");

    await user.keyboard(",");
    await waitFor(() => expect(drawnRows()).toEqual(whole));
    expect(crumbs()).toEqual([]);

    await pick(user, row(R3));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()).toEqual([R3, C2]));
    await user.click(document.querySelector<HTMLElement>(`[data-tree-crumb=""]`) ?? document.body);
    await waitFor(() => expect(drawnRows()).toEqual(whole));
  });
});

const Q1 = `ask/${IDS.q1}`;
const Q2 = `ask/${IDS.q2}`;

function entry(id: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-tree-map="${id}"]`);
  if (found === null) throw new Error(`Contents lists no entry ${id}`);
  return found;
}

const markedEntry = () =>
  document.querySelector('[data-tree-map][aria-current="true"]')?.getAttribute("data-tree-map");

test("a press on a Contents entry opens its row as the zoom does, with the row selected and the breadcrumb above it, from the whole tree and from inside another zoom", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(entry(POST));
    await waitFor(() => expect(drawnRows()).toEqual([POST, REPLY2, R3, C2]));
    expect(crumbs()).toEqual([TREE_WORDS.wholeTree]);
    expect(crumbHere()).toContain("The map on the left");
    await waitFor(() => expect(document.activeElement).toBe(row(POST)));
    expect(row(POST).getAttribute("aria-selected")).toBe("true");

    await pick(user, row(R3));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()).toEqual([R3, C2]));
    await user.click(entry(Q2));
    await waitFor(
      () => expect(drawnRows(), "the press outside the zoomed branch opened nothing").toEqual([Q2]),
      { timeout: 2000 }
    );
    await waitFor(() => expect(document.activeElement).toBe(row(Q2)));
  });
});

test("a press on the Contents entry of a folded row opens it with everything under it, as the zoom key does", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(Q1));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()[0]).toBe(Q1));
    const branch = drawnRows();
    expect(branch, "the branch holds a requirement under its answer").toContain(R1);
    await user.keyboard(",");
    await waitFor(() => expect(crumbs()).toEqual([]));

    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(drawnRows()).not.toContain(R1));
    await user.click(entry(Q1));
    await waitFor(() => expect(drawnRows()[0]).toBe(Q1));
    expect(drawnRows()).toEqual(branch);
  });
});

test("while a row is open, Contents marks that row, or the nearest entry above a row it does not list; on the whole tree it marks where the reader is", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const here = markedEntry();
    expect(here, "the whole tree marks the first question that waits on the reader").toBe(Q2);
    await user.click(entry(POST));
    await waitFor(() => expect(drawnRows()).toEqual([POST, REPLY2, R3, C2]));
    expect(markedEntry()).toBe(POST);

    await user.click(document.querySelector<HTMLElement>(`[data-tree-crumb=""]`) ?? document.body);
    await waitFor(() => expect(markedEntry()).toBe(here));
    await pick(user, row(R1));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()).toEqual([R1, C1]));
    expect(markedEntry(), "a row Contents does not list marks the entry above it").toBe(
      `${Q1}/answer`
    );
    await user.keyboard(",");
    await user.keyboard(",");
    await waitFor(() => expect(markedEntry()).toBe(Q1));
    await user.keyboard(",");
    await waitFor(() => expect(crumbs()).toEqual([]));
    expect(markedEntry()).toBe(here);
  });
});

test("with more than three levels above the open row, the breadcrumb shows the first post, … and the two levels just above the row; … shows every level in its place and hands a key press's focus to the second level", async () => {
  const words = (level: number) => `Level ${level} of the chain.`;
  const levels: ConversationNode[] = [];
  for (const level of [1, 2, 3, 4, 5, 6]) {
    levels.push(
      treeNode(
        { id: `c-level-${level}`, kind: "comment", text: words(level) },
        levels.at(-1) ?? null
      )
    );
  }
  const given = server(samplePage({ nodes: levels }));
  await withTree(given, async ({ row, user }) => {
    await pick(user, row("comment/c-level-6"));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()).toEqual(["comment/c-level-6"]));
    expect(crumbs()).toEqual([TREE_WORDS.wholeTree, words(1), words(4), words(5)]);
    expect(crumbHere()).toBe(words(6));
    const between = document.querySelector<HTMLElement>("[data-tree-crumbs-between]");
    expect(between?.getAttribute("aria-label")).toBe(TREE_WORDS.crumbsBetween(2));
    expect(between?.tabIndex).toBe(0);

    act(() => between?.focus());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(crumbs()).toEqual([TREE_WORDS.wholeTree, ...[1, 2, 3, 4, 5].map(words)])
    );
    expect(document.querySelector("[data-tree-crumbs-between]")).toBeNull();
    expect(document.activeElement?.textContent).toBe(words(2));
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(drawnRows()).toEqual([2, 3, 4, 5, 6].map((level) => `comment/c-level-${level}`))
    );
    expect(crumbs()).toEqual([TREE_WORDS.wholeTree, words(1)]);
    expect(document.querySelector("[data-tree-crumbs-between]")).toBeNull();
  });
});
test("n moves to the next proposal that waits, q to the next open question, and each says so when there is none", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(POST));
    await user.keyboard("q");
    await waitFor(() => expect(document.activeElement).toBe(row(`ask/${IDS.q2}`)));
    await user.keyboard("n");
    await waitFor(() => expect(document.activeElement).toBe(row(R3)));
    await user.keyboard("n");
    await waitFor(() => expect(document.activeElement).toBe(row(C2)));
    await user.keyboard("n");
    await waitFor(() => expect(document.activeElement).toBe(row(R1)));
  });
});

const menuActs = () =>
  [...(screen.queryByRole("menu")?.querySelectorAll("[data-tree-menu-act]") ?? [])].map((each) =>
    each.getAttribute("data-tree-menu-act")
  );

test("Escape in the dialog that declines an open question closes that dialog at once, and the question keeps its answer field", async () => {
  const given = server();
  given.asks = sampleAsks(given.page.nodes);
  await withTree(given, async ({ row, user }) => {
    const question = () => row(`ask/${IDS.q2}`);
    const dialog = () => screen.queryByRole("dialog", { name: "Decline to answer" });
    await waitFor(() => expect(question().querySelector("[data-ask-menu-button]")).not.toBeNull());
    await user.click(
      question().querySelector<HTMLElement>("[data-ask-menu-button]") as HTMLElement
    );
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    await waitFor(() =>
      expect(dialog()?.querySelector("textarea")).toBe(
        document.activeElement as HTMLTextAreaElement
      )
    );
    await user.keyboard("Not ours.{Escape}");
    await waitFor(() => expect(dialog()).toBeNull());
    expect(question().querySelector("[data-ask-answer]")).not.toBeNull();
  });
});

test("Escape in the box that rewrites an open question with instructions closes the box and gives the focus back to the question's More actions", async () => {
  const given = server();
  given.asks = sampleAsks(given.page.nodes);
  await withTree(given, async ({ row, user }) => {
    const question = () => row(`ask/${IDS.q2}`);
    const more = () => question().querySelector<HTMLElement>("[data-ask-menu-button]");
    await waitFor(() => expect(more()).not.toBeNull());
    await user.click(more() as HTMLElement);
    await user.click(await screen.findByRole("menuitem", { name: /^Rewrite with instructions/ }));
    await waitFor(() =>
      expect(document.activeElement?.hasAttribute("data-rewrite-instructions-field")).toBe(true)
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(document.querySelector("[data-rewrite-instructions]")).toBeNull());
    await afterFrameAndTasks();
    expect(more()).not.toBeNull();
    expect(document.activeElement).toBe(more());
  });
});

test("the row's menu stands in the page itself, where the pane that holds the outline cannot cut it off", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.menu.label));
    const menu = await screen.findByRole("menu");
    expect(
      menu.closest("[data-base-ui-portal]")?.parentElement,
      "the menu stands in the page's body"
    ).toBe(document.body);
    expect(menu.closest("[data-conversation-tree]"), "no part of the outline holds the menu").toBe(
      null
    );
  });
});

test("a press on a row's bullet opens its menu: write under it, edit a proposal, fold, zoom; each does what its key does, and Escape closes it", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).toEqual(["write", "edit", "indent", "fold", "zoom"]));
    expect(document.activeElement?.getAttribute("data-tree-menu-act")).toBe("write");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(row(R1)));

    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).toEqual(["write", "edit", "indent", "fold", "zoom"]));
    await user.click(screen.getByRole("menuitem", { name: /^Fold/ }));
    await waitFor(() => expect(drawnRows()).not.toContain(C1));
    expect(screen.queryByRole("menu")).toBeNull();

    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await user.click(await screen.findByRole("menuitem", { name: /^Unfold/ }));
    await waitFor(() => expect(drawnRows()).toContain(C1));

    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await user.click(await screen.findByRole("menuitem", { name: /^Zoom in/ }));
    await waitFor(() => expect(drawnRows()).toEqual([R1, C1]));

    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await user.click(await screen.findByRole("menuitem", { name: /^Edit/ }));
    await waitFor(() =>
      expect(within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel })).toBeTruthy()
    );

    await user.keyboard("{Escape}");
    await user.click(button(row(R1), TREE_WORDS.menu.label));
    await user.click(await screen.findByRole("menuitem", { name: /^Write under it/ }));
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).not.toBeNull());
    expect(document.querySelector("[data-tree-line]")?.getAttribute("data-tree-parent")).toBe(R1);
  });
});

test("words selected in a row are quoted into a new row under it, which q opens", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const post = given.page.nodes.find((node) => `comment/${node.id}` === POST);
    if (post === undefined) throw new Error("the fixture holds no post");
    const words = within(row(POST)).getByText(post.text);
    const range = document.createRange();
    range.selectNodeContents(words);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });
    const bar = await screen.findByRole("toolbar", { name: "Selected words" });
    expect(within(bar).getByRole("button", { name: /Quote/ })).toBeTruthy();

    await user.keyboard("q");
    const line = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-tree-line]");
      if (found === null) throw new Error("the quote opened no row");
      return found;
    });
    expect(line.getAttribute("data-tree-parent")).toBe(POST);
    const field = within(line).getByRole<HTMLTextAreaElement>("textbox", {
      name: TREE_WORDS.fieldLabel,
    });
    await waitFor(() => expect(field.value.startsWith("> ")).toBe(true));
    expect(field.value.trimEnd()).toBe(`> ${post.text}`);
  });
});

const FIRST_RULE = samplePage().nodes.find((node) => node.id === IDS.r1)?.text ?? "";

test.each([
  [
    "the words its writer gave it",
    `[the *first* rule](${R1_ADDRESS})`,
    `[the *first* rule](${R1_ADDRESS})`,
  ],
  ["the words of the row it names", R1_ADDRESS, `[${FIRST_RULE}](${R1_ADDRESS})`],
])("a quoted link to a requirement keeps %s", async (_, written, quoted) => {
  const given = server();
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) =>
      node.id === IDS.r3
        ? { ...node, text: `It follows ${written} above.`, text_tree: undefined }
        : node
    ),
  };
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    const link = await linkIn(row(R3), CITED);
    const words = link.closest("p");
    if (words === null) throw new Error("the link stands in no paragraph");
    window.getSelection()?.selectAllChildren(words);
    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });
    await screen.findByRole("toolbar", { name: "Selected words" });
    await user.keyboard("q");
    const field = await waitFor(() => {
      const line = document.querySelector<HTMLElement>("[data-tree-line]");
      if (line === null) throw new Error("the quote opened no row");
      return within(line).getByRole<HTMLTextAreaElement>("textbox", {
        name: TREE_WORDS.fieldLabel,
      });
    });
    await waitFor(() => expect(field.value.trimEnd()).toBe(`> It follows ${quoted} above.`));
  });
});

const HELD_ASK = "a-ask-3";
const HELD_RULE = "5f0c9b61-3a2d-41e7-9c84-0b7a6d2e51f3";

function nodesUnderAnAnsweredQuestion(): ConversationPage {
  const page = samplePage();
  const post = page.nodes.find((node) => node.id === IDS.post);
  if (post === undefined) throw new Error("the sample tree holds no post");
  const question = answered(
    treeNode(
      {
        id: HELD_ASK,
        kind: "ask",
        made_at: "2026-12-21T11:00:00Z",
        text: "Which reader reads the lease first?",
      },
      post
    ),
    { at: "2026-12-21T11:10:00Z", text: "The one that holds it." }
  );
  const rule = treeNode(
    {
      id: HELD_RULE,
      kind: "requirement",
      made_at: "2026-12-21T11:20:00Z",
      revision: "61",
      state: "proposed",
      text: "Each reader reads its own lease.",
    },
    question
  );
  return { ...page, nodes: [...page.nodes, question, rule] };
}

test("Shift+Tab takes a requirement out from under the question it stands in, over the answer the tree draws between them, and Ctrl+Z puts it back", async () => {
  const given = server();
  given.page = nodesUnderAnAnsweredQuestion();
  await withTree(given, async ({ row, user }) => {
    const rule = row(`requirement/${HELD_RULE}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(given.sent.at(-1)?.[0]?.op).toBe("move"));
    expect(given.sent.at(-1)?.[0]).toMatchObject({
      after: `dispatch://${KEY}/ask/${HELD_ASK}`,
      node: `dispatch://requirement/${HELD_RULE}`,
      op: "move",
      under: `dispatch://${KEY}/comment/${IDS.post}`,
    });

    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent.length).toBeGreaterThan(1));
    expect(given.sent.at(-1)?.[0]).toMatchObject({
      node: `dispatch://requirement/${HELD_RULE}`,
      op: "move",
      under: `dispatch://${KEY}/ask/${HELD_ASK}`,
    });
  });
});

const HELD_CHECK = "8c3e1f72-4b9a-4d06-a5e8-2f7b1c9d0e64";

function nodesWithACheckOfTwoRequirements(): ConversationPage {
  const page = nodesUnderAnAnsweredQuestion();
  const rule = page.nodes.find((node) => node.id === HELD_RULE);
  if (rule === undefined) throw new Error("the tree holds no requirement under the question");
  const check = treeNode(
    {
      attributes: { negative_control: "Two readers share one lease and the run holds." },
      id: HELD_CHECK,
      kind: "check",
      made_at: "2026-12-21T11:25:00Z",
      revision: "62",
      serves: [`dispatch://requirement/${HELD_RULE}`, R1_ADDRESS],
      state: "proposed",
      text: "A second reader of a held lease is refused.",
    },
    rule
  );
  return { ...page, nodes: [...page.nodes, check] };
}

test("a check has no move: Tab and Shift+Tab send nothing and its menu offers neither", async () => {
  const given = server();
  given.page = nodesWithACheckOfTwoRequirements();
  await withTree(given, async ({ row, user }) => {
    const check = row(`check/${HELD_CHECK}`);
    act(() => check.focus());
    await waitFor(() => expect(check.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await user.keyboard("{Tab}");
    await user.click(button(check, TREE_WORDS.menu.label));
    await waitFor(() => expect(menuActs()).not.toHaveLength(0));
    expect(menuActs()).not.toContain("indent");
    expect(menuActs()).not.toContain("outdent");
    expect(given.sent).toEqual([]);
  });
});

test("a requirement moved with its check sends its own move alone, and so does the undo: the check's links stay as they are", async () => {
  const given = server();
  given.page = nodesWithACheckOfTwoRequirements();
  await withTree(given, async ({ row, user }) => {
    const rule = row(`requirement/${HELD_RULE}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    expect(given.sent[0]).toEqual([
      {
        after: `dispatch://${KEY}/ask/${HELD_ASK}`,
        node: `dispatch://requirement/${HELD_RULE}`,
        op: "move",
        revision: "61",
        under: `dispatch://${KEY}/comment/${IDS.post}`,
      },
    ]);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]?.map((op) => op.op)).toEqual(["move"]);
    expect(given.sent[1]?.[0]).not.toHaveProperty("serves");
  });
});

test("Ctrl+Z after Shift+Tab puts a first child back first, before its sibling: the undo names its parent as the row above it", async () => {
  const given = server();
  const page = nodesUnderAnAnsweredQuestion();
  const question = page.nodes.find((node) => node.id === HELD_ASK);
  if (question === undefined) throw new Error("the tree holds no question");
  const sibling = treeNode(
    {
      id: "3b8d6e21-9c4f-4a07-b5e2-1d6f8a0c7e93",
      kind: "requirement",
      made_at: "2026-12-21T11:30:00Z",
      revision: "63",
      state: "proposed",
      text: "A lease outlives its reader by one beat.",
    },
    question
  );
  given.page = { ...page, nodes: [...page.nodes, sibling] };
  await withTree(given, async ({ row, user }) => {
    const rule = row(`requirement/${HELD_RULE}`);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    expect(given.sent[1]).toEqual([
      {
        after: `dispatch://${KEY}/ask/${HELD_ASK}`,
        node: `dispatch://requirement/${HELD_RULE}`,
        op: "move",
        revision: "1010",
        under: `dispatch://${KEY}/ask/${HELD_ASK}`,
      },
    ]);
  });
});

test("a requirement under a question of the issue itself has no way out, and the reader's own post indents under the question above it", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const rule = row(R1);
    act(() => rule.focus());
    await waitFor(() => expect(rule.getAttribute("aria-selected")).toBe("true"));
    const before = given.sent.length;
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    expect(given.sent.length).toBe(before);
    expect(rule.textContent).toContain(TREE_WORDS.reports.standsNowhere);

    const post = row(POST);
    act(() => post.focus());
    await waitFor(() => expect(post.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Tab}");
    await waitFor(() => expect(given.sent.length).toBeGreaterThan(before));
    expect(given.sent.at(-1)?.[0]).toMatchObject({
      node: `dispatch://${KEY}/comment/${IDS.post}`,
      op: "move",
      under: `dispatch://${KEY}/ask/${IDS.q2}`,
    });
  });
});

test("a move the server refuses because the row is a reply says so and nothing moves", async () => {
  const given = server();
  given.refuse = () =>
    new ApiError(400, {
      code: "NODE_OPERATION_INPUT",
      error: "the comment is a reply, and a reply stands under what it replies to",
    });
  await withTree(given, async ({ row, user }) => {
    const post = row(POST);
    act(() => post.focus());
    await waitFor(() => expect(post.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Tab}");
    await waitFor(() => expect(post.textContent).toContain(TREE_WORDS.notes.replyStays));
    expect(row(POST).getAttribute("aria-level")).toBe(post.getAttribute("aria-level"));
  });
});

const OWN_POST = "c-own-post";
const OWN_CHECK = "2d7f8b40-6c19-4ae5-91d3-7b0e4f5a8c21";

function nodesWithOwnPostUnderARule(): ConversationPage {
  const page = samplePage();
  const rule = page.nodes.find((node) => node.id === IDS.r3);
  if (rule === undefined) throw new Error("the sample tree holds no requirement under a post");
  const check = treeNode(
    {
      attributes: { negative_control: "The reader's lease is dropped and the run holds." },
      id: OWN_CHECK,
      kind: "check",
      made_at: "2026-12-21T10:15:00Z",
      revision: "58",
      serves: [`dispatch://requirement/${IDS.r3}`],
      state: "proposed",
      text: "A reader with no lease is refused.",
    },
    rule
  );
  const own = treeNode(
    {
      author: [READER],
      id: OWN_POST,
      kind: "comment",
      made_at: "2026-12-21T10:16:00Z",
      text: "I read this one every morning.",
    },
    rule
  );
  return { ...page, nodes: [...page.nodes, check, own] };
}

test("the reader's own post under a requirement moves under the check above it and back out, each through the server", async () => {
  const given = server();
  given.page = nodesWithOwnPostUnderARule();
  await withTree(given, async ({ row, user }) => {
    const own = row(`comment/${OWN_POST}`);
    act(() => own.focus());
    await waitFor(() => expect(own.getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{Tab}");
    await waitFor(() => expect(given.sent.at(-1)?.[0]?.op).toBe("move"));
    expect(given.sent.at(-1)?.[0]).toMatchObject({
      node: `dispatch://${KEY}/comment/${OWN_POST}`,
      op: "move",
      under: `dispatch://check/${OWN_CHECK}`,
    });

    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(given.sent.length).toBeGreaterThan(1));
    expect(given.sent.at(-1)?.[0]).toMatchObject({
      after: `dispatch://check/${OWN_CHECK}`,
      node: `dispatch://${KEY}/comment/${OWN_POST}`,
      op: "move",
      under: `dispatch://requirement/${IDS.r3}`,
    });
  });
});

test("the key help lists the tree's keys: zoom, the next proposal and question, the two that move a row, the fold keys, the next link and the way out", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R1));
    const keys = appKeymap.describe().filter((entry) => entry.scope === "tree");
    const shown = new Map(keys.map((entry) => [entry.id, entry]));
    for (const id of [
      "tree-zoom-in",
      "tree-zoom-out",
      "tree-next-waiting",
      "tree-next-question",
      "tree-indent",
      "tree-outdent",
      "tree-fold-toggle",
      "tree-unfold-all",
      "tree-next-link",
      "tree-leave",
    ]) {
      const entry = shown.get(id);
      if (entry === undefined) throw new Error(`the key help holds no ${id}`);
      expect(entry.keys.length).toBeGreaterThan(0);
      expect(entry.label.length).toBeGreaterThan(0);
    }
    expect(shown.get("tree-zoom-in")?.keys).toEqual(["."]);
    expect(shown.get("tree-outdent")?.keys).toEqual(["Shift+Tab"]);
    expect(
      ["tree-fold-toggle", "tree-unfold-all", "tree-next-link", "tree-leave"].map(
        (id) => shown.get(id)?.keys
      )
    ).toEqual([["o"], ["z"], ["f"], ["Escape"]]);
    const help = render(
      <MemoryRouter>
        <ShortcutHelp onClose={() => {}} snapshot={appKeymap.describe()} />
      </MemoryRouter>
    );
    try {
      const list = await screen.findByRole("dialog");
      expect(within(list).getByText("Tree")).toBeTruthy();
      for (const label of [
        "Next open question",
        "Next proposal that waits for you",
        "Put the row under the one above it",
        "Answer; write beside a post, under a post you zoomed into, or under any other row",
        "Reject the proposal; on any other row, write a new row under it",
        "Fold the row, or unfold it",
        "Unfold every row you folded",
        "Next link in the row",
        "Back to the row from a link or control in it; from the row, out of the tree",
      ]) {
        expect(within(list).getByText(label)).toBeTruthy();
      }
    } finally {
      help.unmount();
    }
  });
});

test("o folds the focused row and unfolds it again, the focus stays on it, and on a row with nothing under it o does nothing", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const whole = drawnRows();
    await pick(user, row(R1));
    await user.keyboard("o");
    await waitFor(() => expect(drawnRows()).not.toContain(C1));
    expect(row(R1).getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(row(R1));
    await user.keyboard("o");
    await waitFor(() => expect(drawnRows()).toEqual(whole));
    expect(document.activeElement).toBe(row(R1));
    await pick(user, row(C1));
    await user.keyboard("o");
    await act(() => Bun.sleep(20));
    expect(drawnRows()).toEqual(whole);
    expect(document.activeElement).toBe(row(C1));
  });
});

test("z unfolds every row the reader folded, wherever the focus is, and keeps the focus on its row", async () => {
  const given = server();
  await withTree(given, async ({ row, user }) => {
    const whole = drawnRows();
    await pick(user, row(R1));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(drawnRows()).not.toContain(C1));
    await pick(user, row(POST));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(drawnRows()).not.toContain(R3));
    await pick(user, row(Q2));
    await user.keyboard("z");
    await waitFor(() => expect(drawnRows()).toEqual(whole));
    expect(document.activeElement).toBe(row(Q2));
  });
});

function citingTwoRows(): ConversationPage {
  const page = samplePage();
  return {
    ...page,
    nodes: page.nodes.map((node) =>
      node.id === IDS.r3
        ? {
            ...node,
            text: `It follows [the first rule](${R1_ADDRESS}) and [its check](${C1_ADDRESS}).`,
            text_tree: undefined,
          }
        : node
    ),
  };
}

test("f goes to the next link in the focused row's words, and from the last back to the first; on a row whose words hold no link it leaves the focus on the row", async () => {
  const given = server(citingTwoRows());
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    const first = await linkIn(row(R3), CITED);
    const second = await linkIn(row(R3), `[data-dispatch-ref="${C1_ADDRESS}"]`);
    await user.keyboard("f");
    expect(document.activeElement).toBe(first);
    await user.keyboard("f");
    expect(document.activeElement).toBe(second);
    await user.keyboard("f");
    expect(document.activeElement).toBe(first);
    expect(row(R3).getAttribute("aria-selected")).toBe("true");
    await pick(user, row(C2));
    await user.keyboard("f");
    expect(document.activeElement).toBe(row(C2));
  });
});

test("Escape on a link in a row gives the row back; Escape on the row leaves the tree for the next stop after it, also after a caret in the row was left", async () => {
  const given = server(citingTwoRows());
  await withTree(given, async ({ row, user }) => {
    const tree = screen.getByRole("tree", { name: TREE_WORDS.treeLabel });
    const after = document.querySelector<HTMLElement>("[data-tree-blank]");
    if (after === null) throw new Error("the tree draws no blank line after it");
    await pick(user, row(R3));
    const link = await linkIn(row(R3), CITED);
    act(() => link.focus());
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(row(R3));
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(after);
    expect(tree.contains(document.activeElement)).toBe(false);
    await user.keyboard("j");
    expect(row(R3).getAttribute("aria-selected")).toBe("true");

    await pick(user, row(R1));
    await user.keyboard("e");
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(row(R1)).getByRole("textbox", { name: TREE_WORDS.editLabel })
      )
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(document.activeElement).toBe(row(R1)));
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(after);
  });
});

test("a stored address of a row of this tree is drawn as the row's words, not as the address", async () => {
  const given = server();
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) =>
      node.id === IDS.r3
        ? { ...node, text: `It follows dispatch://requirement/${IDS.r1}`, text_tree: undefined }
        : node
    ),
  };
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    await waitFor(() => {
      const words = row(R3).textContent ?? "";
      expect(words).toContain("Each requirement stands under");
      expect(words).not.toContain(`dispatch://requirement/${IDS.r1}`);
    });
  });
});

test("a row that cites another row of this tree draws the words and the press goes to that row", async () => {
  const given = server();
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) =>
      node.id === IDS.r3
        ? {
            ...node,
            text: `It follows [the first rule](dispatch://requirement/${IDS.r1}) above.`,
            text_tree: undefined,
          }
        : node
    ),
  };
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    const cited = await waitFor(() => {
      const found = row(R3).querySelector<HTMLElement>(
        `[data-dispatch-ref="dispatch://requirement/${IDS.r1}"]`
      );
      if (found === null) throw new Error("the row drew no link to the other row");
      return found;
    });
    expect(cited.textContent).toContain("the first rule");
    expect(cited.tagName).toBe("A");
    expect(cited.getAttribute("role")).toBe("link");
    expect(cited.getAttribute("tabindex")).toBe("0");
    expect(cited.getAttribute("href"), "it opens no page of its own").toBeNull();
    act(() => cited.focus());
    expect(document.activeElement).toBe(cited);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(row(R1).getAttribute("aria-selected")).toBe("true"));
    await pick(user, row(R3));
    await user.click(cited);
    await waitFor(() => expect(row(R1).getAttribute("aria-selected")).toBe("true"));
  });
});

function citingTheFirstRule(): ConversationPage {
  const page = nodesWithACheckOfTwoRequirements();
  return {
    ...page,
    nodes: page.nodes.map((node) => {
      if (node.id === IDS.r3) {
        return {
          ...node,
          text: `It follows [the first rule](${R1_ADDRESS}) above.`,
          text_tree: undefined,
        };
      }
      if (node.id === IDS.r2) {
        return {
          ...node,
          text: `It holds as [the first check](${C1_ADDRESS}) runs.`,
          text_tree: undefined,
        };
      }
      return node;
    }),
  };
}

const linkIn = (element: HTMLElement, selector: string): Promise<HTMLElement> =>
  waitFor(() => {
    const found = element.querySelector<HTMLElement>(selector);
    if (found === null) throw new Error(`the row draws no link ${selector}`);
    return found;
  });

const CITED = `[data-dispatch-ref="${R1_ADDRESS}"]`;
const SERVED = `[data-tree-select="${R1}"]`;
const HELD = `check/${HELD_CHECK}`;
const ELSEWHERE = "5f0d2c1b-7a6e-4c39-9b84-1e2d3c4b5a69";

async function foldAndZoom(
  user: ReturnType<typeof userEvent.setup>,
  row: (id: string) => HTMLElement,
  zoom: string
): Promise<void> {
  await pick(user, row(Q1));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(drawnRows()).not.toContain(R1));
  await pick(user, row(zoom));
  await user.keyboard(".");
  await waitFor(() => expect(drawnRows()[0]).toBe(zoom));
}

test.each([
  ["a reference in the words", R3, CITED],
  ["a Serves link", HELD, SERVED],
])(
  "%s to a row in a folded branch outside the zoom unfolds it, leaves the zoom and puts the focus on the row, by a press and by Enter on the link",
  async (_, from, selector) => {
    const given = server();
    given.page = citingTheFirstRule();
    await withTree(given, async ({ row, user }) => {
      await foldAndZoom(user, row, POST);
      await pick(user, row(from));
      await user.click(await linkIn(row(from), selector));
      await waitFor(() => expect(document.activeElement).toBe(row(R1)));
      expect(row(R1).getAttribute("aria-selected")).toBe("true");
      expect(crumbs(), "the zoom is left").toEqual([]);

      await foldAndZoom(user, row, POST);
      await pick(user, row(from));
      const link = await linkIn(row(from), selector);
      act(() => link.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(document.activeElement).toBe(row(R1)));
      expect(crumbs()).toEqual([]);
      expect(
        document.querySelector("[data-tree-line]"),
        "Enter on the link opened no row"
      ).toBeNull();
      expect(given.sent).toEqual([]);
    });
  }
);

test("words that cite a requirement this tree does not hold are plain words, with no tab stop", async () => {
  const given = server();
  given.page = {
    ...given.page,
    nodes: given.page.nodes.map((node) =>
      node.id === IDS.r3
        ? {
            ...node,
            text: `It follows [a rule elsewhere](dispatch://requirement/${ELSEWHERE}) and [the first rule](${R1_ADDRESS}).`,
            text_tree: undefined,
          }
        : node
    ),
  };
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    const held = await linkIn(row(R3), CITED);
    await waitFor(() => expect(held.getAttribute("role")).toBe("link"));
    expect(row(R3).textContent).toContain("a rule elsewhere");
    const links = [...row(R3).querySelectorAll('[role="link"], a[href]')];
    expect(links.map((link) => link.textContent)).toEqual(["the first rule"]);
  });
});

test("words already drawn become a link when the row they cite arrives, and plain words again when it goes", async () => {
  const given = server();
  const without = given.page.nodes.map((node) =>
    node.id === IDS.r3
      ? {
          ...node,
          text: `It follows [a rule elsewhere](dispatch://requirement/${ELSEWHERE}) and [the first rule](${R1_ADDRESS}).`,
          text_tree: undefined,
        }
      : node
  );
  const arriving = without.flatMap((node) =>
    node.id === IDS.r3 ? [{ ...node, id: ELSEWHERE, text: "The rule that arrived." }] : []
  );
  given.page = { ...given.page, nodes: without };
  await withTree(given, async ({ client, row, user }) => {
    const target = `requirement/${ELSEWHERE}`;
    const reads = async (nodes: typeof without) => {
      given.page = { ...given.page, nodes };
      await act(async () => {
        await client.invalidateQueries({ queryKey: ["conversation-tree", KEY] });
      });
    };
    const links = () =>
      [...row(R3).querySelectorAll<HTMLElement>('[role="link"], a[href], [tabindex="0"] a')].map(
        (link) => link.textContent
      );
    await pick(user, row(R3));
    await waitFor(() => expect(links()).toEqual(["the first rule"]));
    await reads([...without, ...arriving]);
    await waitFor(() => expect(drawnRows()).toContain(target));
    await waitFor(() => expect(links()).toEqual(["a rule elsewhere", "the first rule"]));
    await user.click(within(row(R3)).getByText("a rule elsewhere"));
    await waitFor(() => expect(row(target).getAttribute("aria-selected")).toBe("true"));
    await reads(without);
    await waitFor(() => expect(drawnRows()).not.toContain(target));
    await waitFor(() => expect(links()).toEqual(["the first rule"]));
    expect(row(R3).textContent).toContain("a rule elsewhere");
  });
});

test("a link to a row inside the zoom keeps the zoom; Enter on a row itself still opens a line under it", async () => {
  const given = server();
  given.page = citingTheFirstRule();
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(Q1));
    await user.keyboard(".");
    await waitFor(() => expect(drawnRows()[0]).toBe(Q1));
    await pick(user, row(R1));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(drawnRows()).not.toContain(C1));
    await pick(user, row(R2));
    await user.click(await linkIn(row(R2), `[data-dispatch-ref="${C1_ADDRESS}"]`));
    await waitFor(() => expect(document.activeElement).toBe(row(C1)));
    expect(drawnRows()[0]).toBe(Q1);
    expect(drawnRows(), "the zoom stays: the post outside it is not drawn").not.toContain(POST);

    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.querySelector("[data-tree-line]")).not.toBeNull());
  });
});

test("a row opened from another tab is unfolded, drawn outside the zoom and focused, and the same row opens again after the reader went away", async () => {
  const given = server();
  given.page = citingTheFirstRule();
  await withTree(given, async ({ retarget, row, user }) => {
    await foldAndZoom(user, row, POST);
    retarget(R1);
    await waitFor(() => expect(document.activeElement).toBe(row(R1)));
    expect(crumbs()).toEqual([]);

    retarget(null);
    await foldAndZoom(user, row, POST);
    retarget(R1);
    await waitFor(() => expect(document.activeElement).toBe(row(R1)));
    expect(crumbs()).toEqual([]);
  });
});

test.each([
  { by: "a link", scrolls: true },
  { by: "Back from another page", scrolls: false },
])(
  "a row's address reached by $by focuses the row, and scrolls to it: $scrolls",
  async ({ scrolls }) => {
    const leave = scrolls ? undefined : comeBackFromAnotherPage();
    const scroll = spyOn(Element.prototype, "scrollIntoView");
    try {
      await withTree(
        server(),
        async ({ row }) => {
          await waitFor(() => expect(document.activeElement).toBe(row(R1)));
          await afterFrameAndTasks();
          expect(scroll.mock.contexts.includes(row(R1))).toBe(scrolls);
          expect(scroll.mock.calls.length > 0).toBe(scrolls);
        },
        { target: R1 }
      );
    } finally {
      scroll.mockRestore();
      leave?.();
    }
  }
);

test("each drawn row says its place among its siblings and how many they are", async () => {
  const given = server();
  await withTree(given, async ({ row }) => {
    const placeOf = (id: string) => [
      row(id).getAttribute("aria-posinset"),
      row(id).getAttribute("aria-setsize"),
    ];
    expect(placeOf(Q1)).toEqual(["1", "4"]);
    expect(placeOf(Q2)).toEqual(["2", "4"]);
    expect(placeOf(POST)).toEqual(["3", "4"]);
    expect(placeOf(REPLY2)).toEqual(["1", "2"]);
    expect(placeOf(R3)).toEqual(["2", "2"]);
    expect(placeOf(R1)).toEqual(["2", "3"]);
    expect(placeOf(C2)).toEqual(["1", "1"]);
  });
});

function atWidth(width: number): () => void {
  const testWindow = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width });
  return () => testWindow.happyDOM.setViewport({ width: was });
}

const ANSWER_ROW = `ask/${IDS.q1}/answer`;

const wordsOf = (row: HTMLElement): HTMLElement => {
  const words = row.querySelector<HTMLElement>("[data-tree-words]");
  if (words === null) throw new Error("the row draws no words");
  return words;
};

test("with a mouse, a second press on the words of the reader's own selected row puts the caret at their end; the first press only selects, and a second press on another author's proposal, or one that ends a selection of words, only selects", async () => {
  const back = atWidth(1440);
  try {
    await withTree(server(), async ({ row, user }) => {
      const field = (id: string) =>
        within(row(id)).queryByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.editLabel });
      const postText = samplePage().nodes.find((node) => node.id === IDS.post)?.text ?? "";
      await user.click(wordsOf(row(POST)));
      expect(row(POST).getAttribute("aria-selected")).toBe("true");
      expect(field(POST), "the first press only selects").toBeNull();

      const words = within(wordsOf(row(POST))).getByText(postText);
      await user.pointer([
        { keys: "[MouseLeft>]", offset: 0, target: words },
        { offset: postText.length },
        { keys: "[/MouseLeft]" },
      ]);
      expect(window.getSelection()?.toString()).toBe(postText);
      window.getSelection()?.removeAllRanges();
      expect(field(POST), "a press that ends a selection of words").toBeNull();

      await user.click(wordsOf(row(POST)));
      const box = await waitFor(() => {
        const found = field(POST);
        if (found === null) throw new Error("the second press opened no field");
        return found;
      });
      expect(document.activeElement).toBe(box);
      expect(box.value).toBe(postText);
      expect(box.selectionStart).toBe(postText.length);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(field(POST)).toBeNull());
      await user.click(row(POST));
      expect(field(POST), "a second press beside the words only selects").toBeNull();

      await user.click(wordsOf(row(R1)));
      await user.click(wordsOf(row(R1)));
      expect(row(R1).getAttribute("aria-selected")).toBe("true");
      expect(field(R1), "another author's proposal opens with Edit only").toBeNull();
      expect(document.querySelector("[data-tree-line]")).toBeNull();
    });
  } finally {
    back();
  }
});

test("the reader's own answer opens the Inbox's change form in its row with a second press, e or Edit in its menu; Escape leaves the answer as it was, and Save sends the change", async () => {
  const back = atWidth(1440);
  const given = server();
  given.asks = sampleAsks(given.page.nodes);
  const earlier = given.page.nodes.find((node) => node.id === IDS.q1)?.answer;
  const answers: unknown[][] = [];
  const answer = spyOn(api, "answerAsk").mockImplementation((async (...call: unknown[]) => {
    answers.push(call);
    const input = call[1] as { selected: string[]; text?: string };
    given.asks = (given.asks ?? []).map((ask) =>
      ask.id === IDS.q1 && ask.answer !== null
        ? { ...ask, answer: { ...ask.answer, selected: input.selected, text: input.text ?? null } }
        : ask
    );
    return given.asks.find((ask) => ask.id === IDS.q1);
  }) as never);
  try {
    await withTree(given, async ({ row, user }) => {
      const form = () => row(ANSWER_ROW).querySelector<HTMLElement>("[data-tree-answering]");
      const opened = () =>
        waitFor(() => {
          const found = form();
          if (found === null) throw new Error("the answer row opened no change form");
          return within(found);
        });
      const chosen = () => row(ANSWER_ROW).querySelector("[data-tree-answer-line]")?.textContent;
      await waitFor(() => expect(chosen()).toContain("Under the answer"));

      await user.click(wordsOf(row(ANSWER_ROW)));
      expect(form(), "the first press only selects").toBeNull();
      await user.click(wordsOf(row(ANSWER_ROW)));
      const change = await opened();
      expect(
        change.getByRole<HTMLInputElement>("radio", { name: "Under the answer" }).checked
      ).toBe(true);
      const words = change.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" });
      expect(words.value).toBe(earlier?.text ?? "");
      act(() => words.focus());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(form()).toBeNull());
      expect(chosen()).toContain("Under the answer");
      expect(answers).toHaveLength(0);

      await user.click(button(row(ANSWER_ROW), TREE_WORDS.menu.label));
      const menu = await screen.findByRole("menu");
      await user.click(within(menu).getByRole("menuitem", { name: /^Edit/ }));
      const fromMenu = (await opened()).getByRole("textbox", { name: "Your answer" });
      act(() => fromMenu.focus());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(form()).toBeNull());

      await pick(user, row(ANSWER_ROW));
      await user.keyboard("e");
      const again = await opened();
      await user.click(again.getByRole("radio", { name: "In a list of its own" }));
      await user.click(again.getByRole("button", { name: "Save answer" }));
      await waitFor(() => expect(answers).toHaveLength(1));
      expect(answers[0]?.[0]).toBe(IDS.q1);
      expect(answers[0]?.[1]).toMatchObject({ selected: ["In a list of its own"] });
      await waitFor(() => expect(form()).toBeNull());
      await waitFor(() => expect(chosen()).toContain("In a list of its own"));
    });
  } finally {
    answer.mockRestore();
    back();
  }
});

test("a refused change of the reader's own answer keeps the form open with what they picked and wrote, and says why", async () => {
  const back = atWidth(1440);
  const given = server();
  given.asks = sampleAsks(given.page.nodes);
  const answer = spyOn(api, "answerAsk").mockImplementation((async () => {
    throw new ApiError(409, { code: "ASK_CLOSED", error: "the question was closed meanwhile" });
  }) as never);
  try {
    await withTree(given, async ({ row, user }) => {
      await pick(user, row(ANSWER_ROW));
      await user.keyboard("e");
      const form = await waitFor(() => {
        const found = row(ANSWER_ROW).querySelector<HTMLElement>("[data-tree-answering]");
        if (found === null) throw new Error("the answer row opened no change form");
        return within(found);
      });
      await user.click(form.getByRole("radio", { name: "In a list of its own" }));
      const words = form.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" });
      await user.clear(words);
      await user.type(words, "A list keeps them apart.");
      await user.click(form.getByRole("button", { name: "Save answer" }));
      await waitFor(() => expect(row(ANSWER_ROW).textContent).toContain("was not saved"));
      const kept = within(
        row(ANSWER_ROW).querySelector<HTMLElement>("[data-tree-answering]") ?? row(ANSWER_ROW)
      );
      expect(
        kept.getByRole<HTMLInputElement>("radio", { name: "In a list of its own" }).checked
      ).toBe(true);
      expect(kept.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" }).value).toBe(
        "A list keeps them apart."
      );
    });
  } finally {
    answer.mockRestore();
    back();
  }
});

test("an answer the reader did not give offers no change: no Edit in its menu, and e and a second press open nothing", async () => {
  const back = atWidth(1440);
  const page = samplePage();
  const given = server({
    ...page,
    nodes: page.nodes.map((node) =>
      node.id === IDS.q1 && node.answer !== undefined
        ? { ...node, answer: { ...node.answer, by: { id: "bob", kind: "user" as const } } }
        : node
    ),
  });
  try {
    await withTree(given, async ({ row, user }) => {
      await user.click(wordsOf(row(ANSWER_ROW)));
      await user.click(wordsOf(row(ANSWER_ROW)));
      await user.keyboard("e");
      expect(row(ANSWER_ROW).querySelector("[data-tree-answering]")).toBeNull();
      await user.click(button(row(ANSWER_ROW), TREE_WORDS.menu.label));
      const menu = await screen.findByRole("menu");
      expect(within(menu).queryByRole("menuitem", { name: /^Edit/ })).toBeNull();
    });
  } finally {
    back();
  }
});

test("the reason a question was closed draws an address as every other text in the tree does", async () => {
  const page = samplePage();
  const given = server({
    ...page,
    nodes: page.nodes.map((node) =>
      node.id === IDS.q2
        ? {
            ...node,
            resolution: {
              at: "2026-12-22T10:00:00Z",
              by: READER,
              kind: "retracted" as const,
              reason: `Replaced by a clearer question under dispatch://requirement/${IDS.r1}`,
            },
          }
        : node
    ),
  });
  await withTree(given, async ({ row, user }) => {
    const q2 = row(`ask/${IDS.q2}`);
    await pick(user, q2);
    await waitFor(() => {
      const reason = q2.querySelector("[data-tree-reason]");
      expect(reason?.textContent).toContain("Each requirement stands under");
      expect(reason?.textContent).not.toContain("dispatch://");
      expect(
        reason?.querySelector(`[data-dispatch-ref="dispatch://requirement/${IDS.r1}"]`)
      ).not.toBeNull();
    });
  });
});

const ROW_HEIGHT = 100;
const LIST_TOP = 200;

function rectOf(top: number, height: number): DOMRect {
  return {
    bottom: top + height,
    height,
    left: 0,
    right: 800,
    toJSON: () => ({}),
    top,
    width: 800,
    x: 0,
    y: top,
  };
}

function laidOutTree() {
  const observers: { callback: ResizeObserverCallback; targets: Set<Element> }[] = [];
  const original = {
    observer: globalThis.ResizeObserver,
    rect: Element.prototype.getBoundingClientRect,
    rects: Element.prototype.getClientRects,
  };
  globalThis.ResizeObserver = class {
    readonly targets = new Set<Element>();
    constructor(readonly callback: ResizeObserverCallback) {
      observers.push(this);
    }
    observe(element: Element) {
      this.targets.add(element);
    }
    unobserve(element: Element) {
      this.targets.delete(element);
    }
    disconnect() {
      this.targets.clear();
    }
  } as unknown as typeof ResizeObserver;
  let scroll = 0;
  let grown = 0;
  const page = document.documentElement;
  const list = () => document.querySelector<HTMLElement>("[role=tree]");
  const rows = () => [...(list()?.children ?? [])];
  const sized = (element: Element): DOMRect | undefined => {
    if (element === list()) {
      return rectOf(LIST_TOP - scroll, rows().length * ROW_HEIGHT + grown);
    }
    const at = rows().indexOf(element);
    if (at < 0) return undefined;
    return rectOf(
      LIST_TOP + at * ROW_HEIGHT + (at > 0 ? grown : 0) - scroll,
      ROW_HEIGHT + (at === 0 ? grown : 0)
    );
  };
  Element.prototype.getBoundingClientRect = function (this: Element) {
    return sized(this) ?? original.rect.call(this);
  };
  Element.prototype.getClientRects = function (this: Element) {
    const box = sized(this);
    return box === undefined ? original.rects.call(this) : ([box] as unknown as DOMRectList);
  };
  Object.defineProperties(page, {
    clientHeight: { configurable: true, get: () => window.innerHeight },
    scrollHeight: { configurable: true, get: () => 100_000 },
    scrollTop: {
      configurable: true,
      get: () => scroll,
      set: (value: number) => {
        scroll = value;
      },
    },
  });
  const spared = Object.getOwnPropertyDescriptor(document, "scrollingElement");
  Object.defineProperty(document, "scrollingElement", { configurable: true, get: () => page });
  return {
    grow: (by: number) => {
      grown += by;
    },
    listResized: () => {
      const drawn = list();
      for (const observer of observers) {
        if (drawn !== null && observer.targets.has(drawn)) {
          act(() => observer.callback([], observer as unknown as ResizeObserver));
        }
      }
    },
    restore: () => {
      globalThis.ResizeObserver = original.observer;
      Element.prototype.getBoundingClientRect = original.rect;
      Element.prototype.getClientRects = original.rects;
      for (const name of ["clientHeight", "scrollHeight", "scrollTop"]) {
        Reflect.deleteProperty(page, name);
      }
      if (spared === undefined) Reflect.deleteProperty(document, "scrollingElement");
      else Object.defineProperty(document, "scrollingElement", spared);
    },
    rowTop: (at: number) => rows()[at]?.getBoundingClientRect().top,
    scrollTo: (top: number) => {
      scroll = top;
      act(() => {
        document.dispatchEvent(new Event("scroll"));
      });
    },
    scrolled: () => scroll,
  };
}

const HELD_POSTS = Array.from({ length: 12 }, (_unused, at) =>
  treeNode({
    id: `c-held-${at}`,
    kind: "comment",
    made_at: `2026-12-20T10:${String(at).padStart(2, "0")}:00Z`,
    rank: `a${String(at).padStart(2, "0")}`,
    text: `A post of the tree, the ${at + 1} of them.`,
  })
);

async function grownAbove(
  between: (tree: { readonly client: QueryClient }) => Promise<void>
): Promise<{ readonly before: number | undefined; readonly after: number | undefined }> {
  const layout = laidOutTree();
  try {
    let before: number | undefined;
    let after: number | undefined;
    await withTree(server(conversationPage(HELD_POSTS)), async ({ client }) => {
      layout.listResized();
      layout.scrollTo(LIST_TOP + 2 * ROW_HEIGHT);
      before = layout.rowTop(2);
      layout.grow(24);
      await between({ client });
      layout.listResized();
      after = layout.rowTop(2);
      expect(layout.scrolled()).toBe(LIST_TOP + 2 * ROW_HEIGHT + 24);
    });
    return { after, before };
  } finally {
    layout.restore();
  }
}

test("a row above that grows outside the tree's commits moves no row in the window when the tree draws again before its ResizeObserver", async () => {
  const { after, before } = await grownAbove(async ({ client }) => {
    await act(async () => {
      client.setQueryData(["whoami"], { event_head: "1", kind: "user", login: "alice" });
      await new Promise((done) => setTimeout(done, 20));
    });
  });
  expect(before).toBe(0);
  expect(after).toBe(before);
});

test("a row above that grows outside the tree's commits moves no row in the window when the Contents pane scrolls before the tree's ResizeObserver", async () => {
  const { after, before } = await grownAbove(async () => {
    const pane = document.querySelector("[data-tree-map-pane]");
    if (pane === null) throw new Error("the tree draws no Contents pane");
    act(() => {
      pane.dispatchEvent(new Event("scroll"));
    });
  });
  expect(before).toBe(0);
  expect(after).toBe(before);
});

type Hand = ReturnType<typeof userEvent.setup>;

const reopenInMenu = async (user: Hand, row: HTMLElement) => {
  await user.click(button(row, TREE_WORDS.menu.label));
  await waitFor(() => expect(menuActs()).toContain("reopen"));
  await user.click(screen.getByRole("menuitem", { name: /^Reopen/ }));
};

test.each([
  {
    id: R1,
    name: "a",
    page: samplePage,
    press: (user: Hand) => user.keyboard("a"),
    sends: { node: R1_ADDRESS, op: "settle" },
  },
  {
    first: (user: Hand) => user.keyboard("a"),
    id: R1,
    name: "r",
    page: samplePage,
    press: (user: Hand) => user.keyboard("r"),
    sends: { node: R1_ADDRESS, op: "settle" },
  },
  {
    id: R2,
    name: "Reopen in the menu",
    page: samplePage,
    press: reopenInMenu,
    sends: { node: R2_ADDRESS, op: "unsettle" },
  },
  {
    id: `requirement/${HELD_RULE}`,
    name: "Shift+Tab",
    page: nodesUnderAnAnsweredQuestion,
    press: (user: Hand) => user.keyboard("{Shift>}{Tab}{/Shift}"),
    sends: { node: `dispatch://requirement/${HELD_RULE}`, op: "move" },
  },
  {
    id: POST,
    name: "Tab",
    page: samplePage,
    press: (user: Hand) => user.keyboard("{Tab}"),
    sends: { node: `dispatch://${KEY}/comment/${IDS.post}`, op: "move" },
  },
])(
  "$name pressed while a write of its row is out sends nothing more, and the focus stays on the row",
  async ({ first, id, page, press, sends }) => {
    const given = server(page());
    const held = Promise.withResolvers<void>();
    given.held = held.promise;
    await withTree(given, async ({ client, row, user }) => {
      act(() => row(id).focus());
      await waitFor(() => expect(row(id).getAttribute("aria-selected")).toBe("true"));
      await (first ?? press)(user, row(id));
      await waitFor(() => expect(given.sent).toHaveLength(1));
      expect(given.sent[0]?.[0]).toMatchObject(sends);
      await press(user, row(id));
      expect(given.sent).toHaveLength(1);
      expect(document.activeElement).toBe(row(id));
      await act(async () => held.resolve());
      await waitFor(() => expect(client.isMutating() + client.isFetching()).toBe(0));
      expect(given.sent).toHaveLength(1);
      expect(document.activeElement).toBe(row(id));
      expect(noteOf(row(id))).toBe("");
    });
  }
);

test("a says Accepting… on Accept alone while its write is out, holds Edit and Reject beside it, keeps the focus on the row when one of them is pressed by mouse, and gives all three back when Dispatch refuses it", async () => {
  const given = server();
  const held = Promise.withResolvers<void>();
  given.held = held.promise;
  given.refuse = () => new ApiError(409, { code: "NODE_CHANGED", error: "it changed" });
  await withTree(given, async ({ row, user }) => {
    const { accept, edit, reject } = TREE_WORDS.acts;
    act(() => row(R1).focus());
    await waitFor(() => expect(row(R1).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("a");
    const accepting = await within(row(R1)).findByRole("button", { name: TREE_WORDS.accepting });
    for (const each of [accepting, button(row(R1), edit), button(row(R1), reject)]) {
      expect(each).toHaveAttribute("aria-disabled", "true");
      expect(each.getAttribute("aria-busy")).toBe(each === accepting ? "true" : null);
      await user.click(each);
      expect(document.activeElement).toBe(row(R1));
    }
    expect(within(row(R1)).queryByRole("textbox")).toBeNull();
    expect(given.sent).toHaveLength(1);
    await act(async () => held.resolve());
    await waitFor(() => expect(button(row(R1), accept)).toBe(accepting));
    for (const name of [accept, edit, reject]) {
      expect(button(row(R1), name)).not.toHaveAttribute("aria-disabled");
      expect(button(row(R1), name)).not.toHaveAttribute("aria-busy");
    }
  });
});

test("Conversation opens on the first open question that waits on the reader in the tree's order, ringed; with none waiting, on the tree's first row, with the ring on the newest act", async () => {
  await withTree(server(), async ({ row }) => {
    await waitFor(() => expect(document.activeElement).toBe(row(Q2)));
    expect(row(Q2).getAttribute("aria-selected")).toBe("true");
    expect(document.querySelector("[data-tree-here]")).toBe(row(Q2));
  });
  const page = samplePage();
  const none = server({
    ...page,
    nodes: page.nodes.map((node) => (node.id === IDS.q2 ? answered(node) : node)),
  });
  await withTree(none, async ({ row }) => {
    const first = drawnRows()[0] ?? "";
    await waitFor(() => expect(document.activeElement).toBe(row(first)));
    expect(
      document.querySelector("[data-tree-here]")?.getAttribute("data-tree-row"),
      "the ring is not on the newest act, the reader's constraint"
    ).toEndWith(IDS.constraint);
  });
});

function controlBesideTheTree(): HTMLElement {
  const link = document.body.appendChild(document.createElement("a"));
  link.href = "#the-parent";
  link.textContent = "The parent";
  return link;
}

test("the first focus leaves the focus on the body when a control the reader moved to while the tree waited is taken away", async () => {
  const given = server();
  const read = Promise.withResolvers<void>();
  given.readAfter = read.promise;
  await withTree(
    given,
    async () => {
      const link = controlBesideTheTree();
      act(() => link.focus());
      expect(document.activeElement).toBe(link);
      act(() => link.remove());
      await act(async () => read.resolve());
      await waitFor(() => expect(document.querySelector("[role=tree]")).not.toBeNull());
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(document.activeElement, "the first focus took the focus from the body").toBe(
        document.body
      );
    },
    { waitForTree: false }
  );
});

test("a first focus held past its frame leaves the focus on the body when the reader moved to a control that is then taken away", async () => {
  const given = server();
  const read = Promise.withResolvers<void>();
  given.readAfter = read.promise;
  await withTree(
    given,
    async () => {
      const release = holdFrames();
      try {
        await act(async () => read.resolve());
        await waitFor(() => expect(document.querySelector("[role=tree]")).not.toBeNull());
        await act(() => Bun.sleep(20));
        const link = controlBesideTheTree();
        act(() => link.focus());
        act(() => link.remove());
      } finally {
        await release();
      }
      await afterFrameAndTasks();
      expect(document.activeElement, "the held first focus took the focus from the body").toBe(
        document.body
      );
    },
    { waitForTree: false }
  );
});

test("Conversation shown again with every row below the window leaves the focus on the control the reader has", async () => {
  await withTree(server(), async ({ show }) => {
    await waitFor(() => expect(document.activeElement?.getAttribute("role")).toBe("treeitem"));
    act(() => show(false));
    const link = controlBesideTheTree();
    act(() => link.focus());
    const rows = [...document.querySelectorAll("[role=tree] [data-tree-row]")];
    expect(rows.length).toBeGreaterThan(0);
    const places = rows.map((each) =>
      spyOn(each, "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, window.innerHeight + 20, 800, 40)
      )
    );
    try {
      act(() => show(true));
      await afterFrameAndTasks();
      expect(document.activeElement, "a row out of the window took the focus").toBe(link);
    } finally {
      for (const place of places) place.mockRestore();
      link.remove();
    }
  });
});

test("guard: a save that is out holds no key of its row, and words left while Accept is out are sent", async () => {
  const given = server();
  const saving = Promise.withResolvers<void>();
  const accepting = Promise.withResolvers<void>();
  given.held = saving.promise;
  await withTree(given, async ({ row, user }) => {
    const write = async (words: string) => {
      await user.keyboard("e");
      const field = await within(row(R1)).findByRole("textbox", { name: TREE_WORDS.editLabel });
      await user.type(field, words);
      await user.keyboard("{Escape}");
    };
    act(() => row(R1).focus());
    await waitFor(() => expect(row(R1).getAttribute("aria-selected")).toBe("true"));
    await write(" Always.");
    await waitFor(() => expect(given.sent).toHaveLength(1));
    given.held = accepting.promise;
    await user.keyboard("a");
    await waitFor(() => expect(given.sent).toHaveLength(2));
    await write(" Twice.");
    expect(given.sent).toHaveLength(2);
    await act(async () => saving.resolve());
    await waitFor(() => expect(given.sent).toHaveLength(3));
    expect(given.sent.map(([op]) => op?.op)).toEqual(["text", "settle", "text"]);
    const saved = given.sent[2]?.[0];
    expect(saved?.op === "text" ? saved.text : "").toEndWith(" Twice.");
    await act(async () => accepting.resolve());
  });
});

test("Conversation shown again puts the focus on the row the reader had, where it stands, or on the first row in the window when that row is out of it", async () => {
  await withTree(server(), async ({ row, show, user }) => {
    await waitFor(() => expect(document.activeElement?.getAttribute("role")).toBe("treeitem"));
    await pick(user, row(R3));
    act(() => show(false));
    act(() => row(R3).blur());
    expect(document.activeElement).toBe(document.body);
    const scrolls = spyOn(Element.prototype, "scrollIntoView");
    try {
      act(() => show(true));
      await waitFor(() => expect(document.activeElement).toBe(row(R3)));
      act(() => show(false));
      act(() => row(R3).blur());
      const above = spyOn(row(R3), "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, -400, 800, 40)
      );
      act(() => show(true));
      above.mockRestore();
      const first = drawnRows()[0] ?? "";
      await waitFor(() => expect(document.activeElement).toBe(row(first)));
      expect(row(first).getAttribute("aria-selected")).toBe("true");
      act(() => row(R3).focus());
      act(() => show(false));
      const kept = spyOn(row(R3), "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, -400, 800, 40)
      );
      act(() => show(true));
      kept.mockRestore();
      await waitFor(() => expect(document.activeElement).toBe(row(first)));
      expect(scrolls, "the tree scrolled when it was shown again").not.toHaveBeenCalled();
    } finally {
      scrolls.mockRestore();
    }
  });
});

const decidedUnder = (row: HTMLElement): readonly string[] =>
  [...row.querySelectorAll("[data-tree-decided]")].map(
    (each) => each.getAttribute("data-tree-decided") ?? ""
  );

function informedBy(
  nodes: ConversationNode[],
  named: Record<string, string[]>
): ConversationNode[] {
  return nodes.map((node) =>
    named[node.id] === undefined
      ? node
      : ({ ...node, informed_by: named[node.id] } as ConversationNode)
  );
}

test("under a statement one quiet line names each decision it does not stand under, from the first paint, and a press on it opens that row", async () => {
  const given = server(
    conversationPage(
      informedBy(sampleNodes(), {
        [IDS.r1]: [`dispatch://${KEY}/ask/${IDS.q1}`, `dispatch://${KEY}/comment/${IDS.post}`],
        [IDS.r3]: [`dispatch://${KEY}/ask/${IDS.q1}`],
      })
    )
  );
  await withTree(given, async ({ row, user }) => {
    expect(decidedUnder(row(R1)), "the answer R1 stands under gets no line").toEqual([POST]);
    expect(decidedUnder(row(R3)), "the post R3 stands under gets no line").toEqual([ANSWER_ROW]);
    expect(row(R2).querySelector("[data-tree-decided-by]")).toBeNull();
    expect(row(R1).querySelector(`[data-tree-decided="${POST}"]`)?.textContent).toBe(
      "The map on the left helps me find what waits for me."
    );
    const line = row(R3).querySelector<HTMLElement>(`[data-tree-decided="${ANSWER_ROW}"]`);
    if (line === null) throw new Error("R3 draws no line for the answer that informed it");
    expect(line.textContent).toBe(
      "Where should a requirement stand in the tree: under the answer that caused it, or in a list of its own?"
    );
    await user.click(line);
    await waitFor(() => expect(row(ANSWER_ROW).getAttribute("aria-selected")).toBe("true"));
    expect(document.activeElement).toBe(row(ANSWER_ROW));
    expect(given.sent).toEqual([]);
  });
});

test("f reaches a link in the description of an option of an answered question, whose options are only read", async () => {
  const given = server();
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q1
      ? {
          ...ask,
          options: [
            { description: "As [the rule](https://example.com/rule) says.", label: "In the tree" },
          ],
        }
      : ask
  );
  await withTree(given, async ({ row, user }) => {
    const question = row(`ask/${IDS.q1}`);
    const link = await linkIn(question, `a[href="https://example.com/rule"]`);
    expect(
      within(question)
        .queryAllByRole("radio")
        .filter((radio) => radio.tagName === "INPUT")
    ).toEqual([]);
    await pick(user, question);
    await user.keyboard("f");
    expect(document.activeElement).toBe(link);
  });
});

test("f comes back from a link in an option of a question the reader can answer, and the tree's keys still act from that link", async () => {
  const given = server(
    conversationPage(
      sampleNodes().map((node) =>
        node.id === IDS.q2
          ? {
              ...node,
              text: "See [the body guide](https://example.com/body).",
              text_tree: undefined,
            }
          : node
      )
    )
  );
  given.asks = sampleAsks(given.page.nodes).map((ask) =>
    ask.id === IDS.q2
      ? {
          ...ask,
          options: [
            {
              description:
                "See [the option guide](https://example.com/option) and [its source](https://example.com/source).",
              label: "Narrow",
            },
          ],
        }
      : ask
  );
  await withTree(given, async ({ row, user }) => {
    const question = row(`ask/${IDS.q2}`);
    await pick(user, question);
    const body = await linkIn(question, `a[href="https://example.com/body"]`);
    const option = await linkIn(
      question,
      `[data-tree-answering] a[href="https://example.com/option"]`
    );
    await user.keyboard("f");
    expect(document.activeElement).toBe(body);
    await user.keyboard("f");
    expect(document.activeElement).toBe(option);
    const source = await linkIn(
      question,
      `[data-tree-answering] a[href="https://example.com/source"]`
    );
    await user.keyboard("{Tab}");
    expect(document.activeElement, "Tab goes on in the answer's form").toBe(source);
    await user.keyboard("{Shift>}{Tab}{/Shift}");
    expect(document.activeElement, "Shift+Tab goes back in the answer's form").toBe(option);
    expect(given.sent, "Tab in the answer's form moved the question").toEqual([]);
    await user.keyboard("ff");
    expect(document.activeElement, "after the option's last link f comes back").toBe(body);
    await user.keyboard("f");
    await user.keyboard("j");
    await waitFor(() => expect(question.getAttribute("aria-selected")).toBe("false"));
  });
});

test("f moves the focus through the links of the focused row, its decision lines among them, and Enter on a line opens that row", async () => {
  const page = citingTheFirstRule();
  const given = server({
    ...page,
    nodes: informedBy([...page.nodes], { [IDS.r3]: [`dispatch://${KEY}/ask/${IDS.q1}`] }),
  });
  await withTree(given, async ({ row, user }) => {
    await pick(user, row(R3));
    const cited = await linkIn(row(R3), CITED);
    const line = await linkIn(row(R3), `[data-tree-decided="${ANSWER_ROW}"]`);
    await user.keyboard("f");
    expect(document.activeElement).toBe(cited);
    await user.keyboard("f");
    expect(document.activeElement).toBe(line);
    await user.keyboard("f");
    expect(document.activeElement, "after the last link f comes back to the first").toBe(cited);
    await user.keyboard("f");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(row(ANSWER_ROW).getAttribute("aria-selected")).toBe("true"));
    expect(document.activeElement).toBe(row(ANSWER_ROW));
    expect(given.sent).toEqual([]);
  });
});
