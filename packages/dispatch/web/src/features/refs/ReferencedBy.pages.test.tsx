import { afterEach, beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type InfiniteData, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { precedes } from "../../__tests__/document-order";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import type { DispatchEvent, GraphEdge } from "../../api/types";
import { linkText, pageMutedText } from "../../theme/shell-classes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { useListPages } from "../issue-page/details-leaves";
import { SHOW_MORE, showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { POST_MARK_WORDS } from "./post-marks";
import { ReferencedBy } from "./ReferencedBy";
import { drawnKinds } from "./referenced-by-kinds";
import type { ReferencedByCount as Count, ReferencedByPage as Page } from "./referenced-by-pages";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const REFERENCE = "dispatch://CORE-1";
const ISSUE = graphNode({
  id: "CORE-1",
  issue_key: "CORE-1",
  kind: "issue",
  project: "CORE",
  ref: REFERENCE,
});
const CREATED_AT = "2026-11-30T10:00:00Z";

function comment(n: number): GraphEdge {
  const id = `44444444-4444-4444-8444-${String(n).padStart(12, "0")}`;
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { text: `Comment ${n} cites the issue.` },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-2",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-2/comment/${id}`,
    }),
    source_seq: n,
  };
}

function ownComment(): GraphEdge {
  const id = "55555555-5555-4555-8555-000000000001";
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { text: "Comment own cites the issue." },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-1",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-1/comment/${id}`,
    }),
    source_seq: 200,
  };
}

const NOTES = "dispatch://CORE-3/artifact/notes-md";

function notesBlock(block: string): GraphEdge {
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { block_id: block, text: `Block ${block} of the notes cites the issue.` },
    kind: "mentions",
    node: graphNode({
      block_id: block,
      document: NOTES,
      id: `CORE-3/notes-md#${block}`,
      issue_key: "CORE-3",
      kind: "block",
      project: "CORE",
      ref: `${NOTES}#b-${block}`,
    }),
    source_seq: 100,
  };
}

const comments = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, index) => comment(from + index));

const LIST = comments(1, 45);

const ORDER = "dispatch://CORE-71/artifact/order-md";
const ORDER_PAGE = "/issues/CORE-71/artifacts/order-md";

function orderBlock(block: string, minute: number, seq: number | null = null): GraphEdge {
  return {
    created_at: `2026-11-30T10:${minute}:00Z`,
    direction: "in",
    excerpt: { block_id: block, text: `Block ${block} of the order cites the issue.` },
    kind: "mentions",
    node: graphNode({
      block_id: block,
      document: ORDER,
      id: `CORE-71/order-md#${block}`,
      issue_key: "CORE-71",
      kind: "block",
      project: "CORE",
      ref: `${ORDER}#b-${block}`,
    }),
    source_seq: seq,
  };
}

const ORDER_ROWS = [orderBlock("b1", 23), orderBlock("b2", 22), orderBlock("b1", 21)];
const ORDER_DRAWN = [
  "2026-11-30T10:23:00Z #b-b1",
  "2026-11-30T10:22:00Z #b-b2",
  "2026-11-30T10:21:00Z #b-b1",
];
const ACROSS = [
  ...comments(1, 18).map((edge) => ({ ...edge, created_at: "2026-11-30T10:30:00Z" })),
  ...ORDER_ROWS,
  ...comments(19, 42),
];

interface Held<T> {
  readonly promise: Promise<T>;
  readonly reject: (reason: unknown) => void;
  readonly resolve: (value: T) => void;
}

interface Reads {
  readonly count: Mock<typeof api.getReferencedByCount>;
  readonly page: Mock<typeof api.getReferencedByPage>;
  rows: readonly GraphEdge[];
  hold(offset: number): Held<Page>;
  holdCount(): Held<Count>;
  offsets(): readonly (number | undefined)[];
  restore(): void;
}

