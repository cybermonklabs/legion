import { afterEach, beforeAll, expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { removeReaderReads } from "../../api/query-client";
import { owedRefreshes, refreshQueries } from "../../api/query-refresh";
import { showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  ACCESS_CHANGE,
  CITATION,
  CREATED_AT,
  closeList,
  comment,
  comments,
  control,
  controlOf,
  DETAILS,
  FORMS,
  HEADER,
  ISSUE,
  LIST,
  newClient,
  notesBlock,
  openList,
  PROJECT_ACCESS_CHANGE,
  pagesKey,
  panel,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";

const NEW_CHILD = {
  actor: { id: "planner", kind: "session" },
  created_at: CREATED_AT,
  id: 16,
  issue_key: "CORE-9",
  notify: true,
  payload: { changed: ["parent"], parent: "CORE-1" },
  project: "CORE",
  seq: 6,
  type: "issue.updated",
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

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

test("the new page's Details: closed after a press's next page failed and opened again, it reads the failed page and no other", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  await user.click(controlOf(DETAILS));
  await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20]);

  list.close();
  list.open();
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 20]));
  expect(rows()).toHaveLength(20);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
});

test("the new page's Details: with a press's failure standing and its pages gone from the cache, a first page failing on the next open draws one failure line with one Retry, which reads up to the rows the press asked for", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  await user.click(controlOf(DETAILS));
  await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.close();
  act(() => list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) }));
  reads.page.mockRejectedValueOnce(new Error("the pages are still down"));
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0]));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  const retries = within(panel()).getAllByRole("button", { name: "Retry" });
  expect(retries).toHaveLength(1);

  await user.click(retries[0] as HTMLElement);
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 0, 0, 20]);
  expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(5));
});

for (const form of FORMS) {
  test(`${form.name}: with a press's failure standing and its pages gone from the cache, the Retry of the next open's failed first page draws no "Loading references…" beside it while its read is out`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    reads.page.mockRejectedValueOnce(new Error("the pages are down"));
    await user.click(controlOf(form));
    await within(panel()).findByRole("button", { name: "Retry" });
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    list.close();
    act(() => list.client.removeQueries({ exact: true, queryKey: pagesKey(form) }));
    reads.page.mockRejectedValueOnce(new Error("the pages are still down"));
    list.open();
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const retry = within(panel()).getByRole("button", { name: "Retry" });

    const again = reads.hold(0);
    await user.click(retry);
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 0]));
    expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
    expect(within(panel()).getAllByRole("button", { name: /^Retry/u })).toHaveLength(1);
    expect(control(form)).toBeNull();
    expect(within(panel()).queryByText(/Loading references/u)).toBeNull();

    await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 0)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.offsets()).toEqual([0, 20, 0, 0, 20]);
    expect(within(panel()).queryByText(/Loading references/u)).toBeNull();
  });
}

test("the new page's Details: with a press's failure standing when the reader's reads are removed, the next reader's first page failing draws its own failure, and its Retry reads that page alone", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  await user.click(controlOf(DETAILS));
  await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.close();
  act(() => removeReaderReads(list.client));
  reads.page.mockRejectedValueOnce(new Error("the pages are still down"));
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0]));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  const retries = within(panel()).getAllByRole("button", { name: "Retry" });
  expect(retries).toHaveLength(1);

  await user.click(retries[0] as HTMLElement);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 0, 0]);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(25));
});

test("the new page's Details: a press while the refill's read of the second page is out, unmounted before that read answers, sends no read after it", async () => {
  const user = userEvent.setup();
  const list65 = comments(1, 65);
  const reads = stubReads(list65);
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.close();
  list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) });
  const second = reads.hold(20);
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  await user.click(controlOf(DETAILS));
  list.unmount();
  await act(async () => second.resolve(referencedByPageAt(ISSUE, list65, 20)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 0, 20]);
});

test("the new page's Details: a press over held rows while a refresh reads the held pages again draws them and holds no ask on that read, whose failure keeps the rows and Show more with no line, and the next open reads the pages again", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(45));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.unmount();
  list.mount();
  list.open();
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  const offsets = reads.offsets();

  reads.rows = [notesBlock("b0"), ...LIST];
  const refresh = reads.hold(0);
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(reads.offsets()).toEqual([...offsets, 0]));
  await user.click(controlOf(DETAILS));
  expect(rows()).toHaveLength(40);
  expect(reads.offsets()).toEqual([...offsets, 0]);

  await act(async () => refresh.reject(new Error("the pages are down")));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
  expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(6));
  expect(rows()).toHaveLength(40);

  list.close();
  list.open();
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([...offsets, 0, 0, 20, 40]);
  expect(rows()).toHaveLength(40);
  expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
});

