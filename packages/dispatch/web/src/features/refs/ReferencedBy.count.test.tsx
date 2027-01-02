import { afterEach, beforeAll, expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { precedes } from "../../__tests__/document-order";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import { loadingMoreName, showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { POST_MARK_WORDS } from "./post-marks";
import {
  CITATION,
  COUNT_KEY,
  CREATED_AT,
  closeList,
  comment,
  comments,
  control,
  controlOf,
  DETAILS,
  HEADER,
  ISSUE,
  LIST,
  listedCount,
  newClient,
  notesBlock,
  openList,
  pagesKey,
  panel,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";
import type { ReferencedByCount as Count, ReferencedByPage as Page } from "./referenced-by-pages";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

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

test("the new page's Details: the first page answered while the count is out draws its rows and Show more with no number, which takes a press", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const count = reads.holdCount();
  openList(DETAILS, reads, newClient(), { margin: true });

  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(reads.offsets()).toEqual([0, 20]);
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");

  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(5)));
  expect(listedCount()).toBe("45");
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
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });

  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
  expect(reads.offsets()).toEqual([0]);
  expect(control(DETAILS)).toBeNull();
  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  expect(rows()).toHaveLength(0);
  expect(listedCount()).toBe("45");
  expect(control(DETAILS)).toBeNull();
  await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  expect(listedCount()).toBe("45");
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
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  expect(listedCount()).toBe("45");
  const count = reads.holdCount();

  act(() => refreshQueries(client, COUNT_ALONE));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  expect(listedCount()).toBe("45");
  await act(async () => count.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(listedCount()).toBe("46");
  expect(reads.offsets()).toEqual([0]);
});

test("the new page's Details: a count read out before a first page's read is not named beside that page, and one more count read is sent after it", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });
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
  expect(listedCount()).toBe("");

  await act(async () => early.resolve({ count: 45 }));
  await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(45));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(3));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");

  await act(async () => later.resolve({ count: 46 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(listedCount()).toBe("46");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(3);
});

test("the new page's Details: a refresh of the pages whose count answers before its first page names that count beside the rows held, and keeps it as the new rows are drawn", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...LIST];
  const first = reads.hold(0);
  await readPagesAgain(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(listedCount()).toBe("46");
  expect(rowWords()[0]).toBe("Comment 1");
  expect(reads.count).toHaveBeenCalledTimes(2);

  await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(26));
  expect(listedCount()).toBe("46");
  expect(reads.count).toHaveBeenCalledTimes(2);
});

test("the new page's Details: a count read that fails with the first page names no number and is not sent again, and the count read of a later first page names its answer", async () => {
  const reads = stubReads();
  reads.count.mockRejectedValueOnce(new Error("the count is down"));
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });

  await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(1);

  await readPagesAgain(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  expect(listedCount()).toBe("45");
  expect(reads.count).toHaveBeenCalledTimes(2);
});

test("the new page's Details: a refresh of the pages whose count read fails names no number beside the new first page until a later count read answers", async () => {
  const reads = stubReads();
  const { client } = openList(DETAILS, reads, newClient(), { margin: true });
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...LIST];
  const failing = reads.holdCount();
  await readPagesAgain(client);
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");
  await act(async () => failing.reject(new Error("the count is down")));
  await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(listedCount()).toBe("");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(2);

  await readCountAlone(client);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  expect(listedCount()).toBe("46");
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

test("today's header: its first page's read is followed by a count read of the header's surface, and so is each refresh's, a full refresh's own count read may come too, a press sends none, and its control reads Show more", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const { client } = openList(HEADER, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(controlOf(HEADER).textContent).toBe("Show more");
  expect(reads.count).toHaveBeenCalledTimes(1);

  await user.click(controlOf(HEADER));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(controlOf(HEADER).textContent).toBe("Show more");
  expect(reads.count).toHaveBeenCalledTimes(1);
  act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(2);
  act(() => refreshQueries(client));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 0, 20]));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(controlOf(HEADER).textContent).toBe("Show more");
  const surfaces = new Set(reads.count.mock.calls.map(([query]) => query.surface));
  expect([...surfaces]).toEqual(["header"]);
  expect([3, 4]).toContain(reads.count.mock.calls.length);
  const firstPages = reads.page.mock.invocationCallOrder.filter(
    (_, index) => reads.page.mock.calls[index]?.[0].offset === 0
  );
  expect(firstPages).toHaveLength(3);
  const counts = reads.count.mock.invocationCallOrder;
  expect(
    firstPages.map((sent, index) =>
      counts.some((count) => count > sent && count < (firstPages[index + 1] ?? Infinity))
    )
  ).toEqual([true, true, true]);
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