function stubReads(rows: readonly GraphEdge[] = LIST): Reads {
  const heldPages = new Map<number, Held<Page>>();
  let heldCount: Held<Count> | undefined;
  const reads: Reads = {
    count: spyOn(api, "getReferencedByCount").mockImplementation(() => {
      const held = heldCount;
      heldCount = undefined;
      return held?.promise ?? Promise.resolve({ count: reads.rows.length });
    }),
    hold: (offset) => {
      const held = Promise.withResolvers<Page>();
      heldPages.set(offset, held);
      return held;
    },
    holdCount: () => {
      heldCount = Promise.withResolvers<Count>();
      return heldCount;
    },
    offsets: () => reads.page.mock.calls.map(([query]) => query.offset),
    page: spyOn(api, "getReferencedByPage").mockImplementation((query) => {
      const offset = query.offset ?? 0;
      const held = heldPages.get(offset);
      heldPages.delete(offset);
      return held?.promise ?? Promise.resolve(referencedByPageAt(ISSUE, reads.rows, offset));
    }),
    restore: () => {
      reads.page.mockRestore();
      reads.count.mockRestore();
    },
    rows,
  };
  return reads;
}

interface Form {
  readonly name: string;
  readonly page: boolean;
  readonly surface: "details" | "header";
}

const DETAILS: Form = { name: "the new page's Details", page: true, surface: "details" };
const HEADER: Form = { name: "today's header", page: false, surface: "header" };
const FORMS = [DETAILS, HEADER] as const;

function Panel({ form, open }: { form: Form; open: boolean }): ReactNode {
  const pages = useListPages();
  const retried = useRef(false);
  if (!open) return null;
  return form.page ? (
    <ReferencedBy
      page
      pages={pages}
      reference={REFERENCE}
      retried={retried}
      toggle={{ id: "referenced-by" }}
    />
  ) : (
    <ReferencedBy reference={REFERENCE} toggle={{ id: "referenced-by" }} />
  );
}

function newClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  trackQueryFetches(client);
  return client;
}

let cleanup: (() => void) | undefined;
afterEach(() => {
  cleanup?.();
  cleanup = undefined;
});

function openList(form: Form, reads: Reads, client = newClient()) {
  const tree = (open: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Panel form={form} open={open} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(true));
  cleanup = () => {
    view.unmount();
    client.clear();
    reads.restore();
  };
  return {
    client,
    close: () => view.rerender(tree(false)),
    open: () => view.rerender(tree(true)),
  };
}

const panel = () => screen.getByRole("region", { name: "Referenced by" });
const rows = () => [...panel().querySelectorAll<HTMLElement>(":scope > ul > li > ul > li")];
const rowWords = () => rows().map((row) => row.textContent?.match(/(Comment|Block) \S+/u)?.[0]);
const control = (form: Form) =>
  within(panel()).queryByRole("button", {
    name: form.page ? SHOW_MORE : /^(Show more|Loading…)$/u,
  });
function controlOf(form: Form): HTMLElement {
  const found = control(form);
  if (found === null) throw new Error(`${form.name} draws no Show more`);
  return found;
}
const linkOfRow = (index: number) =>
  rows()[index]?.closest("[data-reference-card]")?.querySelector("a[href]");
const orderRows = () =>
  rows().flatMap((row) => {
    const href = row.querySelector("a[href]")?.getAttribute("href");
    if (href?.startsWith(ORDER_PAGE) !== true) return [];
    const at = row.querySelector("time")?.getAttribute("datetime");
    return [`${at} ${href.slice(ORDER_PAGE.length)}`];
  });

const pagesKey = (form: Form) => ["referenced-by", REFERENCE, form.surface];
const COUNT_KEY = ["referenced-by-count", REFERENCE, "details"];

const CITATION = {
  actor: { id: "planner", kind: "session" },
  created_at: CREATED_AT,
  id: 12,
  issue_key: "CORE-2",
  notify: true,
  payload: { id: "message-2", references_changed: [{ id: "CORE-1", kind: "issue" }] },
  project: "CORE",
  seq: 4,
  type: "message.created",
} as unknown as DispatchEvent;

