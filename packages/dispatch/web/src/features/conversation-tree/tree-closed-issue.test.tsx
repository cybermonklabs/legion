import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { browserLocks, onBrowserLocks } from "../../__tests__/browser-locks";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import { conversationPage, KEY, READ_MARK_ANSWERS, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { keepLines, type Line, type LineKind, readLines } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const READER = "alice";
const WORDS = "Which photo comes first?";
const WAITS = TREE_WORDS.notes.waitsForReopening;

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const keptLine = (kind: LineKind, more: Partial<Line> = {}): Line => ({
  after: null,
  key: `line:${kind}`,
  kind,
  parent: null,
  text: WORDS,
  ...more,
});

interface Sent {
  readonly key: string;
  readonly path: string;
}

async function withIssue(
  kept: readonly Line[],
  body: (page: {
    readonly setClosed: (isClosed: boolean) => Promise<void>;
    readonly leaveAndOpen: (isClosed: boolean) => Promise<void>;
    readonly line: (key: string) => HTMLElement | null;
    readonly sent: readonly Sent[];
  }) => Promise<void>,
  isClosedAtFirst = true,
  nodes: readonly ConversationNode[] = []
): Promise<void> {
  keepLines(READER, KEY, kept);
  const sent: Sent[] = [];
  let isClosedNow = isClosedAtFirst;
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    http.get("/api/v1/issues/:key/collaborators", () => Response.json([]))
  );
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage(nodes);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (
    { path }: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    sent.push({ key, path: path.split("/").at(-1) ?? "" });
    if (isClosedNow && path.endsWith("/asks")) {
      throw new ApiError(409, { code: "ISSUE_CLOSED", error: `${KEY} is closed` });
    }
    return { id: `new-${sent.length}` };
  }) as never);
  const open = () => {
    const client = new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 0 } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER });
    const drawn = () => (
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={isClosedNow} issueKey={KEY} />
        </KeymapProvider>
      </QueryClientProvider>
    );
    return { drawn, view: render(drawn()) };
  };
  let page = open();
  const settled = async () => {
    await waitFor(() => expect(document.querySelector("[role=tree]")).not.toBeNull());
    await act(() => Bun.sleep(5));
  };
  try {
    await settled();
    await body({
      leaveAndOpen: async (isClosed) => {
        page.view.unmount();
        resetTreeLineStores();
        isClosedNow = isClosed;
        page = open();
        await settled();
      },
      line: (key) => document.querySelector<HTMLElement>(`[data-tree-row="${key}"]`),
      sent,
      setClosed: async (isClosed) => {
        isClosedNow = isClosed;
        page.view.rerender(page.drawn());
        await settled();
      },
    });
  } finally {
    page.view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
}

const noteOf = (line: HTMLElement | null) =>
  line?.querySelector("[data-tree-unsaved]")?.textContent;
const fieldOf = (line: HTMLElement | null) => line?.querySelector("textarea") ?? null;

test("a post that waits in this browser when its issue is closed is saved once", async () => {
  await withIssue([keptLine("post")], async ({ sent, setClosed }) => {
    await waitFor(() => expect(sent.map(({ path }) => path)).toEqual(["comments"]));
    await setClosed(true);
    expect(sent).toHaveLength(1);
    expect(readLines(READER, KEY).filter((line) => line.stored === undefined)).toEqual([]);
  });
});

test("a question of a closed issue stays as words with a quiet note, and is sent once when the issue is reopened", async () => {
  await withIssue([keptLine("question")], async ({ line, sent, setClosed }) => {
    const shown = () => line("line:question");
    await waitFor(() => expect(noteOf(shown())).toBe(WAITS));
    expect(shown()?.textContent).toContain(WORDS);
    expect(fieldOf(shown())).toBeNull();
    expect(shown()?.querySelector(".text-page-failed")).toBeNull();
    const before = sent.length;
    await setClosed(true);
    expect(sent, "a closed issue is asked once").toHaveLength(before);

    await setClosed(false);
    await waitFor(() => expect(sent).toHaveLength(before + 1));
    await setClosed(false);
    expect(sent, "the question is sent once").toHaveLength(before + 1);
    expect(sent.at(-1)?.key, "under a new key").not.toBe(sent[0]?.key);
    expect(readLines(READER, KEY).filter((each) => each.stored === undefined)).toEqual([]);
  });
});

test("a question refused by a closed issue is sent when the page is opened after the issue is reopened", async () => {
  await withIssue([keptLine("question")], async ({ leaveAndOpen, line, sent }) => {
    await waitFor(() => expect(noteOf(line("line:question"))).toBe(WAITS));
    await leaveAndOpen(true);
    expect(line("line:question")?.textContent).toContain(WORDS);
    expect(noteOf(line("line:question"))).toBe(WAITS);
    const before = sent.length;
    await leaveAndOpen(false);
    await waitFor(() => expect(sent).toHaveLength(before + 1));
  });
});

