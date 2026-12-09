import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api, type ListIssuesV2Page } from "../../api/client";
import { IssuesTable } from "../project/IssuesTable";
import { KeymapProvider } from "../shell/KeymapProvider";
import fixture from "./fixtures/list-rank.json";
import { defaultListAddress, type ListAddress } from "./list-declaration";
import { readListCapture } from "./list-test-capture";
import { inListOrder } from "./list-test-order";

const restores: (() => void)[] = [];
afterEach(() => {
  act(cleanup);
  for (const restore of restores.splice(0).reverse()) restore();
  jest.restoreAllMocks();
  localStorage.clear();
});

async function draw(
  answer: () => Promise<unknown> = async () => fixture.answers[0],
  address: ListAddress = defaultListAddress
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
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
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