const EDIT_OF_FIRST_COMMENT = {
  actor: { id: "planner", kind: "session" },
  created_at: CREATED_AT,
  id: 13,
  issue_key: "CORE-2",
  notify: true,
  payload: {
    anchor: null,
    ask_id: null,
    edited_at: "2026-11-30T11:00:00Z",
    id: comment(1).node.id,
  },
  project: "CORE",
  seq: 5,
  type: "comment.edited",
} as unknown as DispatchEvent;

const COUNT_ALONE = [{ exact: true, queryKey: COUNT_KEY }];

const readCountAlone = (client: QueryClient) =>
  act(async () => void client.refetchQueries({ exact: true, queryKey: COUNT_KEY }));

const readPagesAgain = (client: QueryClient) =>
  act(async () => void client.refetchQueries({ exact: true, queryKey: pagesKey(DETAILS) }));

for (const form of FORMS) {
  test(`${form.name}: opened, it reads the first page, draws the loading line while that page is out, and then the page's rows`, async () => {
    const reads = stubReads();
    const first = reads.hold(0);
    const { client } = openList(form, reads);
    const { edgeKinds, nodeKinds } = drawnKinds();

    await waitFor(() => expect(reads.page).toHaveBeenCalledTimes(1));
    expect(within(panel()).getByText("Loading references…")).toBeInTheDocument();
    expect(rows()).toHaveLength(0);
    expect(control(form)).toBeNull();
    expect(reads.page.mock.calls).toEqual([
      [
        {
          kind: edgeKinds,
          limit: 20,
          node_kind: nodeKinds,
          offset: 0,
          surface: form.surface,
          to: REFERENCE,
        },
      ],
    ]);
    expect(reads.count.mock.calls).toEqual(
      form.page
        ? [[{ kind: edgeKinds, node_kind: nodeKinds, surface: "details", to: REFERENCE }]]
        : []
    );

    await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(within(panel()).queryByText("Loading references…")).toBeNull();
    expect(rowWords().slice(0, 2)).toEqual(["Comment 1", "Comment 2"]);
    expect(reads.offsets()).toEqual([0]);
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads.count).toHaveBeenCalledTimes(form.page ? 1 : 0);
  });
}

test("the new page's Details: the first page answered while the count is out draws its rows and Show more with no number, which takes a press", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const count = reads.holdCount();
  openList(DETAILS, reads);

  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(reads.offsets()).toEqual([0, 20]);
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(5)));
  expect(rows()).toHaveLength(40);
  expect(reads.count).toHaveBeenCalledTimes(1);
});

test("the new page's Details: the count answered names the rows left in Show more", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);

  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  expect(reads.count).toHaveBeenCalledTimes(1);
});

test("the new page's Details: a count that answers before the first page names the rows left as the rows are drawn", async () => {
  const reads = stubReads();
  const first = reads.hold(0);
  const count = reads.holdCount();
  const { client } = openList(DETAILS, reads);

  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
  expect(reads.offsets()).toEqual([0]);
  expect(control(DETAILS)).toBeNull();
  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  expect(rows()).toHaveLength(0);
  expect(control(DETAILS)).toBeNull();
  await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
});

test("the new page's Details: a count that failed leaves Show more its words and no number, and draws no failure", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count.mockRejectedValue(new Error("the count is down"));
  const { client } = openList(DETAILS, reads);

  await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
});

test("the new page's Details: a held count with no pages held, opened, reads the first page and the count again", async () => {
  const reads = stubReads();
  const client = newClient();
  client.setQueryData(COUNT_KEY, { count: 30 });
  const count = reads.holdCount();
  openList(DETAILS, reads, client);

  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
  expect(reads.offsets()).toEqual([0]);
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  expect(reads.offsets()).toEqual([0]);
  expect(reads.count).toHaveBeenCalledTimes(1);
});