test("today's header: the application's Show more under the rows says Show more with no number, in the application's look, also once its count read has answered", async () => {
  const reads = stubReads();
  const { client } = openList(HEADER, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(client.isFetching()).toBe(0));

  const more = controlOf(HEADER);
  expect(more.textContent).toBe("Show more");
  const list = panel().querySelector(":scope > ul");
  expect(list !== null && precedes(list, more)).toBe(true);
});

test("the new page's Details: remounted with every page held and no count answered, Show more names no number and takes a press until the count answers", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const count = Promise.withResolvers<Count>();
  reads.count.mockImplementation(() => count.promise);
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  expect(control(DETAILS)).toBeNull();

  list.remount();
  expect(rows()).toHaveLength(20);
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(reads.offsets()).toEqual([0, 20, 40]);
  expect(reads.count).toHaveBeenCalledTimes(1);

  await act(async () => count.resolve({ count: 45 }));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(5)));
  expect(reads.offsets()).toEqual([0, 20, 40]);
});

test("the new page's Details: remounted with every page held and a count that answered, Show more names that count at once and keeps it while a count read is out", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  const refresh = reads.holdCount();

  list.remount();
  expect(rows()).toHaveLength(20);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  act(() => refreshQueries(list.client, COUNT_ALONE));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  await act(async () => refresh.resolve({ count: 45 }));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
  expect(reads.offsets()).toEqual([0, 20, 40]);
});

for (const { reread, total } of [
  { reread: [20, 40], total: 45 },
  { reread: [20, 40, 60], total: 60 },
]) {
  test(`the new page's Details: with every page of ${total} rows held and a refresh's count answering first with one row more, Show more names that count less the rows drawn, and its press at the end of the held rows joins the refresh's read of the pages and draws the new row`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(comments(1, total));
    const list = openList(DETAILS, reads, newClient(), { margin: true });
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(total - 20)));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(total));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(control(DETAILS)).toBeNull();

    reads.rows = comments(1, total + 1);
    const refresh = reads.hold(0);
    act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(listedCount()).toBe(String(total + 1)));
    expect(rows()).toHaveLength(total);
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));

    list.remount();
    expect(rows()).toHaveLength(20);
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(total + 1 - 20));
    await user.click(controlOf(DETAILS));
    expect(rows()).toHaveLength(40);
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(total + 1 - 40));
    await user.click(controlOf(DETAILS));
    expect(rows()).toHaveLength(total);
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
    expect(reads.offsets()).toEqual([0, 20, 40, 0]);

    await user.click(controlOf(DETAILS));
    expect(reads.offsets()).toEqual([0, 20, 40, 0]);
    await act(async () => refresh.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
    await waitFor(() => expect(rows()).toHaveLength(total + 1));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rowWords().at(-1)).toBe(`Comment ${total + 1}`);
    expect(reads.offsets()).toEqual([0, 20, 40, 0, ...reread]);
    expect(control(DETAILS)).toBeNull();
    expect(listedCount()).toBe(String(total + 1));
  });
}

test("the new page's Details: while the pages hold more, Show more names the answered count less the rows drawn, and no number once that count is not above them", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count.mockResolvedValue({ count: 30 });
  const client = newClient();
  client.setQueryData(pagesKey(DETAILS), {
    pageParams: [0, 20],
    pages: [referencedByPageAt(ISSUE, LIST, 0), referencedByPageAt(ISSUE, LIST, 20)],
  });
  client.setQueryData(COUNT_KEY, { count: 30 });
  openList(DETAILS, reads, client, { margin: true });

  await waitFor(() => expect(rows()).toHaveLength(20));
  expect(listedCount()).toBe("30");
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(10));
  await user.click(controlOf(DETAILS));
  expect(rows()).toHaveLength(40);
  expect(controlOf(DETAILS).textContent).toBe("Show more");
  expect(reads.page).not.toHaveBeenCalled();

  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  expect(reads.offsets()).toEqual([40]);
  expect(control(DETAILS)).toBeNull();
});

