import { afterEach, beforeAll, expect, mock, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";

import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { type TreeReply, useTreeReply } from "../issue-page/tree-reply-reach";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import {
  conversationPage,
  KEY,
  READ_MARK_ANSWERS,
  READER,
  sampleAsks,
  treeNode,
} from "./tree-fixtures";
import { forgetTreeLineStores } from "./tree-line-store";
import { TreeReplyProvider } from "./tree-reply";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  forgetTreeLineStores();
});

const STATUS = "0b7e4c1a-3d52-4f86-9a10-5c2e8d7f4b61";
const FOLLOW = "2d9a6e3b-7c14-4a58-b0f2-8e1c5a9d3f70";
const PERSON = "4f1c8b2e-6a39-4d75-8c0e-1b7d3e9a5c24";
const DAEMON = "6c3e9a1f-2b58-4e47-9d61-0a4f7c2b8e35";
const UNPLACED = "8a2d5f7c-1e64-4b93-a7c0-3f9b6d1e2a58";

function nodes(): ConversationNode[] {
  const status = treeNode({
    id: STATUS,
    kind: "comment",
    made_at: "2026-12-20T10:00:00Z",
    text: "Status: the plan is drafted and waits on its review.",
  });
  const follow = treeNode(
    {
      id: FOLLOW,
      kind: "comment",
      made_at: "2026-12-20T10:05:00Z",
      text: "The review starts at noon.",
    },
    status
  );
  const person = treeNode({
    author: [READER],
    id: PERSON,
    kind: "comment",
    made_at: "2026-12-20T10:10:00Z",
    text: "A post of the reader's own.",
  });
  const daemon = treeNode({
    id: DAEMON,
    kind: "message",
    made_at: "2026-12-20T10:15:00Z",
    text: "The planner's session was replaced.",
  });
  return [status, follow, person, daemon];
}

interface Sent {
  readonly body: { readonly body: string; readonly under: string; readonly after?: string };
}

interface Held {
  reply: TreeReply | undefined;
}

function Probe({ held }: { readonly held: Held }): null {
  held.reply = useTreeReply(KEY);
  return null;
}

async function withTree(
  options: { readonly mounted?: boolean; readonly show?: () => void; readonly visible?: boolean },
  body: (tree: {
    readonly held: Held;
    readonly mountTree: () => void;
    readonly row: (id: string) => HTMLElement;
    readonly sent: Sent[];
    readonly shown: (visible: boolean) => void;
    readonly unmountTree: () => void;
    readonly user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 0 } },
  });
  let stored = nodes();
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json(sampleAsks(stored))),
    http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
    http.get("/api/v2/users", () => Response.json({ items: [], limit: 200, offset: 0, total: 0 })),
    http.get("/api/v2/projects/:project/architecture", () =>
      Response.json({ components: [], edges: [] })
    ),
    ...READ_MARK_ANSWERS
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER.id });
  const sent: Sent[] = [];
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage(stored);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (request: {
    readonly body: unknown;
    readonly path: string;
  }) => {
    if (!request.path.endsWith("/comments")) throw new ApiError(404, { code: "NOT_FOUND" });
    const written = { body: request.body as Sent["body"] };
    sent.push(written);
    const id = `c-new-${sent.length}`;
    const parent = stored.find(
      (node) => `dispatch://${KEY}/comment/${node.id}` === written.body.under
    );
    stored = [
      ...stored,
      treeNode(
        {
          author: [READER],
          id,
          kind: "comment",
          made_at: new Date().toISOString(),
          text: written.body.body,
        },
        parent ?? null
      ),
    ];
    return { id };
  }) as never);
  const held: Held = { reply: undefined };
  const draw = (visible: boolean, tree: boolean): ReactNode => (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <TreeReplyProvider show={options.show ?? (() => {})} threads writes>
          <Probe held={held} />
          {tree ? <ConversationTreeTab isClosed={false} issueKey={KEY} visible={visible} /> : null}
        </TreeReplyProvider>
      </KeymapProvider>
    </QueryClientProvider>
  );
  const mounted = options.mounted ?? true;
  const view = render(draw(options.visible ?? true, mounted));
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`the tree draws no row ${id}`);
    return found;
  };
  try {
    if (mounted) {
      await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
      await waitFor(() => row(`comment/${STATUS}`));
    }
    await body({
      held,
      mountTree: () => view.rerender(draw(true, true)),
      row,
      sent,
      shown: (visible) => view.rerender(draw(visible, true)),
      unmountTree: () => view.rerender(draw(true, false)),
      user: userEvent.setup(),
    });
  } finally {
    view.unmount();
    get.mockRestore();
    send.mockRestore();
  }
}