test("the new page's Details: the count's arrival draws nothing between the list's top and its first row, nor among its rows, and moves no row", async () => {
  const reads = stubReads();
  const count = reads.holdCount();
  openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  const drawn = rows();
  const last = drawn.at(-1);
  if (last === undefined) throw new Error("the list drew no row");
  const upTo = (row: Element) =>
    [...panel().querySelectorAll("*")].filter(
      (element) => precedes(element, row) && !element.contains(row)
    );
  const before = upTo(last);

  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  const after = upTo(last);
  expect(after.length, "the count's arrival drew an element above the last row").toBe(
    before.length
  );
  for (const [index, element] of after.entries()) expect(element).toBe(before[index] as Element);
  expect(rows()).toHaveLength(20);
  for (const [index, row] of rows().entries()) expect(row).toBe(drawn[index] as HTMLElement);
});

test("the new page's Details: a refresh of its count alone keeps the number it named while that read is out, then names its answer, and reads no page", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  const count = reads.holdCount();

  act(() => refreshQueries(client, COUNT_ALONE));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  await act(async () => count.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(reads.offsets()).toEqual([0]);
});

test("the new page's Details: a count read out before a first page's read is not named beside that page, and one more count read is sent after it", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  const early = reads.holdCount();
  await readCountAlone(client);
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));

  reads.rows = [notesBlock("b0"), ...LIST];
  const later = reads.holdCount();
  await readPagesAgain(client);
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(reads.count).toHaveBeenCalledTimes(2);
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  await act(async () => early.resolve({ count: 45 }));
  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(3));
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  await act(async () => later.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(3);
});

test("the new page's Details: a refresh of the pages whose count answers before its first page names that count beside the rows held, and keeps it as the new rows are drawn", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...LIST];
  const first = reads.hold(0);
  await readPagesAgain(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(rowWords()[0]).toBe("Comment 1");
  expect(reads.count).toHaveBeenCalledTimes(2);

  await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(26));
  expect(reads.count).toHaveBeenCalledTimes(2);
});

test("the new page's Details: a count read that fails with the first page names no number and is not sent again, and the count read of a later first page names its answer", async () => {
  const reads = stubReads();
  reads.count.mockRejectedValueOnce(new Error("the count is down"));
  const { client } = openList(DETAILS, reads);

  await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(1);

  await readPagesAgain(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  expect(reads.count).toHaveBeenCalledTimes(2);
});

test("the new page's Details: a refresh of the pages whose count read fails names no number beside the new first page until a later count read answers", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...LIST];
  const failing = reads.holdCount();
  await readPagesAgain(client);
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await act(async () => failing.reject(new Error("the count is down")));
  await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(2);

  await readCountAlone(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
});

test("the new page's Details: a count read sent after a first page's read that answers the number already held is named", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  const same = reads.holdCount();
  await readPagesAgain(client);
  await waitFor(() => expect(client.getQueryState(pagesKey(DETAILS))?.fetchStatus).toBe("idle"));
  expect(reads.count).toHaveBeenCalledTimes(2);
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await act(async () => same.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
});

test("the new page's Details: two refreshes of its count alone during one count read end on the answer of a read sent after the second", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  const first = reads.holdCount();
  act(() => refreshQueries(client, COUNT_ALONE));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  act(() => refreshQueries(client, COUNT_ALONE));
  expect(reads.count).toHaveBeenCalledTimes(2);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));

  const second = reads.holdCount();
  await act(async () => first.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(3));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(26));
  await act(async () => second.resolve({ count: 47 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(27)));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(3);
  expect(reads.offsets()).toEqual([0]);
});

test("today's header: no read of its list, a press or a refresh sends a count read, and its control reads Show more", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const { client } = openList(HEADER, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(HEADER).textContent).toBe("Show more");

  await user.click(controlOf(HEADER));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(controlOf(HEADER).textContent).toBe("Show more");
  act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  act(() => refreshQueries(client));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 0, 20]));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(controlOf(HEADER).textContent).toBe("Show more");
  expect(reads.count).not.toHaveBeenCalled();
});

