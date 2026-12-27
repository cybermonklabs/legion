import { afterEach, beforeAll, expect, test } from "bun:test";
import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { precedes } from "../../__tests__/document-order";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, GraphEdge } from "../../api/types";
import { linkText, pageMutedText } from "../../theme/shell-classes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { POST_MARK_WORDS } from "./post-marks";
import { drawnKinds } from "./referenced-by-kinds";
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
  FORMS,
  type Form,
  HEADER,
  ISSUE,
  LIST,
  newClient,
  notesBlock,
  openList,
  panel,
  REFERENCE,
  type Reads,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";
import type { ReferencedByCount as Count, ReferencedByPage as Page } from "./referenced-by-pages";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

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

const linkOfRow = (index: number) =>
  rows()[index]?.closest("[data-reference-card]")?.querySelector("a[href]");

const pagesKey = (form: Form) => ["referenced-by", REFERENCE, form.surface];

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

async function readShortLastPage(
  form: Form,
  total: number,
  recovery: "Show more" | "Retry" = "Show more"
) {
  const user = userEvent.setup();
  const reads = stubReads(comments(1, total));
  const { client } = openList(form, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  if (recovery === "Retry") reads.page.mockRejectedValueOnce(new Error("the next page is down"));
  await user.click(controlOf(form));
  if (recovery === "Retry") {
    await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
  }
  await waitFor(() => expect(rows()).toHaveLength(total));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(control(form)).toBeNull();
  return { client, reads };
}

async function eventLeavesRows(
  list: { client: QueryClient; reads: Reads },
  count: number
): Promise<void> {
  list.reads.rows = comments(1, count);
  const sent = list.reads.page.mock.calls.length;
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(list.reads.page.mock.calls.length).toBeGreaterThan(sent));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
}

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

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: a press whose next rows are not held holds the control at once, reads the next page, draws its rows and moves the focus to the first of them`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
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
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    for (const returns of [false, true]) {
      const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
      test(`${surface}: a next page arriving after Shift+Tab${returns ? " and returning" : ""} draws its rows without moving focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        const second = reads.hold(20);
        const more = controlOf(form);
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) await user.tab();
        const focused = returns ? more : elsewhere;
        expect(focused).toHaveFocus();

        await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
        await waitFor(() => expect(rows()).toHaveLength(40));
        expect(document.activeElement).toBe(focused);
        expect(more).not.toHaveAttribute("aria-disabled");
      });

      test(`${surface}: a next page failing after Shift+Tab${returns ? " and returning" : ""} draws Retry without taking focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        const second = reads.hold(20);
        const more = controlOf(form);
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) {
          await user.tab();
          expect(more).toHaveFocus();
        }

        await act(async () => second.reject(new Error("the next page is down")));
        const retry = await within(panel()).findByRole("button", { name: "Retry" });
        expect(rows()).toHaveLength(20);
        expect(control(form)).toBeNull();
        if (returns) {
          expect(more.isConnected).toBe(false);
          expect(retry).not.toHaveFocus();
        } else {
          expect(elsewhere).toHaveFocus();
        }
      });
    }
  }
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

for (const settles of ["success", "failure"] as const) {
  test(`the new page's Details: a second press on the label of Show more while the next page's read is out keeps the press for its ${settles}`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(DETAILS, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);
    const more = controlOf(DETAILS);
    const label = more.firstElementChild;
    if (!(label instanceof HTMLElement)) throw new Error("Show more has no label element");

    act(() => more.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await user.click(label);
    expect(more).toHaveFocus();

    await act(async () => {
      if (settles === "success") second.resolve(referencedByPageAt(ISSUE, LIST, 20));
      else second.reject(new Error("the next page is down"));
    });
    if (settles === "success") {
      await waitFor(() => expect(rows()).toHaveLength(40));
      expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    } else {
      const retry = await within(panel()).findByRole("button", { name: "Retry" });
      await waitFor(() => expect(retry).toHaveFocus());
    }
    expect(reads.offsets()).toEqual([0, 20]);
  });
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: a next page whose read failed says so under the rows held, with Retry in Show more's place and the focus on it`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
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
}

