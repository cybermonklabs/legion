import { afterEach, beforeAll, expect, setSystemTime, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { appQueryClient } from "../../__tests__/app-query-client";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { eventRefreshTargets } from "../../api/event-refresh";
import { APP_QUERY_DEFAULTS } from "../../api/query-client";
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
  FORMS,
  type Form,
  HEADER,
  ISSUE,
  LIST,
  notesBlock,
  openList,
  pagesKey,
  panel,
  type Reads,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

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
    expect(reads.count).toHaveBeenCalledTimes(2);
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
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40]));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(rowWords().filter((words) => words === "Comment 19")).toHaveLength(1);
    expect(new Set(rowWords()).size).toBe(40);

    act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
    await waitFor(() =>
      expect(rowWords().slice(0, 3)).toEqual(["Block b0", "Block b1", "Comment 1"])
    );
    expect(rows()).toHaveLength(40);
    expect(new Set(rowWords()).size).toBe(40);
    const notes = rows()[0]?.closest("[data-reference-card]");
    expect(notes?.querySelectorAll("[data-reference-rows]")).toHaveLength(2);
    expect(
      within(notes as HTMLElement).getByRole("link", { name: "Artifact · CORE-3" })
    ).toHaveAttribute("href", "/issues/CORE-3/artifacts/notes-md");
  });
}

test("the new page's Details: a press whose page repeats a row reads on to the rows it asked for, and Show more counts each row once", async () => {
  const user = userEvent.setup();
  const before = [notesBlock("b1"), ...comments(1, 44)];
  const reads = stubReads(before);
  reads.count.mockResolvedValue({ count: 45 });
  const { client } = openList(DETAILS, reads);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));

  reads.rows = [notesBlock("b0"), ...before];
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  expect(reads.offsets()).toEqual([0, 20, 40]);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(5));

  act(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]));
  await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
  expect(rows()).toHaveLength(40);
  await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(5)));
});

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

test("today's header with the application's stale time: opened again within it, it reads nothing, and opened again after it, it reads its pages and one count", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const start = Date.now();
  setSystemTime(start);
  try {
    const list = openList(HEADER, reads, appQueryClient());
    await waitFor(() => expect(rows()).toHaveLength(20));
    await user.click(controlOf(HEADER));
    await waitFor(() => expect(rows()).toHaveLength(40));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.offsets()).toEqual([0, 20]);
    expect(reads.count).toHaveBeenCalledTimes(1);

    list.close();
    setSystemTime(start + APP_QUERY_DEFAULTS.staleTime - 1000);
    list.open();
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(20);
    expect(reads.offsets()).toEqual([0, 20]);
    expect(reads.count).toHaveBeenCalledTimes(1);

    list.close();
    setSystemTime(start + APP_QUERY_DEFAULTS.staleTime + 1000);
    list.open();
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0, 20]));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(reads.count).toHaveBeenCalledTimes(2);
  } finally {
    setSystemTime();
  }
});

for (const { drawn, left, total } of [
  { drawn: 21, left: null, total: 21 },
  { drawn: 40, left: 5, total: 45 },
]) {
  test(`the new page's Details: closed with 40 of ${total} rows asked for, its pages evicted, and opened again, it reads the pages up to them and no page after`, async () => {
    const user = userEvent.setup();
    const reads = stubReads(comments(1, total));
    const list = openList(DETAILS, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    await user.click(controlOf(DETAILS));
    await waitFor(() => expect(rows()).toHaveLength(drawn));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));

    list.close();
    list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) });
    list.open();
    expect(within(panel()).getByText("Loading references…")).toBeInTheDocument();

    await waitFor(() => expect(rows()).toHaveLength(drawn));
    await waitFor(() => expect(list.client.isFetching()).toBe(0));
    expect(rows()).toHaveLength(drawn);
    expect(rowWords().at(-1)).toBe(`Comment ${drawn}`);
    expect(reads.offsets()).toEqual([0, 20, 0, 20]);
    expect(reads.count).toHaveBeenCalledTimes(2);
    if (left === null) expect(control(DETAILS)).toBeNull();
    else expect(controlOf(DETAILS).textContent).toBe(showMoreName(left));
  });
}

test("the new page's Details: closed with 40 rows asked for, its pages evicted, and closed again while the first page's read is out, opened once that page answered it reads the next page and draws 40 rows", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));

  list.close();
  list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) });
  const first = reads.hold(0);
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 0]));
  list.close();
  await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 0]);

  list.open();
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(rowWords().at(-1)).toBe("Comment 40");
  expect(reads.offsets()).toEqual([0, 20, 0, 20]);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(5));
});

test("the new page's Details: closed with 60 of 53 rows asked for and its pages evicted, then closed and opened again while the refill's read of the second page is out, it reads up to them from that read's answer", async () => {
  const user = userEvent.setup();
  const list53 = comments(1, 53);
  const reads = stubReads(list53);
  const list = openList(DETAILS, reads);
  await waitFor(() => expect(rows()).toHaveLength(20));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(40));
  await user.click(controlOf(DETAILS));
  await waitFor(() => expect(rows()).toHaveLength(53));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 40]);

  list.close();
  list.client.removeQueries({ exact: true, queryKey: pagesKey(DETAILS) });
  const second = reads.hold(20);
  list.open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 40, 0, 20]));
  list.close();
  list.open();
  await act(async () => second.resolve(referencedByPageAt(ISSUE, list53, 20)));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(rows()).toHaveLength(53);
  expect(rowWords().at(-1)).toBe("Comment 53");
  expect(reads.offsets()).toEqual([0, 20, 40, 0, 20, 40]);
  expect(control(DETAILS)).toBeNull();
});

test("the new page's Details: closed with 40 of 65 rows asked for and its pages evicted, then opened again, a press while the refill's read of the second page is out reads up to the 60 rows it asks for once that read answers", async () => {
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
  await act(async () => second.resolve(referencedByPageAt(ISSUE, list65, 20)));
  await waitFor(() => expect(rows()).toHaveLength(60));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(rowWords().at(-1)).toBe("Comment 60");
  expect(reads.offsets()).toEqual([0, 20, 0, 20, 40]);
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(5));
});

test("the new page's Details: closed with 40 rows asked for, its pages evicted, and opened again with its second page's read failing, says so with Retry in Show more's place, and Retry reads up to them and no page after", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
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
  await act(async () => second.reject(new Error("the second page is down")));
  const retry = await within(panel()).findByRole("button", { name: "Retry" });
  expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
  expect(rows()).toHaveLength(20);
  expect(control(DETAILS)).toBeNull();

  await user.click(retry);
  await waitFor(() => expect(rows()).toHaveLength(40));
  await waitFor(() => expect(list.client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20, 0, 20, 20]);
  expect(rows()).toHaveLength(40);
  expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
  expect(document.activeElement).toBe(
    rows()[20]?.closest("[data-reference-card]")?.querySelector("a[href]") ?? null
  );
  expect(controlOf(DETAILS).textContent).toBe(showMoreName(5));
});
