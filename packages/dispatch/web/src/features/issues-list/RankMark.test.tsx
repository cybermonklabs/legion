import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { realClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type ListIssuesV2Page } from "../../api/client";
import { IssuesTable } from "../project/IssuesTable";
import { KeymapProvider } from "../shell/KeymapProvider";
import fixture from "./fixtures/list-rank.json";
import { defaultListAddress, issuesListRankQueryKey, type ListAddress } from "./list-declaration";
import { readListCapture } from "./list-test-capture";
import { inListOrder } from "./list-test-order";

const restores: (() => void)[] = [];
afterEach(() => {
  act(cleanup);
  for (const restore of restores.splice(0).reverse()) restore();
  jest.restoreAllMocks();
  localStorage.clear();
});

/** Draws the Issues table over one made-up page of the fixture's keys, its rank read answered by
 *  `answer`. `client` has no retry unless a row hands it the page's own defaults
 *  (`appQueryClient`). */
async function draw(
  answer: () => Promise<unknown> = async () => fixture.answers[0],
  address: ListAddress = defaultListAddress,
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const capture = await readListCapture();
  // The made-up page in this address's own order, as the server would send it; the rank facts
  // are keyed by issue key and do not change.
  const items = inListOrder(
    fixture.page_keys[0]!.map((key) => capture.reference.find((row) => row.key === key)!),
    address
  );
  // The keys of the page the server sends, in its order.
  const keys = items.map((row) => row.key);
  const page: ListIssuesV2Page = {
    items,
    limit: 100,
    offset: 0,
    total: keys.length,
    visible_projects: ["ALPHA", "BRAVO"],
  };
  restores.push(() => client.clear());
  const ranks = spyOn(api, "readDeliveryRank").mockImplementation(answer);
  const list = spyOn(api, "listIssuesV2").mockResolvedValue(page);
  spyOn(api, "listAgents").mockResolvedValue([]);
  // happy-dom has no layout. Use the table's real 64 px estimate and a 600 px viewport,
  // as IssuesListPage.test.tsx does, so these three actual virtual rows mount.
  for (const name of ["clientHeight", "offsetHeight"] as const) {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get() {
        if (this.dataset.testid === "issues-table-scroll") return 600;
        if (name === "offsetHeight" && this.dataset.index !== undefined) return 64;
        return descriptor?.get?.call(this) ?? 0;
      },
    });
    restores.push(() => {
      if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
      else Object.defineProperty(HTMLElement.prototype, name, descriptor);
    });
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssuesTable listing={{ across: address }} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  await waitFor(() =>
    expect(view.container.querySelectorAll("[data-issue-key]")).toHaveLength(keys.length)
  );
  const row = (key: string) => {
    const found = view.container.querySelector<HTMLElement>(`[data-issue-key="${key}"]`);
    if (found === null) throw new Error(`no row for ${key}`);
    return found;
  };
  return { client, keys, list, ranks, row, view };
}