test("today's header: a Retry of a refresh's failure over held pages whose own read fails while the next refresh waits on it says so with Retry in Show more's place, not above the rows", async () => {
  const user = userEvent.setup();
  const reads = stubReads(comments(1, 45));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  const list = openList(HEADER, reads, newClient(), { margin: true });
  await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  reads.rows = reads.rows.slice(1);
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  const retry = await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(controlOf(HEADER)).not.toBeNull();

  const own = reads.hold(0);
  await user.click(retry);
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0, 0]));
  reads.rows = [...reads.rows, ...comments(46, 46)];
  act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
  reads.hold(0);
  await act(async () => own.reject(new Error("the pages are down")));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0, 0, 0]));
  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  expect(within(panel()).getAllByRole("button", { name: "Retry" })).toHaveLength(1);
  expect(control(HEADER)).toBeNull();
  expect(rows()).toHaveLength(20);
});

for (const form of FORMS) {
  test(`${form.name}: a link comes first while 20 rows are drawn, a press for 40 reads a page that repeats a held row and then a page that fails, and its Retry draws 40 rows`, async () => {
    const user = userEvent.setup();
    const before = [notesBlock("b1"), ...comments(1, 64)];
    const reads = stubReads(before);
    const list = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    reads.rows = [notesBlock("b0"), ...before];
    const third = reads.hold(40);
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40]));
    await act(async () => third.reject(new Error("the pages are down")));
    await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 40]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    await waitFor(() => expect(control(form)).not.toBeNull());
    expect(rows()).toHaveLength(40);
  });
}

test("the new page's Details: opened with its pages evicted and 40 rows asked for, a link comes first before its second page answers, so its third page is read too and fails, and its Retry draws 40 rows", async () => {
  const user = userEvent.setup();
  const before = [notesBlock("b1"), ...comments(1, 64)];
  const reads = stubReads(before);
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  list.close();
  act(() => list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) }));

  const second = reads.hold(20);
  const third = reads.hold(40);
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  reads.rows = [notesBlock("b0"), ...before];
  await act(async () => second.resolve(referencedByPageAt(ISSUE, reads.rows, 20)));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 40]));
  await act(async () => third.reject(new Error("the pages are down")));
  await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 40, 40]));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  await waitFor(() => expect(control(DETAILS)).not.toBeNull());
  expect(rows()).toHaveLength(40);
});

async function openAfterAFailedPress(user: ReturnType<typeof userEvent.setup>) {
  const reads = stubReads([notesBlock("b1"), ...comments(1, 64)]);
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  await user.click(controlOf(DETAILS));
  await within(panel()).findByRole("button", { name: "Retry" });
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  list.close();
  act(() => list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) }));
  const second = reads.hold(20);
  list.open();
  await waitFor(() => expect(rows()).toHaveLength(20));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
  return { list, reads, second };
}

test("the new page's Details: the open that reads a failed press's 40 rows waits on the read that an edit puts in its second page's place, and that read failing says so with Retry in Show more's place", async () => {
  const user = userEvent.setup();
  const { list, reads } = await openAfterAFailedPress(user);
  const replacement = reads.hold(0);
  act(() => markCorrectedPost(list.client, EDIT_OF_FIRST_COMMENT));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 0]));
  await act(async () => replacement.reject(new Error("the pages are down")));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  expect(control(DETAILS)).toBeNull();
  await user.click(within(panel()).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(rows()).toHaveLength(40));
});

for (const edited of [false, true]) {
  test(`the new page's Details: closed while the open that reads a failed press's 40 rows waits on ${edited ? "the read that an edit put in its second page's place" : "its second page"}, and opened again once that read failed, its Retry draws 40 rows`, async () => {
    const user = userEvent.setup();
    const { list, reads, second } = await openAfterAFailedPress(user);
    let out = second;
    if (edited) {
      out = reads.hold(0);
      act(() => markCorrectedPost(list.client, EDIT_OF_FIRST_COMMENT));
      await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20, 0]));
    }
    list.close();
    await act(async () => out.reject(new Error("the pages are down")));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    reads.page.mockRejectedValueOnce(new Error("the pages are still down"));
    list.open();
    await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(control(DETAILS)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(40);
  });
}

const cardAt = (index: number) => rows()[index]?.closest("[data-reference-card]");