for (const again of [45, 46]) {
  test(`the new page's Details: with every page held and the count one row above them, a press that reads the pages again and finds no new row takes Show more away, also once closed and opened again, and the count read beside them (${again}) is the one listed`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.count.mockResolvedValueOnce({ count: 46 }).mockResolvedValueOnce({ count: again });
    const list = openList(DETAILS, reads, newClient(), { margin: true });
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(45));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
    expect(listedCount()).toBe("46");

    const last = reads.hold(40);
    const pressed = controlOf(DETAILS);
    await user.click(pressed);
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
    await waitFor(() => expect(listedCount()).toBe(String(again)));
    expect(pressed).toHaveFocus();
    expect(pressed.textContent).toBe(again === 46 ? loadingMoreName(1) : "Loading more");
    expect(pressed).toHaveAttribute("aria-disabled", "true");

    await act(async () => last.resolve(referencedByPageAt(ISSUE, reads.rows, 40)));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(control(DETAILS)).toBeNull();
    expect(rows()).toHaveLength(45);
    expect(reads.count).toHaveBeenCalledTimes(2);
    expect(listedCount()).toBe(String(again));

    list.close();
    list.open();
    expect(rows()).toHaveLength(45);
    expect(listedCount()).toBe(String(again));
    expect(control(DETAILS)).toBeNull();
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(control(DETAILS)).toBeNull();
    expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]);
    expect(reads.count).toHaveBeenCalledTimes(2);
  });
}

for (const form of [DETAILS, HEADER]) {
  test(`${form.name}: remounted with held rows past the 20 drawn${form.page ? ", inside the end of a read again," : ""} Show more ${form.page ? "names them, " : ""}stands and takes presses that draw those rows with no read`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.count.mockResolvedValueOnce({ count: 46 }).mockResolvedValueOnce({ count: 45 });
    const list = openList(form, reads, newClient());
    await waitFor(() => expect(rows()).toHaveLength(20));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(45));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    if (form.page) {
      await user.click(controlOf(form));
      await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
      await waitFor(() => expect(list.client.isFetching()).toBe(0));
    }
    expect(control(form)).toBeNull();
    const offsets = reads.offsets();

    list.remount();
    expect(rows()).toHaveLength(20);
    expect(controlOf(form).textContent).toBe(form.page ? showMoreName(25) : "Show more");
    expect(controlOf(form)).not.toHaveAttribute("aria-disabled", "true");
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
    expect(controlOf(form)).not.toHaveAttribute("aria-disabled", "true");
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(45));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(control(form)).toBeNull();
    expect(reads.offsets()).toEqual(offsets);
  });
}

test("the new page's Details: when the count read sent with a press's read again fails, the margin names no number, a later count equal to the one the press acted on leaves Show more away, and a count that differs brings it back", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count
    .mockResolvedValueOnce({ count: 46 })
    .mockRejectedValueOnce(new Error("the count is down"))
    .mockResolvedValueOnce({ count: 46 })
    .mockResolvedValueOnce({ count: 47 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));

  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.count).toHaveBeenCalledTimes(2);
  expect(control(DETAILS)).toBeNull();
  expect(listedCount()).toBe("");

  await readCountAlone(list.client);
  await waitFor(() => expect(listedCount()).toBe("46"));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(control(DETAILS)).toBeNull();

  await readCountAlone(list.client);
  await waitFor(() => expect(listedCount()).toBe("47"));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(2)));
  expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]);
});

test("the new page's Details: after a press at the end of the held rows read the pages again and drew the row the count named, a newer count one row above them names that row while the pages' read is held", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count.mockResolvedValueOnce({ count: 46 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));

  reads.rows = comments(1, 46);
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(46));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(control(DETAILS)).toBeNull();
  expect(listedCount()).toBe("46");

  reads.rows = comments(1, 47);
  reads.hold(0);
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(listedCount()).toBe("47"));
  expect(rows()).toHaveLength(46);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
});