test("the new page's Details: closed while its pages are held and opened again, it draws them with the number it named and reads nothing", async () => {
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.close();
  list.open();
  expect(rows()).toHaveLength(20);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  expect(reads.offsets()).toEqual([0]);
  expect(reads.count).toHaveBeenCalledTimes(1);
});

test("the new page's Details: a refresh of every read the page holds names no count read sent before the first page it reads", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  const early = reads.holdCount();
  await readCountAlone(client);
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  reads.rows = [notesBlock("b0"), ...LIST];
  const first = reads.hold(0);
  act(() => refreshQueries(client));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0]));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));

  await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  const later = reads.holdCount();
  await act(async () => early.resolve({ count: 45 }));
  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(3));
  await act(async () => later.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(26));
});

test("the new page's Details: a corrected post that rewrites the first page while an earlier count read is out names no number until a count read sent after the page answers", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(client.isFetching()).toBe(0));

  const early = reads.holdCount();
  await readCountAlone(client);
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  const later = reads.holdCount();
  await readPagesAgain(client);
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0]));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe("Show more"));

  const before = client.getQueryData<InfiniteData<Page>>(pagesKey(DETAILS))?.pages[0];
  act(() => markCorrectedPost(client, EDIT_OF_FIRST_COMMENT));
  await waitFor(() => expect(rows()[0]?.textContent).toContain(POST_MARK_WORDS.edited));
  expect(
    client.getQueryData<InfiniteData<Page>>(pagesKey(DETAILS))?.pages[0],
    "the edit rewrote no first page"
  ).not.toBe(before);
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  await act(async () => early.resolve({ count: 45 }));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(3));
  expect(controlOf(DETAILS).textContent).toBe("Show more");

  await act(async () => later.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 0]);
  expect(reads.count).toHaveBeenCalledTimes(3);
});

for (const form of FORMS) {
  test(`${form.name}: a press whose next rows are held draws them, reads no page, and moves the focus to the first of them`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const client = newClient();
    client.setQueryData(pagesKey(form), {
      pageParams: [0, 20],
      pages: [referencedByPageAt(ISSUE, LIST, 0), referencedByPageAt(ISSUE, LIST, 20)],
    });
    if (form.page) client.setQueryData(COUNT_KEY, { count: LIST.length });
    openList(form, reads, client);

    await waitFor(() => expect(rows()).toHaveLength(20));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));
    await user.click(controlOf(form));
    expect(rows()).toHaveLength(40);
    expect(rowWords()[20]).toBe("Comment 21");
    expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    expect(reads.page).not.toHaveBeenCalled();
  });
}

for (const form of FORMS) {
  test(`${form.name}: a press whose next rows are not held holds the control at once, reads the next page, draws its rows and moves the focus to the first of them`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    await user.click(controlOf(form));
    expect(controlOf(form)).toHaveAttribute("aria-disabled", "true");
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    expect(rows()).toHaveLength(20);

    await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(rowWords()[20]).toBe("Comment 21");
    expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    expect(controlOf(form)).not.toHaveAttribute("aria-disabled");
  });
}

for (const form of FORMS) {
  test(`${form.name}: a press while the next page's read is out joins it and reads nothing more`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    await user.click(controlOf(form));
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(reads.offsets()).toEqual([0, 20]);
  });
}

for (const form of FORMS) {
  test(`${form.name}: a next page whose read failed says so under the rows held, with Retry in Show more's place and the focus on it`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);
    const restoreFocus = emulateChromiumFocusFixup();

    try {
      act(() => controlOf(form).focus());
      await user.keyboard("{Enter}");
      await act(async () => second.reject(new Error("the next page is down")));
      const retry = await within(panel()).findByRole("button", { name: "Retry" });
      expect(rows()).toHaveLength(20);
      expect(control(form)).toBeNull();
      expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
      const list = panel().querySelector(":scope > ul");
      expect(
        list !== null && precedes(list, retry),
        "the next page's failure is not drawn under the rows held"
      ).toBe(true);
      await waitFor(() => expect(retry).toHaveFocus());
    } finally {
      restoreFocus();
    }
  });
}