for (const address of [
  defaultListAddress,
  { ...defaultListAddress, sort: "-created", group: "project", project: ["BRAVO"] },
  { ...defaultListAddress, sort: "-updated", group: "status", status: ["todo"] },
  { ...defaultListAddress, sort: "priority", group: "priority", label: ["lantern"] },
] satisfies ListAddress[]) {
  test(`R8 drawing: server rank facts, not positions, under ${address.sort}/${address.group}`, async () => {
    const r = await draw(undefined, address);
    await waitFor(() =>
      expect(within(r.row("BRAVO-61")).getByText("Own rank")).toBeInTheDocument()
    );
    const own = within(r.row("BRAVO-61"));
    expect(own.getByRole("link", { name: "ALPHA-10" })).toHaveAttribute("href", "/issues/ALPHA-10");
    expect(own.getByRole("link", { name: "ALPHA-11" })).toHaveAttribute("href", "/issues/ALPHA-11");
    const loans = r.row("BRAVO-61").querySelector('[data-layout-group="rank-lending"]')!;
    expect(loans.children).toHaveLength(2);
    expect(loans.children[0]).toHaveTextContent("example/lower#7");
    expect(loans.children[0]).toHaveTextContent("trunk main");
    expect(loans.children[1]).toHaveTextContent("example/other#9");
    expect(loans.children[1]).toHaveTextContent("trunk release/next");
    expect(
      [...loans.querySelectorAll("time")].map((time) => time.getAttribute("datetime"))
    ).toEqual(fixture.answers[0]!.stack_lending.map((loan) => loan.pass_at));

    const inherits = within(r.row("ALPHA-1"));
    expect(inherits.getByRole("link", { name: "BRAVO-6" })).toHaveAttribute(
      "href",
      "/issues/BRAVO-6"
    );
    expect(
      [...r.row("ALPHA-1").querySelector('[data-layout-group="rank-chain"]')!.children].map(
        (link) => link.textContent
      )
    ).toEqual(["BRAVO-6 blocked_by ALPHA-81", "ALPHA-81 blocked_by ALPHA-1"]);
    expect(inherits.queryByText("Own rank")).not.toBeInTheDocument();
    expect(within(r.row("BRAVO-76")).getByText("Own rank")).toBeInTheDocument();
    expect(r.row("BRAVO-76").querySelector('[data-layout-group="rank-lending"]')).toBeNull();
    expect(r.view.container.querySelector('[data-issue-key="CHARLIE-2"]')).toBeNull();
    expect(
      [...r.view.container.querySelectorAll("[data-issue-key]")].map((row) =>
        row.getAttribute("data-issue-key")
      )
    ).toEqual(r.keys);
    expect(r.ranks).toHaveBeenCalledTimes(1);
  });
}

test("R8 drawing: pending metadata claims no own rank and offers no Retry before its answer", async () => {
  const pending = Promise.withResolvers<unknown>();
  const r = await draw(() => pending.promise);
  expect(within(r.row("BRAVO-61")).queryByText("Own rank")).not.toBeInTheDocument();
  expect(
    within(r.row("BRAVO-61")).queryByRole("button", { name: "Retry" })
  ).not.toBeInTheDocument();
  await act(async () => pending.resolve(fixture.answers[0]));
  await waitFor(() => expect(within(r.row("BRAVO-61")).getByText("Own rank")).toBeInTheDocument());
});

for (const failure of ["unread", "failed"] as const) {
  test(`R8 not-read: ${failure} shows its reason and Retry sends one new rank request, not a page read`, async () => {
    let attempts = 0;
    const r = await draw(async () => {
      attempts += 1;
      if (attempts > 1) return fixture.answers[0];
      if (failure === "unread") return fixture.unread;
      throw new ApiError(503, { code: "RANK_BUSY", error: "The rank reader is busy." });
    });
    const beforePages = r.list.mock.calls.length;
    const row = within(r.row("BRAVO-61"));
    await waitFor(() => expect(row.getByRole("status")).toHaveTextContent("Rank not read"));
    expect(row.getByRole("status")).toHaveTextContent(
      failure === "unread" ? fixture.unread.unread.reason : "The rank reader is busy."
    );
    await userEvent.setup().click(row.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(row.getByText("Own rank")).toBeInTheDocument());
    expect(r.ranks).toHaveBeenCalledTimes(2);
    expect(r.list.mock.calls).toHaveLength(beforePages);
    expect(row.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.queryAllByText("Rank not read")).toHaveLength(0);
  });
}

