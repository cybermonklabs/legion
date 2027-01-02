import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CommentDelivery } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { askPage } from "../../__tests__/ask-answers";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import {
  GATE_REFUSAL,
  MARLIN,
  MARLIN_MENTION,
  MARLIN_TARGET,
  mentionAttempt,
  refusedMention,
} from "../conversation/mention-attempt-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import ConversationTreeTab from "./ConversationTreeTab";
import {
  type ConversationNode,
  type ConversationPage,
  conversationTreeKey,
} from "./conversation-wire";
import { conversationPage, KEY, READ_MARK_ANSWERS, treeNode } from "./tree-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PERSON = { id: "alice@example.com", kind: "user" } as const;

const POSTS = {
  delivered: "c-delivered",
  failed: "c-failed",
  pending: "c-pending",
  plain: "c-plain",
} as const;

const QUIET_POSTS = [POSTS.delivered, POSTS.pending, POSTS.plain] as const;

function post(
  id: string,
  text: string,
  rank: string,
  failed?: readonly CommentDelivery[]
): ConversationNode {
  return treeNode({
    author: [PERSON],
    id,
    kind: "comment",
    rank,
    text,
    ...(failed === undefined ? {} : { failed_deliveries: [...failed] }),
  });
}

function page(failed?: readonly CommentDelivery[]): ConversationPage {
  return conversationPage([
    post(POSTS.failed, `Is the rollout green? ${MARLIN_MENTION}`, "a0", failed),
    post(POSTS.delivered, `Is the canary green? ${MARLIN_MENTION}`, "a1"),
    post(POSTS.pending, `Is the backfill done? ${MARLIN_MENTION}`, "a2"),
    post(POSTS.plain, "The rollout waits for the canary.", "a3"),
  ]);
}

interface Server {
  capabilities?: readonly string[];
  page: ConversationPage;
  hold?: Promise<void>;
}

interface DrawnTree {
  readonly readAgain: () => Promise<void>;
  readonly row: (id: string) => HTMLElement;
  readonly user: UserEvent;
}