for (const form of FORMS) {
  test(`${form.name}: the next page's Retry is held while it reads that page again, then draws its rows and moves the focus to the first of them`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    reads.page.mockRejectedValueOnce(new Error("the next page is down"));
    await user.click(controlOf(form));
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    const again = reads.hold(20);

    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(retry).toHaveFocus();
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 20]));
    await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
  });
}

for (const form of FORMS) {
  test(`${form.name}: a refresh during the next page's read waits for it, then reads every page held again in order`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
    expect(reads.offsets()).toEqual([0, 20]);
    await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(40);
    expect(new Set(rowWords()).size).toBe(40);
    expect(reads.count).toHaveBeenCalledTimes(form.page ? 2 : 0);
  });
}

for (const form of FORMS) {
  test(`${form.name}: an event that adds a link to a drawn source draws each row once, the new one in its source's card`, async () => {
    const user = userEvent.setup();
    const before = [notesBlock("b1"), ...comments(1, 44)];
    const reads = stubReads(before);
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(rowWords().slice(0, 2)).toEqual(["Block b1", "Comment 1"]);

    reads.rows = [notesBlock("b0"), ...before];
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await waitFor(() => expect(rows()).toHaveLength(39));
    expect(rowWords().filter((words) => words === "Comment 19")).toHaveLength(1);
    expect(new Set(rowWords()).size).toBe(39);

    act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(rowWords().slice(0, 3)).toEqual(["Block b0", "Block b1", "Comment 1"]);
    expect(new Set(rowWords()).size).toBe(40);
    const notes = rows()[0]?.closest("[data-reference-card]");
    expect(notes?.querySelectorAll("[data-reference-rows]")).toHaveLength(2);
    expect(
      within(notes as HTMLElement).getByRole("link", { name: "Artifact · CORE-3" })
    ).toHaveAttribute("href", "/issues/CORE-3/artifacts/notes-md");
  });
}

for (const form of FORMS) {
  test(`${form.name}: a first page whose read failed draws today's failure line and Retry, which reads it again`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.page.mockRejectedValueOnce(new Error("the references are down"));
    openList(form, reads);

    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    expect(within(panel()).getByText("Referenced by unavailable.")).toBeInTheDocument();
    expect(rows()).toHaveLength(0);
    expect(control(form)).toBeNull();
    const again = reads.hold(0);
    await user.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 0)));
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(reads.offsets()).toEqual([0, 0]);
  });
}

for (const form of FORMS) {
  test(`${form.name}: closed and opened again, it draws from the pages held and reads nothing`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    const counts = reads.count.mock.calls.length;

    list.close();
    expect(screen.queryByRole("region", { name: "Referenced by" })).toBeNull();
    list.open();
    expect(within(panel()).queryByText("Loading references…")).toBeNull();
    expect(rows()).toHaveLength(form.page ? 40 : 20);
    expect(control(form)).not.toBeNull();
    expect(reads.offsets()).toEqual([0, 20]);
    expect(reads.count).toHaveBeenCalledTimes(counts);
  });
}

for (const form of FORMS) {
  test(`${form.name}: a source cut by the page's end links itself and its rows by its node count`, async () => {
    const user = userEvent.setup();
    const reads = stubReads([
      ...comments(1, 19),
      notesBlock("b1"),
      notesBlock("b2"),
      notesBlock("b3"),
      ...comments(20, 42),
    ]);
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));

    const notes = rows()[19]?.closest<HTMLElement>("[data-reference-card]");
    if (notes === null || notes === undefined) throw new Error("the list drew no notes card");
    expect(within(notes).getByRole("link", { name: "Artifact · CORE-3" })).toHaveAttribute(
      "href",
      "/issues/CORE-3/artifacts/notes-md"
    );
    const cut = rows()[19] as HTMLElement;
    expect(within(cut).getByRole("link").getAttribute("href")).toBe(
      "/issues/CORE-3/artifacts/notes-md#b-b1"
    );
    expect(cut.textContent).not.toContain("Artifact");

    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    const drawn = [...notes.querySelectorAll<HTMLElement>("[data-reference-rows]")];
    expect(drawn.map((row) => within(row).getAllByRole("link")[0]?.getAttribute("href"))).toEqual(
      ["b1", "b2", "b3"].map((block) => `/issues/CORE-3/artifacts/notes-md#b-${block}`)
    );
    expect(drawn.every((row) => row.textContent?.startsWith("Artifact·"))).toBe(true);
  });
}

