import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { inboxQuery, whoAmIQuery } from "../../api/queries";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import type { IssueTab } from "../refs/page-routes";
import { NewIssueTabs } from "./NewIssueTabs";

const { happyDOM, innerWidth } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};
afterEach(() => act(() => happyDOM.setViewport({ width: innerWidth })));

function drawRow(width: number, onSelect: (tab: IssueTab) => void = () => {}) {
  happyDOM.setViewport({ width });
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(dashboardRepliesQuery("CORE-1").queryKey, {
    as_of: "2026-10-12T00:00:00Z",
    limit: 50,
    offset: 0,
    rows: [],
    total: 0,
  });
  return render(
    <QueryClientProvider client={client}>
      <NewIssueTabs
        activeTab="spec"
        artifactCount={2}
        issueKey="CORE-1"
        onBeforeTabChange={() => {}}
        onSelect={onSelect}
        threads
      />
    </QueryClientProvider>
  );
}

const inTheRow = () =>
  screen
    .getAllByRole("tab")
    .filter((tab) => tab.closest("[inert]") === null)
    .map((tab) => tab.textContent);
const inTheMenu = async () =>
  (await screen.findAllByRole("menuitemradio")).map((item) => item.textContent);

const EIGHT = [
  "Dashboard",
  "Conversation",
  "Spec",
  "Verification",
  "Decisions",
  "Plan",
  "Threads",
  "Artifacts 2",
];
const KEPT = ["Children", "Activity", "Collaborators"];

test("above 1024 px the row's eight tabs stand in their order, and the menu keeps the three that leave the page", async () => {
  const user = userEvent.setup();
  const chosen: IssueTab[] = [];
  drawRow(1025, (tab) => chosen.push(tab));
  expect(inTheRow()).toEqual(EIGHT);
  await user.click(screen.getByRole("button", { name: "More" }));
  expect(await inTheMenu()).toEqual(KEPT);
  await user.click(screen.getByRole("menuitemradio", { name: "Activity" }));
  expect(chosen).toEqual(["activity"]);
});

test("at 1024 px one control reads the open tab and holds every tab", async () => {
  const user = userEvent.setup();
  drawRow(1024);
  expect(inTheRow()).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Spec" }));
  expect(await inTheMenu()).toEqual([...EIGHT, ...KEPT]);
});