async function pressToEveryRow(client: QueryClient): Promise<void> {
  const user = userEvent.setup();
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
}

test("the new page's Details: when the count read with a press's read again fails and a count read alone sent while that read's first page is out answers a newer count, the end holds the count the press acted on, lifts at once, and Show more names the newer count less the rows drawn", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count
    .mockResolvedValueOnce({ count: 46 })
    .mockRejectedValueOnce(new Error("the count is down"))
    .mockResolvedValueOnce({ count: 47 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await pressToEveryRow(list.client);

  const first = reads.hold(0);
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(list.client.getQueryState(COUNT_KEY)?.fetchStatus).toBe("idle"));
  await readCountAlone(list.client);
  await waitFor(() => expect(list.client.getQueryData<Count>(COUNT_KEY)?.count).toBe(47));
  await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]);
  expect(rows()).toHaveLength(45);
  expect(listedCount()).toBe("47");
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(2));
  expect(reads.count).toHaveBeenCalledTimes(3);
});

test("the new page's Details: once a count that differs from the end of a read again brings Show more back, a later count equal to the end's leaves it standing", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count
    .mockResolvedValueOnce({ count: 46 })
    .mockResolvedValueOnce({ count: 46 })
    .mockResolvedValueOnce({ count: 47 })
    .mockResolvedValueOnce({ count: 46 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await pressToEveryRow(list.client);

  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(control(DETAILS)).toBeNull();

  await readCountAlone(list.client);
  await waitFor(() => expect(listedCount()).toBe("47"));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(2)));

  await readCountAlone(list.client);
  await waitFor(() => expect(listedCount()).toBe("46"));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
  expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]);
});

test("the new page's Details: a count read alone sent while a read again's walk is out, whose count read failed, answering a row added during that walk lifts the end once the walk ends, and Show more names that count less the rows drawn", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count
    .mockResolvedValueOnce({ count: 46 })
    .mockRejectedValueOnce(new Error("the count is down"))
    .mockResolvedValueOnce({ count: 47 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await pressToEveryRow(list.client);

  const second = reads.hold(20);
  const third = reads.hold(40);
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20]));
  await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(list.client.getQueryState(COUNT_KEY)?.fetchStatus).toBe("idle"));
  reads.rows = [notesBlock("b0"), ...LIST];
  await readCountAlone(list.client);
  await waitFor(() => expect(list.client.getQueryData<Count>(COUNT_KEY)?.count).toBe(47));
  await act(async () => second.resolve(referencedByPageAt(ISSUE, reads.rows, 20)));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
  await act(async () => third.resolve(referencedByPageAt(ISSUE, reads.rows, 40)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(rows()).toHaveLength(45);
  expect(listedCount()).toBe("47");
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(2));
  expect(reads.count).toHaveBeenCalledTimes(3);
});

test("the new page's Details: a press's read of the pages again that finds a row a refresh added before them leaves Show more standing with the newer count less the rows drawn", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count.mockResolvedValueOnce({ count: 46 });
  const list = openList(DETAILS, reads, newClient(), { margin: true });
  await pressToEveryRow(list.client);

  reads.count.mockResolvedValue({ count: 47 });
  const first = reads.hold(0);
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0]));
  reads.rows = [notesBlock("b0"), ...LIST];
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
  await waitFor(() => expect(rows()).toHaveLength(46));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(listedCount()).toBe("47");
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));
});

for (const { total, window } of [
  { total: 65, window: 40 },
  { total: 53, window: 60 },
]) {
  test(`the new page's Details: opened with its pages evicted and ${window} of ${total} rows asked for, a corrected post that cancels its second page's read waits on the read that replaces it, and that read failing says so with Retry in Show more's place`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(comments(1, total));
    const list = openList(DETAILS, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    for (let asked = 20; asked < window; asked += 20) {
      await user.click(controlOf(DETAILS));
      await waitFor(() => expect(rows()).toHaveLength(Math.min(asked + 20, total)));
    }
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const offsets = reads.offsets();

    list.close();
    list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) });
    reads.hold(20);
    list.open();
    await waitFor(() => expect(reads.offsets()).toEqual([...offsets, 0, 20]));
    const replacement = reads.hold(0);
    act(() => markCorrectedPost(list.client, EDIT_OF_FIRST_COMMENT));
    await waitFor(() => expect(reads.offsets()).toEqual([...offsets, 0, 20, 0]));
    await act(async () => replacement.reject(new Error("the pages are down")));
    await within(panel()).findByRole("button", { name: "Retry" });
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
    expect(control(DETAILS)).toBeNull();
    expect(rows()).toHaveLength(20);
    expect(reads.offsets()).toEqual([...offsets, 0, 20, 0]);
  });
}