for (const [first, outcome] of [
  ["unread", "success"],
  ["failed", "failure"],
  ["failed", "success"],
] as const) {
  test(`R8 keyboard Retry: ${first} keeps its line and focus while held, then ${outcome} answers the Retry hand-off`, async () => {
    const retried = Promise.withResolvers<unknown>();
    let attempts = 0;
    const reason = first === "unread" ? fixture.unread.unread.reason : "The rank reader is busy.";
    const r = await draw(async () => {
      attempts += 1;
      if (attempts > 1) return retried.promise;
      if (first === "unread") return fixture.unread;
      throw new ApiError(503, { code: "RANK_BUSY", error: reason });
    });
    const element = r.row("BRAVO-61");
    const row = within(element);
    await waitFor(() => expect(row.getByRole("status")).toHaveTextContent(reason));
    const status = row.getByRole("status");
    const retry = row.getByRole("button", { name: "Retry" });
    const pages = r.list.mock.calls.length;
    const title = element.querySelector<HTMLElement>("[data-issue-link]")!;
    const titleFocus = spyOn(title, "focus");
    const user = userEvent.setup();
    try {
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(r.ranks).toHaveBeenCalledTimes(2));
      expect(row.getByRole("status")).toBe(status);
      expect(status).toHaveTextContent(reason);
      expect(row.getByRole("button", { name: "Retry" })).toBe(retry);
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(retry).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(r.ranks).toHaveBeenCalledTimes(2);

      await act(async () => {
        if (outcome === "failure")
          retried.reject(new ApiError(503, { code: "RANK_BUSY", error: "Still busy." }));
        else retried.resolve(fixture.answers[0]);
      });
      if (outcome === "failure") {
        await waitFor(() => expect(status).toHaveTextContent("Still busy."));
        expect(row.getByRole("button", { name: "Retry" })).toBe(retry);
        expect(retry).toHaveFocus();
        expect(retry).not.toHaveAttribute("aria-disabled");
      } else {
        await waitFor(() => expect(row.queryByRole("status")).toBeNull());
        await waitFor(() => expect(element).toHaveFocus());
        expect(element).toHaveAttribute("tabindex", "-1");
        expect(row.getByText("Own rank")).toBeInTheDocument();
      }
      // The Retry's own hand-off wins over the table's walk back to the title link.
      expect(titleFocus).not.toHaveBeenCalled();
      expect(r.ranks).toHaveBeenCalledTimes(2);
      expect(r.list.mock.calls).toHaveLength(pages);
    } finally {
      await act(async () => retried.resolve(fixture.answers[0]));
    }
  });
}

// The app's defaults give a failed read two quick retries, 500 ms apart (`queryRetry`); the rank
// read takes none. Its rows say so with Retry, and each press is one request.
test("R8 not-read under the app's defaults: a failed rank read is one request, and each Retry press one more", async () => {
  jest.useFakeTimers();
  try {
    const r = await draw(
      async () => {
        throw new ApiError(503, { code: "RANK_BUSY", error: "The rank reader is busy." });
      },
      defaultListAddress,
      appQueryClient()
    );
    const row = within(r.row("BRAVO-61"));
    await waitFor(() => expect(row.getByRole("status")).toHaveTextContent("Rank not read"));
    // Past both retries the app's defaults would make.
    await tick(5_000);
    expect(r.ranks).toHaveBeenCalledTimes(1);
    const pages = r.list.mock.calls.length;
    await userOnFakeClock().click(row.getByRole("button", { name: "Retry" }));
    await tick(5_000);
    expect(r.ranks).toHaveBeenCalledTimes(2);
    expect(r.list.mock.calls).toHaveLength(pages);
    expect(row.getByRole("status")).toHaveTextContent("Rank not read");
  } finally {
    realClock();
  }
});