for (const form of FORMS) {
  test(`${form.name}: a change of the reader's access drops the rows at once, and the list draws the rows it then reads, with the focus on the same row`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const focused = cardAt(32)?.querySelector<HTMLElement>("a[href]");
    act(() => focused?.focus());
    expect(document.activeElement).toBe(focused ?? null);

    const first = reads.hold(0);
    reads.rows = comments(6, 45);
    act(() => refreshQueries(list.client, eventRefreshTargets(ACCESS_CHANGE, "alice")));
    expect(rows()).toHaveLength(0);
    expect(within(panel()).getByText("Loading references…")).toBeDefined();
    expect(control(form)).toBeNull();
    expect(document.activeElement).toBe(panel());

    await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.offsets()).toEqual([0, 20, 0, 20]);
    expect(rowWords()[0]).toContain("Comment 6");
    expect(control(form)).toBeNull();
    expect(cardAt(27)?.contains(document.activeElement)).toBe(true);
    expect(document.activeElement?.getAttribute("href")).toBe(focused?.getAttribute("href") ?? "");
  });

  test(`${form.name}: a change of the reader's access after a press's failure gives the focus back to its row`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const next = reads.hold(20);
    await user.click(controlOf(form));
    await act(async () => next.reject(new Error("the pages are down")));
    await within(panel()).findByRole("button", { name: "Retry" });
    const focused = cardAt(12)?.querySelector<HTMLElement>("a[href]");
    act(() => focused?.focus());

    act(() => refreshQueries(list.client, eventRefreshTargets(ACCESS_CHANGE, "alice")));
    expect(rows()).toHaveLength(0);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(cardAt(12)?.contains(document.activeElement)).toBe(true);
    expect(document.activeElement?.getAttribute("href")).toBe(focused?.getAttribute("href") ?? "");
  });

  test(`${form.name}: a press that waits while the reader's access changes moves the focus to the first row it draws, and to no row before it`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    reads.hold(20);
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));

    const landed: Element[] = [];
    panel().addEventListener("focusin", ({ target }) => landed.push(target as Element));
    act(() => refreshQueries(list.client, eventRefreshTargets(ACCESS_CHANGE, "alice")));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    await waitFor(() => expect(cardAt(20)?.contains(document.activeElement)).toBe(true));
    expect(landed.filter((element) => element !== panel())).toEqual([
      document.activeElement as Element,
    ]);
  });

  test(`${form.name}: a change of the reader's access after a failed refresh drops the rows and the failure, and the list reads again`, async () => {
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    reads.page.mockRejectedValueOnce(new Error("the pages are down"));
    act(() => refreshQueries(list.client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 0]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(20);

    const first = reads.hold(0);
    reads.rows = comments(6, 45);
    act(() => refreshQueries(list.client, eventRefreshTargets(ACCESS_CHANGE, "alice")));
    expect(rows()).toHaveLength(0);
    expect(within(panel()).getByText("Loading references…")).toBeDefined();
    expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();

    await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
    await waitFor(() => expect(rows()).toHaveLength(20));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rowWords()[0]).toContain("Comment 6");
    expect(reads.offsets()).toEqual([0, 0, 0]);
  });

  test(`${form.name}: a press that waits while the reader's access changes keeps its rows through a failed first page, and Retry reads up to them`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    reads.hold(20);
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    const first = reads.hold(0);
    act(() => refreshQueries(list.client, eventRefreshTargets(ACCESS_CHANGE, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0]));
    await act(async () => first.reject(new Error("the pages are down")));
    await user.click(await within(panel()).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.offsets()).toEqual([0, 20, 0, 0, 20]);
    expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
  });
}

for (const form of FORMS) {
  test.each([ACCESS_CHANGE, PROJECT_ACCESS_CHANGE])(
    `${form.name}: a reader who gains a project by $type reaches every row of the list, in order`,
    async (event) => {
      const user = userEvent.setup();
      const reads = stubReads(comments(6, 45));
      const list = openList(form, reads);
      await waitFor(() => expect(control(form)).not.toBeNull());
      await waitFor(() => expect(list.client.isFetching()).toBe(0));
      expect(rowWords()[0]).toBe("Comment 6");

      reads.rows = LIST;
      act(() => refreshQueries(list.client, eventRefreshTargets(event, "alice")));
      await waitFor(() => expect(owedRefreshes(list.client) + list.client.isFetching()).toBe(0));
      await waitFor(() => expect(rowWords()[0]).toBe("Comment 1"));
      for (const drawn of [40, 45]) {
        await user.click(controlOf(form));
        await waitFor(() => expect(rows()).toHaveLength(drawn));
        await waitFor(() => expect(list.client.isFetching()).toBe(0));
      }
      expect(rowWords()).toEqual(LIST.map((_row, at) => `Comment ${at + 1}`));
      expect(control(form)).toBeNull();
    }
  );

  test(`${form.name}: an issue becomes a child while a press's page is out and the list is closed, that page fails, and the list reads from its first page when it opens`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const list = openList(form, reads);
    await waitFor(() => expect(control(form)).not.toBeNull());
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    const second = reads.hold(20);
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    list.close();

    reads.rows = [notesBlock("b1"), ...LIST];
    act(() => refreshQueries(list.client, eventRefreshTargets(NEW_CHILD, "alice")));
    await act(async () => second.reject(new Error("the pages are down")));
    await waitFor(() => expect(owedRefreshes(list.client) + list.client.isFetching()).toBe(0));
    list.open();
    await waitFor(() => expect(reads.offsets().slice(2, 3)).toEqual([0]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    await waitFor(() => expect(rowWords()[0]).toBe("Block b1"));
  });
}