const drawnRows = () =>
  [...document.querySelectorAll("[data-tree-row]")].map(
    (each) => each.getAttribute("data-tree-row") ?? ""
  );

const levelOf = (element: HTMLElement) => Number(element.getAttribute("aria-level"));

function liveLine(): HTMLElement {
  const found = document.querySelector<HTMLElement>("[data-tree-line]");
  if (found === null) throw new Error("the tree draws no new line");
  return found;
}

test("a comment the Conversation tree draws takes its reply in the tree, a comment it does not draw takes it in the history, and the tree's read decides it after the tab is gone", async () => {
  await withTree({}, async ({ held, unmountTree }) => {
    await waitFor(() => expect(held.reply?.placeOf(STATUS)).toBe("tree"));
    expect(held.reply?.placeOf(PERSON), "a person's own post takes no reply").toBe("tree");
    expect(
      held.reply?.placeOf(UNPLACED),
      "a comment the tree does not draw takes its reply in the tree"
    ).toBe("history");
    unmountTree();
    expect(held.reply?.placeOf(STATUS), "the page lost the place once the tab was gone").toBe(
      "tree"
    );
    expect(held.reply?.placeOf(UNPLACED)).toBe("history");
  });
});

test("a reply to a comment opens a live post line under its row, after its last child, with the focus, though the row was folded; Enter sends it under the comment after that child", async () => {
  await withTree({}, async ({ held, row, sent, user }) => {
    const status = `comment/${STATUS}`;
    const follow = `comment/${FOLLOW}`;
    act(() => row(status).focus());
    await waitFor(() => expect(row(status).getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(drawnRows()).not.toContain(follow));
    await waitFor(() => expect(held.reply?.placeOf(STATUS)).toBe("tree"));

    act(() => held.reply?.replyTo(STATUS));

    const line = await waitFor(liveLine);
    expect(line.getAttribute("data-tree-parent")).toBe(status);
    const key = line.getAttribute("data-tree-row") ?? "";
    const drawn = drawnRows();
    expect(drawn.indexOf(follow), "the row stays folded over the new line").toBeGreaterThan(-1);
    expect(drawn.indexOf(key)).toBe(drawn.indexOf(follow) + 1);
    expect(levelOf(line)).toBe(levelOf(row(status)) + 1);
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
      )
    );

    await user.keyboard("A reply to the status post.{Enter}");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({
      after: `dispatch://${KEY}/comment/${FOLLOW}`,
      body: "A reply to the status post.",
      under: `dispatch://${KEY}/comment/${STATUS}`,
    });
  });
});

test("a reply while the Conversation tab is hidden asks the page to show it, and opens the line with the focus once the tab is shown", async () => {
  const show = mock(() => {});
  await withTree({ show, visible: false }, async ({ held, row, shown }) => {
    await waitFor(() => expect(held.reply?.placeOf(STATUS)).toBe("tree"));

    act(() => held.reply?.replyTo(STATUS));

    expect(show).toHaveBeenCalledTimes(1);
    expect(
      document.querySelector("[data-tree-line]"),
      "a line opened in the hidden tab"
    ).toBeNull();
    shown(true);
    const line = await waitFor(liveLine);
    expect(line.getAttribute("data-tree-parent")).toBe(`comment/${STATUS}`);
    expect(levelOf(line)).toBe(levelOf(row(`comment/${STATUS}`)) + 1);
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
      )
    );
    act(() => held.reply?.replyTo(STATUS));
    expect(show, "a reply in the shown tab asked the page to show it again").toHaveBeenCalledTimes(
      1
    );
  });
});

test("a reply before the Conversation tab was ever drawn asks the page to show it, and the tree opens the line with the focus once it is drawn and has read", async () => {
  const show = mock(() => {});
  await withTree({ mounted: false, show }, async ({ held, mountTree, row }) => {
    await waitFor(() => expect(held.reply?.placeOf(STATUS)).toBe("tree"));
    expect(document.querySelector("[role=tree]"), "the tab was drawn before it was asked").toBe(
      null
    );

    act(() => held.reply?.replyTo(STATUS));

    expect(show).toHaveBeenCalledTimes(1);
    mountTree();
    const line = await waitFor(liveLine);
    expect(line.getAttribute("data-tree-parent")).toBe(`comment/${STATUS}`);
    expect(levelOf(line)).toBe(levelOf(row(`comment/${STATUS}`)) + 1);
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(line).getByRole("textbox", { name: TREE_WORDS.fieldLabel })
      )
    );
  });
});