test("a line that stands after a question of a closed issue waits with it and is sent after it", async () => {
  const after = keptLine("post", { after: "line:question", text: "The photo of the log." });
  await withIssue([keptLine("question"), after], async ({ line, sent, setClosed }) => {
    await waitFor(() => expect(noteOf(line("line:post"))).toBe(WAITS));
    expect(noteOf(line("line:question"))).toBe(WAITS);
    const before = sent.length;
    await setClosed(false);
    await waitFor(() =>
      expect(sent.slice(before).map(({ path }) => path)).toEqual(["asks", "comments"])
    );
  });
});

test("an edit of a question that a closed issue refused is sent again when the issue is reopened", async () => {
  const stored = { id: "a-1", kind: "ask", revision: "1" } as const;
  const edit = keptLine("question", {
    failed: TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.issueClosed),
    key: "line:row:ask/a-1",
    refused: [{ text: WORDS }],
    savedText: "Which photo?",
    stored,
  });
  await withIssue([edit], async ({ sent, setClosed }) => {
    expect(sent).toEqual([]);
    await setClosed(false);
    await waitFor(() => expect(sent).toHaveLength(1));
  });
});

const ROW = "ask/a-1";
const QUESTION = treeNode({
  author: [{ id: READER, kind: "user" }],
  id: "a-1",
  kind: "ask",
  text: "Which photo?",
  words_revision: "3",
});

for (const [what, drawnAt, nodes] of [
  ["a row of the outline", ROW, [QUESTION]],
  ["a line whose row no read has shown yet", `line:row:${ROW}`, []],
] as const) {
  test(`an edit of ${what} that may have been saved goes out at one press, which a closed issue does not offer`, async () => {
    const edit = keptLine("question", {
      failed: TREE_WORDS.notes.textChanged,
      key: `line:row:${ROW}`,
      refused: [{ text: WORDS }],
      savedText: "Which photo?",
      stored: { id: "a-1", kind: "ask", revision: "3" },
      unsure: true,
    });
    await withIssue(
      [edit],
      async ({ line, sent, setClosed }) => {
        const press = () =>
          within(line(drawnAt) ?? document.body).queryByRole("button", {
            name: TREE_WORDS.saveAnyway,
          });
        expect(line(drawnAt)?.textContent).toContain(TREE_WORDS.notes.changeMaybeSaved);
        expect(press(), "the press on a closed issue").toBeNull();
        await setClosed(false);
        expect(sent, "what went out before the press").toEqual([]);
        await userEvent.click(press() ?? document.body);
        await waitFor(() => expect(sent.map(({ path }) => path)).toEqual(["a-1"]));
        expect(press(), "the press once the words went out").toBeNull();
      },
      true,
      nodes
    );
  });
}

test("the line a person types in when its issue is closed stays open until they leave it", async () => {
  await withIssue(
    [keptLine("post", { text: "" })],
    async ({ line, sent, setClosed }) => {
      const field = fieldOf(line("line:post"));
      if (field === null) throw new Error("the line has no field");
      const user = userEvent.setup();
      await user.type(field, "The log keeps");
      await setClosed(true);
      expect(fieldOf(line("line:post"))?.value).toBe("The log keeps");
      expect(noteOf(line("line:post"))).toBeUndefined();
      expect(sent).toEqual([]);
      await user.type(field, " its order.");
      await user.click(document.body);
      await waitFor(() => expect(sent.map(({ path }) => path)).toEqual(["comments"]));
    },
    false
  );
});

test("a waiting post that a person types in again before this tab may send keeps its field, and is sent once when they leave it", async () => {
  const { locks } = browserLocks();
  const otherTab = Promise.withResolvers<void>();
  void locks.request(`dispatch.tree-lines:${KEY}`, () => otherTab.promise);
  await onBrowserLocks(
    () =>
      withIssue([keptLine("post")], async ({ line, sent }) => {
        const shown = () => fieldOf(line("line:post"));
        const field = shown();
        if (field === null) throw new Error("the line has no field");
        const user = userEvent.setup();
        await user.type(field, " And which last?");
        await act(async () => otherTab.resolve());
        await act(() => Bun.sleep(50));
        expect(shown()).toBe(field);
        expect(document.activeElement).toBe(field);
        expect(shown()?.value).toBe(`${WORDS} And which last?`);
        expect(sent).toEqual([]);
        await user.click(document.body);
        await waitFor(() => expect(sent.map(({ path }) => path)).toEqual(["comments"]));
      }),
    locks
  );
});