for (const form of FORMS) {
  test(`${form.name}: a press that moves no focus hands it to Retry when its next page fails`, async () => {
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    act(() => controlOf(form).click());
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    expect(document.activeElement).toBe(document.body);
    await act(async () => second.reject(new Error("the next page is down")));
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveFocus());
  });
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: the next page's Retry is held while it reads that page again, then draws its rows and moves the focus to the first of them`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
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
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    for (const returns of [false, true]) {
      const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
      test(`${surface}: Retry succeeding after Shift+Tab${returns ? " and returning" : ""} draws its rows without taking focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        reads.page.mockRejectedValueOnce(new Error("the next page is down"));
        await user.click(controlOf(form));
        const retry = await within(panel()).findByRole("button", { name: "Retry" });
        const again = reads.hold(20);
        act(() => retry.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) {
          await user.tab();
          expect(retry).toHaveFocus();
        }

        await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 20)));
        await waitFor(() => expect(rows()).toHaveLength(40));
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
        if (returns) {
          expect(retry.isConnected).toBe(false);
          expect(document.activeElement).not.toBe(linkOfRow(20) ?? null);
        } else {
          expect(elsewhere).toHaveFocus();
        }
        expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
      });
    }
  }
}

for (const form of FORMS) {
  for (const ending of ["page failure", "Retry success", "final page success"] as const) {
    test(`${form.name} in a dialog: Shift+Tab and immediate return before a microtask ${ending} never hands focus from its removed control`, async () => {
      const user = userEvent.setup({ delay: null });
      const retrying = ending === "Retry success";
      const final = ending === "final page success";
      const list = final ? comments(1, 25) : LIST;
      const reads = stubReads(list);
      openList(form, reads, newClient(), { dialog: true });
      await waitFor(() => expect(rows()).toHaveLength(20));
      if (retrying) {
        reads.page.mockRejectedValueOnce(new Error("the next page is down"));
        await user.click(controlOf(form));
      }
      const origin = retrying
        ? await within(panel()).findByRole("button", { name: "Retry" })
        : controlOf(form);
      const next = reads.hold(20);
      act(() => origin.focus());
      await user.keyboard("{Enter}");
      expect(reads.offsets()).toEqual(retrying ? [0, 20, 20] : [0, 20]);
      const elsewhere = linkOfRow(19);
      if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
      let left = false;
      elsewhere.addEventListener(
        "focus",
        () => {
          left = document.activeElement === elsewhere;
          origin.focus();
          queueMicrotask(() => {
            if (ending === "page failure") next.reject(new Error("the next page is down"));
            else next.resolve(referencedByPageAt(ISSUE, list, 20));
          });
        },
        { once: true }
      );

      await user.tab({ shift: true });
      await act(async () => {});
      await afterFrameAndTasks();
      expect(left).toBe(true);
      expect(rows()).toHaveLength(ending === "page failure" ? 20 : final ? 25 : 40);
      expect(origin.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
      if (final) {
        expect(control(form)).toBeNull();
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
      } else if (retrying) {
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
        expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
      } else {
        expect(within(panel()).getByRole("button", { name: "Retry" })).toBeInTheDocument();
        expect(control(form)).toBeNull();
      }
    });
  }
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
  for (const recovery of ["Show more", "Retry"] as const) {
    test(`${form.name}: after ${recovery} reads a short last page, an event that adds a row draws every row`, async () => {
      const list = await readShortLastPage(form, 21, recovery);

      await eventLeavesRows(list, 22);
      await waitFor(() => expect(rowWords().at(-1)).toBe("Comment 22"));
      expect(rows()).toHaveLength(22);
      expect(control(form)).toBeNull();
    });
  }
}

for (const form of FORMS) {
  test(`${form.name}: after Show more reads a short last page, an event that leaves one page and one that adds a row back draw every row without a press or a focus move`, async () => {
    const list = await readShortLastPage(form, 21);

    await eventLeavesRows(list, 20);
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(control(form)).toBeNull();
    const drawn = rows();
    const focused = document.activeElement;

    await eventLeavesRows(list, 21);
    await waitFor(() => expect(rowWords().at(-1)).toBe("Comment 21"));
    expect(rows()).toHaveLength(21);
    expect(control(form)).toBeNull();
    for (const [index, row] of drawn.entries()) expect(rows()[index]).toBe(row);
    expect(document.activeElement).toBe(focused);
  });
}

for (const form of FORMS) {
  test(`${form.name}: after Show more reads a short last page, an event that removes a row from it and one that adds the row back draw every row`, async () => {
    const list = await readShortLastPage(form, 22);

    await eventLeavesRows(list, 21);
    await waitFor(() => expect(rows()).toHaveLength(21));
    expect(control(form)).toBeNull();

    await eventLeavesRows(list, 22);
    await waitFor(() => expect(rowWords().at(-1)).toBe("Comment 22"));
    expect(rows()).toHaveLength(22);
    expect(control(form)).toBeNull();
  });
}

for (const form of FORMS) {
  test(`${form.name}: an event that leaves fewer rows held than were asked for reads the pages up to them and no page after`, async () => {
    const list = await readShortLastPage(form, 21);
    await eventLeavesRows(list, 20);
    await waitFor(() => expect(rows()).toHaveLength(20));

    await eventLeavesRows(list, 45);
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() =>
      expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more")
    );
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(40);
    expect(list.reads.offsets()).toEqual([0, 20, 0, 0, 20]);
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
  test(`${form.name}: a shifted page counts only unique drawn rows as shown and the next press focuses its first new row`, async () => {
    const user = userEvent.setup();
    const before = [notesBlock("b1"), ...comments(1, 44)];
    const reads = stubReads(before);
    reads.count.mockResolvedValue({ count: 45 });
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));

    reads.rows = [notesBlock("b0"), ...before];
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(39));
    if (form.page) expect(controlOf(form).textContent).toBe(showMoreName(6));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(45));
    expect(document.activeElement).toBe(linkOfRow(39) ?? null);
    expect(reads.offsets()).toEqual([0, 20, 40]);
    expect(control(form)).toBeNull();
  });
}

test("the new page's Details: a refresh fills a shifted page's successful row budget and counts its unique rows", async () => {
  const user = userEvent.setup();
  const before = [notesBlock("b1"), ...comments(1, 44)];
  const reads = stubReads(before);
  reads.count.mockResolvedValue({ count: 45 });
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...before];
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(39));
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(6));

  act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(5)));
});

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
  test(`${form.name}: a source cut by the page's end links itself and its rows by its node count, and the header labels its rows by its row count`, async () => {
    const user = userEvent.setup();
    const reads = stubReads([
      ...comments(1, 19),
      notesBlock("b1"),
      notesBlock("b2"),
      notesBlock("b3"),
      ...comments(20, 36),
      comment(37),
      { ...comment(37), kind: "anchored_to" },
      ...comments(38, 42),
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
    if (form.page) expect(cut.textContent).not.toContain("Artifact");
    else expect(cut.textContent).toStartWith("Artifact·");

    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    const drawn = [...notes.querySelectorAll<HTMLElement>("[data-reference-rows]")];
    expect(drawn.map((row) => within(row).getAllByRole("link")[0]?.getAttribute("href"))).toEqual(
      ["b1", "b2", "b3"].map((block) => `/issues/CORE-3/artifacts/notes-md#b-${block}`)
    );
    expect(drawn.every((row) => row.textContent?.startsWith("Artifact·"))).toBe(true);

    const linkedTwice = rows()[39] as HTMLElement;
    expect(rowWords()[39]).toBe("Comment 37");
    if (form.page) expect(linkedTwice.textContent).not.toStartWith("Comment·");
    else expect(linkedTwice.textContent).toStartWith("Comment·");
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
