import { expect, jest, spyOn, test } from "bun:test";
import type { DispatchEvent, UserIssueState } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { jump, realClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { currentRead } from "../../__tests__/kept-page";
import { answerIssueStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { TreeFoot } from "./TreeFoot";
import { KEY, sampleNodes } from "./tree-fixtures";
import type { ConversationTreeRead } from "./useConversationTree";

const HEAD = {
  actor: { id: "bob", kind: "user" },
  created_at: "2026-11-16T00:00:00Z",
  id: 7,
  issue_key: KEY,
  notify: false,
  payload: {},
  seq: 7,
  type: "issue.created",
} as DispatchEvent;

const state = (last_read_seq: number): UserIssueState => ({
  dismissed: [],
  last_read_seq,
  pinned: false,
  seq: 0,
});

const WHOLE: ConversationTreeRead = {
  first: undefined,
  nodes: sampleNodes(),
  page: currentRead,
  readAt: 0,
};

const treeWith = (page: ConversationTreeRead["page"]): ConversationTreeRead => ({ ...WHOLE, page });

async function marksAtTheEnd(read: ConversationTreeRead, zoomed = false): Promise<unknown[]> {
  const viewport = installIntersectionObserver();
  const states = spyOn(api, "getMyState").mockResolvedValue({ [KEY]: state(1) });
  const events = spyOn(api, "getIssueEvents").mockResolvedValue([HEAD]);
  const writes = answerIssueStates().mockImplementation(async (_key, input) =>
    state(input.last_read_seq ?? 0)
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <TreeFoot issueKey={KEY} read={read} ref={null} zoomed={zoomed} />
    </QueryClientProvider>
  );
  try {
    const end = view.container.querySelector("[data-tree-end]");
    if (end === null) throw new Error("the tree draws no end");
    await waitFor(() => expect(client.getQueryData(["events", KEY, "head"])).toBeDefined());
    await waitFor(() => expect(client.getQueryData(["user-state"])).toBeDefined());
    jest.useFakeTimers();
    try {
      await dwellOn(viewport, end, { height: 1 });
      await jump(2_000);
    } finally {
      realClock();
    }
    return writes.mock.calls.map(([, input]) => input);
  } finally {
    view.unmount();
    for (const spy of [states, events, writes]) spy.mockRestore();
    viewport.restore();
  }
}

test("the end of the whole tree on screen for a second marks the issue read once", async () => {
  expect(await marksAtTheEnd(WHOLE)).toEqual([{ last_read_seq: 7 }]);
});

test.each([
  ["a zoom that shows one branch", WHOLE, true],
  ["a tree that is read again", treeWith({ ...currentRead, fetchStatus: "fetching" }), false],
  [
    "a tree whose last read failed",
    treeWith({ ...currentRead, error: new Error("down"), kind: "old" }),
    false,
  ],
  ["an empty tree", { ...WHOLE, nodes: [] }, false],
])("the end of %s marks nothing", async (_what, read, zoomed) => {
  expect(await marksAtTheEnd(read, zoomed)).toEqual([]);
});
