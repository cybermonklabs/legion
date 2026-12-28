import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { eventRefreshTargets } from "../../api/event-refresh";
import { removeReaderReads } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  CITATION,
  closeList,
  comments,
  control,
  controlOf,
  DETAILS,
  ISSUE,
  LIST,
  notesBlock,
  openList,
  pagesKey,
  panel,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";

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

test("the new page's Details: a press over held rows while a refresh reads the held pages again draws them and joins that read, whose failure says so with Retry in Show more's place, and Retry reads the pages again", async () => {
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
  const retry = await within(panel()).findByRole("button", { name: "Retry" });
  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  expect(control(DETAILS)).toBeNull();
  expect(rows()).toHaveLength(40);

  await user.click(retry);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(6)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([...offsets, 0, 0, 20, 40]);
  expect(rowWords()[0]).toBe("Block b0");
  expect(rows()).toHaveLength(40);
  expect(within(panel()).queryByText("Referenced by unavailable.")).toBeNull();
});