// A rank answer changes its rows' height: a failure draws "Rank not read" with Retry, and an
// inherited rank its source and chain. Under a held drag that would move the rows dnd-kit measured
// when the drag began, so the rows keep the rank they drew until the drop.
for (const [name, land, drawn] of [
  [
    "a failure",
    (read: ReturnType<typeof Promise.withResolvers<unknown>>) =>
      read.reject(new ApiError(503, { code: "RANK_BUSY", error: "The rank reader is busy." })),
    (row: (key: string) => HTMLElement) =>
      expect(within(row("BRAVO-61")).getByRole("status")).toHaveTextContent("Rank not read"),
  ],
  [
    "an inherited chain",
    (read: ReturnType<typeof Promise.withResolvers<unknown>>) => read.resolve(fixture.answers[0]),
    (row: (key: string) => HTMLElement) =>
      expect(
        [...row("ALPHA-1").querySelector('[data-layout-group="rank-chain"]')!.children].map(
          (link) => link.textContent
        )
      ).toEqual(["BRAVO-6 blocked_by ALPHA-81", "ALPHA-81 blocked_by ALPHA-1"]),
  ],
] as const) {
  test(`R8 drag: ${name} answered under a held drag leaves every row's rank as drawn until the drop, then draws`, async () => {
    const read = Promise.withResolvers<unknown>();
    const r = await draw(() => read.promise);
    const unchanged = () => {
      for (const key of r.keys) {
        const row = within(r.row(key));
        expect(row.queryByRole("status"), `${key} draws no not-read notice`).toBeNull();
        expect(row.queryByRole("button", { name: "Retry" }), `${key} offers no Retry`).toBeNull();
        expect(row.queryByText("Own rank"), `${key} draws no own rank`).toBeNull();
      }
      expect(r.view.container.querySelector('[data-layout-group="rank-chain"]')).toBeNull();
    };
    unchanged();
    const key = r.keys[0]!;
    const user = userEvent.setup();
    try {
      // The press, and a move past the list's mouse sensor's 8 px, lift the row; the button
      // stays down.
      await user.pointer([
        { keys: "[MouseLeft>]", target: r.row(key), coords: { clientX: 10, clientY: 10 } },
        { coords: { clientX: 10, clientY: 40 } },
      ]);
      expect(document.body, "the row is lifted").toHaveTextContent(
        `Draggable item ${key} was moved over droppable area`
      );
      await act(async () => land(read));
      const rankKey = issuesListRankQueryKey(r.keys);
      await waitFor(() => expect(r.client.getQueryState(rankKey)?.fetchStatus).toBe("idle"));
      expect(r.client.getQueryState(rankKey)?.status).toBe(
        name === "a failure" ? "error" : "success"
      );
      unchanged();
      // The release drops the row where it was lifted.
      await user.pointer({ keys: "[/MouseLeft]" });
      expect(document.body).toHaveTextContent(`Draggable item ${key} was dropped`);
      await waitFor(() => drawn(r.row));
      expect(r.ranks).toHaveBeenCalledTimes(1);
    } finally {
      // dnd-kit keeps a held drag's listeners on the document past the table's unmount, and
      // after a drag ends its pointer sensor stops every click at the document for a while
      // (`AbstractPointerSensor.detach` in @dnd-kit/core). Escape ends a drag a failed assertion
      // left held; the wait then holds until a click reaches its target again, so the next
      // row's clicks reach React.
      await user.keyboard("{Escape}");
      await until("a click reaches its target past the drag's click guard", () => {
        const probe = document.createElement("button");
        let reached = false;
        probe.addEventListener("click", () => {
          reached = true;
        });
        document.body.append(probe);
        probe.click();
        probe.remove();
        return reached;
      });
    }
  });
}

test("R8 drawing: long chains reuse CappedGroup, preserve chain order and open in place", async () => {
  const links = Array.from({ length: 12 }, (_, at) => ({
    issue: `ALPHA-${at + 100}`,
    blocked_by: `ALPHA-${at + 101}`,
  }));
  const r = await draw(async () => ({
    ...fixture.answers[0],
    order: fixture.answers[0]!.order.map((entry) =>
      entry.inherits ? { ...entry, rank_chain: links } : entry
    ),
  }));
  const row = within(r.row("ALPHA-1"));
  await waitFor(() =>
    expect(row.getByRole("button", { name: "+2, show all 12 rank links" })).toBeInTheDocument()
  );
  const group = r.row("ALPHA-1").querySelector('[data-layout-group="rank-chain"]')!;
  expect(group.children).toHaveLength(11);
  await userEvent.setup().click(row.getByRole("button", { name: "+2, show all 12 rank links" }));
  expect(group.children).toHaveLength(13);
  expect(group.children[11]).toHaveTextContent("ALPHA-111 blocked_by ALPHA-112");
});