for (const form of FORMS) {
  test(`${form.name}: two rows of one block at two times, another block's row between them, on one page draw in time order, as many as the count names`, async () => {
    const reads = stubReads(ORDER_ROWS);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows().length).toBeGreaterThan(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(3);
    if (form.page) expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(3);
    expect(control(form)).toBeNull();
  });
}

for (const form of FORMS) {
  test(`${form.name}: a block's earlier row that the next page holds draws under its later row and another block's row, and the count names the rows drawn and left`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(ACROSS);
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(orderRows()).toEqual(ORDER_DRAWN.slice(0, 2));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));

    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await waitFor(() => expect(rows().length).toBeGreaterThan(20));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(40);
    await waitFor(() =>
      expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more")
    );
  });
}

for (const form of FORMS) {
  test(`${form.name}: a row that a new link moves onto the next page draws once, a block's two rows draw on each side of it, and a refresh keeps them in order`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(ACROSS);
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));

    reads.rows = [{ ...notesBlock("b0"), created_at: "2026-11-30T10:31:00Z" }, ...ACROSS];
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await waitFor(() => expect(rows().length).toBeGreaterThan(20));
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(39);

    act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(rowWords()[0]).toBe("Block b0");
    expect(orderRows()).toEqual(ORDER_DRAWN);
    expect(rows()).toHaveLength(40);
    if (form.page) {
      await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(6)));
    }
  });
}

for (const form of FORMS) {
  test(`${form.name}: two rows of one block at one time that their seq tells apart both draw`, async () => {
    const reads = stubReads([orderBlock("b1", 23, 7), orderBlock("b1", 23), orderBlock("b2", 22)]);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows().length).toBeGreaterThan(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(orderRows()).toEqual([
      "2026-11-30T10:23:00Z #b-b1",
      "2026-11-30T10:23:00Z #b-b1",
      "2026-11-30T10:22:00Z #b-b2",
    ]);
  });
}

for (const form of FORMS) {
  test(`${form.name}: it draws every row its pages hold, those a whole read would leave out among them`, async () => {
    const reads = stubReads([
      ownComment(),
      { ...comment(1), kind: "widget_of" },
      ...comments(2, 19),
    ]);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(rowWords().slice(0, 2)).toEqual(["Comment own", "Comment 1"]);
    if (form.page) {
      await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(20));
    }
    expect(control(form)).toBeNull();
  });
}

test("today's header: the application's Show more under the rows says Show more with no number, in the application's look, and the list sends no count read", async () => {
  const reads = stubReads();
  openList(HEADER, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));

  const more = controlOf(HEADER);
  expect(more.textContent).toBe("Show more");
  for (const name of linkText.split(" ")) expect(more).toHaveClass(name);
  for (const name of pageMutedText.split(" ")) expect(more).not.toHaveClass(name);
  const list = panel().querySelector(":scope > ul");
  expect(list !== null && precedes(list, more)).toBe(true);
  expect(reads.count).not.toHaveBeenCalled();
});

for (const form of FORMS) {
  test(`${form.name}: the last page draws no control under its rows`, async () => {
    const reads = stubReads(comments(1, 15));
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(15));
    if (form.page) {
      await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(15));
    }
    expect(control(form)).toBeNull();
    expect(reads.offsets()).toEqual([0]);
  });
}
