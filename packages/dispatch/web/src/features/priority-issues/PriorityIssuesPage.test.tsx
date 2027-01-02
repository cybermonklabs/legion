import { afterEach, expect, spyOn, test } from "bun:test";
import type { Issue } from "@legion/contracts";
import type { IssueListItemV2, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import {
  milestoneWaitCases,
  milestoneWithWaits,
  renderedMilestoneWaits,
} from "../../__tests__/milestone-wait-fixture";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { PriorityIssuesPage } from "./PriorityIssuesPage";
import { PRIORITY_ISSUE_ROW_ATTRIBUTE } from "./priority-issues-model";

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

function issue(key: string): IssueListItemV2 {
  return { closed_at: null, key, status: "in_progress", title: `Work ${key}` } as IssueListItemV2;
}

function page(keys: readonly string[], reads: MilestoneRead[] = []) {
  const issues = keys.map(issue);
  const get = spyOn(api, "get").mockResolvedValue({ items: issues, total: issues.length } as never);
  const milestones = spyOn(api, "getIssueMilestones").mockResolvedValue(reads);
  const viewer = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const patch = answerIssuePatches();
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid?.endsWith("-scroll") ? 600 : (height?.get?.call(this) ?? 0);
    },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/priority-issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <PriorityIssuesPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    for (const spy of [get, milestones, viewer]) spy.mockRestore();
    if (height) Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  });
  return { patch };
}

const shownOrder = () =>
  [...document.querySelectorAll(`[${PRIORITY_ISSUE_ROW_ATTRIBUTE}]`)].map((row) =>
    row.getAttribute(PRIORITY_ISSUE_ROW_ATTRIBUTE)
  );

async function handleOf(order: string, key: string): Promise<HTMLElement> {
  const row = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[${PRIORITY_ISSUE_ROW_ATTRIBUTE}="${key}"]`);
    if (found === null) throw new Error(`no row ${key}`);
    return found;
  });
  return within(row).getByRole("button", {
    name: `Move ${order} ${key} Work ${key}: drag it, or press the up and down arrows`,
  });
}

function dropFocusAsABrowserDoesWhenItsRowMovesBack(): void {
  act(() => (document.activeElement as HTMLElement | null)?.blur());
}

test("with a search on, Down moves an issue after the next issue shown, not the next in the whole order", async () => {
  const user = userEvent.setup();
  const { patch } = page(["CORE-101", "WEB-44", "CORE-200", "OPS-7", "CORE-88", "WEB-60"]);
  patch.mockResolvedValue({} as Issue);
  await handleOf("#1", "CORE-101");
  await user.type(screen.getByRole("searchbox", { name: "Search priority issues" }), "CORE-");
  await waitFor(() => expect(shownOrder()).toEqual(["CORE-101", "CORE-200", "CORE-88"]));

  (await handleOf("#3", "CORE-200")).focus();
  await user.keyboard("{ArrowDown}");

  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual(["CORE-200", { rank: { after: "CORE-88" } }]);
});

test("a refused move puts the order back and leaves the focus on the moved issue's handle", async () => {
  const user = userEvent.setup();
  const { patch } = page(["CORE-1", "CORE-2", "CORE-3"]);
  let refuse: (error: unknown) => void = () => undefined;
  patch.mockImplementation(
    () =>
      new Promise<Issue>((_resolve, reject) => {
        refuse = reject;
      })
  );
  (await handleOf("#1", "CORE-1")).focus();
  await user.keyboard("{ArrowDown}");

  await waitFor(() => expect(shownOrder()).toEqual(["CORE-2", "CORE-1", "CORE-3"]));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual(["CORE-1", { rank: { after: "CORE-2" } }]);
  dropFocusAsABrowserDoesWhenItsRowMovesBack();
  refuse(new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" }));

  await waitFor(() => expect(shownOrder()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  const handle = await handleOf("#1", "CORE-1");
  await waitFor(() => expect(document.activeElement).toBe(handle));
});

test.each(milestoneWaitCases)(
  "Priorities shows wait labels for $name",
  async ({ waits, labels, members }) => {
    const user = userEvent.setup();
    page(["CORE-1"], [milestoneWithWaits(waits, members)]);
    await user.click(
      await screen.findByRole("button", { name: "Show the milestones of #1 CORE-1 Work CORE-1" })
    );
    const row = await waitFor(() => {
      const found = document.querySelector('[data-priority-issue-milestone="m1"]');
      if (found === null) throw new Error("no milestone row");
      return found;
    });
    expect(renderedMilestoneWaits(row)).toEqual(labels);
    expect(row.textContent).toContain("No due day. No estimate.");
  }
);