test("the new page's Details: a press whose read of the pages again a corrected post cancels waits on the read that replaces it, and that read failing says so with Retry in Show more's place", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  reads.count.mockResolvedValueOnce({ count: 46 });
  const list = openList(DETAILS, reads);
  await pressToEveryRow(list.client);

  reads.hold(0);
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0]));
  const replacement = reads.hold(0);
  act(() => markCorrectedPost(list.client, EDIT_OF_FIRST_COMMENT));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 0]));
  await act(async () => replacement.reject(new Error("the pages are down")));
  const retry = await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(retry).toHaveFocus());
  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  expect(control(DETAILS)).toBeNull();
  expect(rows()).toHaveLength(45);
  expect(reads.offsets()).toEqual([0, 20, 40, 0, 0]);
});

for (const again of [46, 45]) {
  test(`the new page's Details: a press past the held rows whose read of the pages again fails says so with Retry in Show more's place while the count read with it answers ${again}, and Retry reads them again`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.count.mockResolvedValue({ count: again }).mockResolvedValueOnce({ count: 46 });
    const list = openList(DETAILS, reads);
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(45));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(controlOf(DETAILS).textContent).toBe(showMoreName(1));

    reads.page.mockRejectedValueOnce(new Error("the pages are down"));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const retry = within(panel()).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveFocus());
    expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
    expect(control(DETAILS)).toBeNull();
    expect(rows()).toHaveLength(45);
    expect(reads.offsets()).toEqual([0, 20, 40, 0]);

    await user.click(retry);
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 0, 20, 40]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(control(DETAILS)).toBeNull();
    expect(rows()).toHaveLength(45);
  });
}

for (const form of [DETAILS, HEADER]) {
  test(`${form.name}: a press that joins a refresh's read of the pages, which then fails, says so with Retry in Show more's place, and Retry reads up to the rows it asked for`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    reads.rows = [notesBlock("b0"), ...LIST];
    const refresh = reads.hold(0);
    act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 0]));
    await user.click(controlOf(form));
    expect(reads.offsets()).toEqual([0, 0]);

    await act(async () => refresh.reject(new Error("the pages are down")));
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveFocus());
    expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
    expect(control(form)).toBeNull();
    expect(rows()).toHaveLength(20);

    const second = reads.hold(20);
    await user.click(retry);
    await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0, 20]));
    expect(rowWords()[0]).toBe("Block b0");
    expect(retry).toHaveFocus();
    expect(retry.textContent).toBe("Retrying…");
    expect(retry).toHaveAttribute("aria-disabled", "true");

    await act(async () => second.resolve(referencedByPageAt(ISSUE, reads.rows, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.offsets()).toEqual([0, 0, 0, 20]);
    expect(rows()[20]?.closest("[data-reference-card]")).toContainElement(
      document.activeElement as HTMLElement
    );
    expect(rowWords()[0]).toBe("Block b0");
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
  });
}

for (const form of [DETAILS, HEADER]) {
  test(`${form.name}: closed after a refresh failed over its held pages and opened again, it reads them again, and that read failing too keeps them ${form.page ? "with no line" : "with the failure line and Retry above them"}`, async () => {
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    reads.page.mockRejectedValueOnce(new Error("the pages are down"));
    act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 0]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    list.close();

    reads.page.mockRejectedValueOnce(new Error("the pages are still down"));
    list.open();
    await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(20);
    expect(within(panel()).queryAllByText("Referenced by unavailable.")).toHaveLength(
      form.page ? 0 : 1
    );
    expect(within(panel()).queryAllByRole("button", { name: "Retry" })).toHaveLength(
      form.page ? 0 : 1
    );
    expect(control(form)).not.toBeNull();
  });
}
