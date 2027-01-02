import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { KeymapProvider } from "../../components/KeymapProvider";
import { ThreadsControls } from "./ThreadsControls";
import type { ThreadsView } from "./threads-view";

afterEach(cleanup);

const FUTURE = { v7_relativeSplatPath: true, v7_startTransition: true } as const;

function Bar({
  start,
  tight,
}: {
  readonly start: ThreadsView;
  readonly tight: boolean;
}): ReactNode {
  const [view, setView] = useState(start);
  return (
    <MemoryRouter future={FUTURE}>
      <ThreadsControls
        closedOf={() => false}
        onNewThread={() => undefined}
        onView={setView}
        rows={[]}
        tight={tight}
        view={view}
        viewer="alice"
        waiting={undefined}
      />
    </MemoryRouter>
  );
}

function renderBar(start: ThreadsView, tight = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <Bar start={start} tight={tight} />
      </KeymapProvider>
    </QueryClientProvider>
  );
}

const PLAIN: ThreadsView = { filters: {}, q: "", section: "all", sort: "newest" };

test("by touch the slot of New thread is as high as the design's press square, so its press area stays in the Threads bar", async () => {
  renderBar(PLAIN);
  await act(async () => {});
  const slot = screen.getByRole("button", { name: "New thread" }).parentElement;
  expect(slot?.dataset.rowSlot).toBe("");
  expect(slot?.classList.contains("any-pointer-coarse:min-h-11")).toBe(true);
});

test("the Threads bar counts its narrowings on Filter with no chip line, and its panel names each value and clears them", async () => {
  const user = userEvent.setup();
  renderBar({ ...PLAIN, filters: { state: ["open"], type: ["question"] } });
  expect(screen.queryByRole("button", { name: /^Remove .+ filter$/ })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  expect(
    within(panel)
      .getAllByRole("button", { name: /^Filter by / })
      .map((row) => row.textContent)
  ).toEqual(["StateOpen", "UrgencyAny", "TypeQuestion"]);

  await user.click(within(panel).getByRole("button", { name: "Filter by urgency" }));
  const choices = within(panel).getByRole("listbox", { name: "Urgency options" });
  await user.click(within(choices).getByRole("option", { name: /^Blocking, / }));
  expect(screen.getByRole("button", { name: "Filter · 3" })).toBeInTheDocument();
  expect(within(panel).getByRole("button", { name: "Filter by urgency" })).toHaveTextContent(
    "UrgencyBlocking"
  );

  await user.click(within(panel).getByRole("button", { name: "Clear filters" }));
  expect(screen.getByRole("button", { name: "Filter" })).toBeInTheDocument();
  expect(within(panel).getByRole("button", { name: "Filter by state" })).toHaveTextContent(
    "StateAny"
  );
});

test("the Threads View menu holds Sort under List and Thread order under Threads, each a row that opens its choices", async () => {
  const user = userEvent.setup();
  renderBar(PLAIN);
  await user.click(screen.getByRole("button", { name: "View" }));
  const menu = screen.getByRole("dialog", { name: "View" });
  expect(within(menu).queryByRole("radio")).toBeNull();
  const sort = within(within(menu).getByRole("group", { name: "List" })).getByRole("button", {
    name: "Sort by",
  });
  expect(sort).toHaveTextContent("SortNewest first");
  expect(
    within(within(menu).getByRole("group", { name: "Threads" })).getByRole("button", {
      name: "Thread order",
    })
  ).toHaveTextContent(/^Thread order(Oldest|Newest) first$/);
  await user.click(sort);
  await user.click(
    within(within(menu).getByRole("listbox", { name: "Sort options" })).getByRole("option", {
      name: "Urgency",
    })
  );
  expect(sort).toHaveTextContent("SortUrgency");
  expect(within(menu).queryByRole("listbox", { name: "Sort options" })).toBeNull();
});

test("in a tight bar the Threads section switch stands in the Filter panel and counts on Filter", async () => {
  const user = userEvent.setup();
  renderBar({ ...PLAIN, section: "mine" }, true);
  await user.click(screen.getByRole("button", { name: "Filter · 1" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  const switcher = within(panel).getByRole("group", { name: "Threads section" });
  expect(within(switcher).getByRole("button", { name: "Mine" })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  expect(within(panel).getByRole("button", { name: "Filter by type" })).toHaveTextContent(
    "TypeAny"
  );
});