async function withTree(given: Server, body: (tree: DrawnTree) => Promise<void>): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v2/issues/:key/asks", ({ request }) => askPage(request, [])),
    http.get("/api/v2/known-sessions", ({ request }) => {
      const items = new URL(request.url).searchParams
        .getAll("id")
        .filter((id) => id === MARLIN.session)
        .map((id) => ({ session_id: id, title: MARLIN.title }));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    }),
    http.get("/api/v2/agents/states", () =>
      Response.json({
        items:
          given.capabilities === undefined
            ? []
            : [
                {
                  capabilities: given.capabilities,
                  dir: "/work",
                  host: "box-1",
                  last_seen: null,
                  machine_id: "box-1",
                  roles: [],
                  session_id: MARLIN.session,
                  state: "live",
                  title: MARLIN.title,
                },
              ],
        limit: 100,
        offset: 0,
        total: given.capabilities === undefined ? 0 : 1,
      })
    )
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: PERSON.id });
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    await given.hold;
    return given.page;
  }) as never);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} target={null} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="comment/${id}"]`);
    if (found === null) throw new Error(`the tree draws no row of ${id}`);
    return found;
  };
  try {
    await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
    const readAgain = () =>
      act(() => client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    await body({ readAgain, row, user: userEvent.setup() });
  } finally {
    view.unmount();
    get.mockRestore();
  }
}

const deliveriesOf = (row: HTMLElement) =>
  within(row).queryByRole("list", { name: "Mention deliveries" });

async function drawnDeliveries(row: () => HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const found = deliveriesOf(row());
    if (found === null) throw new Error("the failed post's row says nothing of its mention");
    return found;
  });
}

test("a post whose mention failed says on its row who it failed to reach, why, and offers Retry", async () => {
  await withTree({ page: page([refusedMention(POSTS.failed)]) }, async ({ row }) => {
    const list = await drawnDeliveries(() => row(POSTS.failed));
    await waitFor(() =>
      expect(list).toHaveTextContent(`${MARLIN.title} · failed · ${GATE_REFUSAL}`)
    );
    expect(within(list).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(row(POSTS.failed)).toHaveTextContent("Is the rollout green?");
  });
});

test("a delivered post, a pending one and one with no mention draw no mention line and no Retry", async () => {
  await withTree({ page: page([refusedMention(POSTS.failed)]) }, async ({ row }) => {
    await drawnDeliveries(() => row(POSTS.failed));
    for (const id of QUIET_POSTS) {
      expect(deliveriesOf(row(id)), `the row of ${id}`).toBeNull();
      expect(
        within(row(id)).queryByRole("button", { name: "Retry" }),
        `the row of ${id}`
      ).toBeNull();
    }
  });
});

test("a session that no longer takes a Send is offered no Retry, and the line says so", async () => {
  const given: Server = {
    capabilities: ["aside"],
    page: page([refusedMention(POSTS.failed)]),
  };
  await withTree(given, async ({ row }) => {
    await waitFor(() =>
      expect(deliveriesOf(row(POSTS.failed))).toHaveTextContent(
        `${MARLIN.title} · failed · ${GATE_REFUSAL} ${MARLIN.title} no longer supports Send.`
      )
    );
    expect(within(row(POSTS.failed)).queryByRole("button", { name: "Retry" })).toBeNull();
  });
});

test("Retry sends one new attempt, and the line goes once the server says the attempt was taken", async () => {
  const given: Server = { page: page([refusedMention(POSTS.failed)]) };
  const answer = Promise.withResolvers<CommentDelivery>();
  const retry = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  try {
    await withTree(given, async ({ row, user }) => {
      const list = await drawnDeliveries(() => row(POSTS.failed));
      const button = within(list).getByRole("button", { name: "Retry" });
      await user.click(button);
      await user.click(button);
      expect(retry).toHaveBeenCalledTimes(1);
      expect(retry).toHaveBeenCalledWith(POSTS.failed, MARLIN_TARGET, "steer", keyedAttempt);
      expect(deliveriesOf(row(POSTS.failed))).toHaveTextContent("Retrying…");
      given.page = page();
      await act(async () => {
        answer.resolve(mentionAttempt(POSTS.failed, { attempt: 2, state: "sent" }));
        await answer.promise;
      });
      await waitFor(() => expect(deliveriesOf(row(POSTS.failed))).toBeNull());
      expect(retry).toHaveBeenCalledTimes(1);
    });
  } finally {
    retry.mockRestore();
  }
});

test("a Retry the server takes hides the line before the tree is read again", async () => {
  const given: Server = { page: page([refusedMention(POSTS.failed)]) };
  const reread = Promise.withResolvers<void>();
  const retry = spyOn(api, "createCommentDelivery").mockImplementation(async () => {
    given.hold = reread.promise;
    return mentionAttempt(POSTS.failed, { attempt: 2, state: "queued" });
  });
  try {
    await withTree(given, async ({ row, user }) => {
      const list = await drawnDeliveries(() => row(POSTS.failed));
      await user.click(within(list).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(deliveriesOf(row(POSTS.failed))).toBeNull());
    });
  } finally {
    reread.resolve();
    retry.mockRestore();
  }
});

test("a Retry whose failure arrives after somebody else's attempt was taken brings no line back", async () => {
  const given: Server = { page: page([refusedMention(POSTS.failed)]) };
  const answer = Promise.withResolvers<CommentDelivery>();
  const retry = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  try {
    await withTree(given, async ({ readAgain, row, user }) => {
      const list = await drawnDeliveries(() => row(POSTS.failed));
      await user.click(within(list).getByRole("button", { name: "Retry" }));
      given.page = page();
      await readAgain();
      await waitFor(() => expect(deliveriesOf(row(POSTS.failed))).toBeNull());
      const reread = Promise.withResolvers<void>();
      given.hold = reread.promise;
      await act(async () => {
        answer.resolve(refusedMention(POSTS.failed, { attempt: 2 }));
        await answer.promise;
      });
      expect(deliveriesOf(row(POSTS.failed))).toBeNull();
      await act(async () => {
        reread.resolve();
        await reread.promise;
      });
      expect(deliveriesOf(row(POSTS.failed))).toBeNull();
    });
  } finally {
    retry.mockRestore();
  }
});

test("a Retry's answer reads the tree again, so a newer attempt than its own is the one shown", async () => {
  const newest = "refused a third time by the test's gate";
  const given: Server = { page: page([refusedMention(POSTS.failed)]) };
  const retry = spyOn(api, "createCommentDelivery").mockImplementation(async () => {
    given.page = page([refusedMention(POSTS.failed, { attempt: 3, error: newest })]);
    return mentionAttempt(POSTS.failed, { attempt: 2, state: "queued" });
  });
  try {
    await withTree(given, async ({ row, user }) => {
      const list = await drawnDeliveries(() => row(POSTS.failed));
      await user.click(within(list).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(deliveriesOf(row(POSTS.failed))).toHaveTextContent(newest));
    });
  } finally {
    retry.mockRestore();
  }
});

test("a Retry that fails again keeps the line, now with the new attempt's reason, and Retry stays", async () => {
  const again = "refused again by the test's gate";
  const second = refusedMention(POSTS.failed, { attempt: 2, error: again });
  const given: Server = { page: page([refusedMention(POSTS.failed)]) };
  const retry = spyOn(api, "createCommentDelivery").mockImplementation(async () => {
    given.page = page([second]);
    return second;
  });
  try {
    await withTree(given, async ({ row, user }) => {
      const list = await drawnDeliveries(() => row(POSTS.failed));
      await user.click(within(list).getByRole("button", { name: "Retry" }));
      await waitFor(() =>
        expect(deliveriesOf(row(POSTS.failed))).toHaveTextContent(
          `${MARLIN.title} · failed · ${again}`
        )
      );
      const kept = await drawnDeliveries(() => row(POSTS.failed));
      expect(kept).not.toHaveTextContent(GATE_REFUSAL);
      expect(within(kept).getByRole("button", { name: "Retry" })).not.toHaveAttribute(
        "aria-disabled"
      );
      expect(retry).toHaveBeenCalledTimes(1);
    });
  } finally {
    retry.mockRestore();
  }
});

test("a failed mention changes the row of no other post", async () => {
  const drawn = async (failed?: readonly CommentDelivery[]) => {
    const rows: Record<string, string> = {};
    await withTree({ page: page(failed) }, async ({ row }) => {
      if (failed !== undefined) await drawnDeliveries(() => row(POSTS.failed));
      await waitFor(() => expect(row(POSTS.plain)).toHaveTextContent("waits for the canary"));
      for (const id of QUIET_POSTS) {
        rows[id] = row(id).outerHTML.replaceAll(/ data-block-id="[^"]*"/g, "");
      }
    });
    return rows;
  };
  const without = await drawn();
  const withFailure = await drawn([refusedMention(POSTS.failed)]);
  expect(withFailure).toEqual(without);
});
