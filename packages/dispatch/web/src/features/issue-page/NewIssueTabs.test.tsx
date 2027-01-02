import { afterEach, expect, test } from "bun:test";
import type {
  ArtifactBlock,
  IssueCheckResults,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import {
  artifactBlocksQuery,
  inboxQuery,
  issueCoverageQuery,
  standingResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { conversationPage, sampleNodes } from "../conversation-tree/tree-fixtures";
import type { TreeViewsDrawn } from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { Tiles } from "../dashboard/ProgressTiles";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { issue, specArtifact } from "../margin/margin-fixture";
import type { IssueTab } from "../refs/page-routes";
import { FILTER_ROW_ATTRIBUTE } from "./identity-block";
import { NewIssueTabs } from "./NewIssueTabs";
import { CONTROL_LABELS, DASHBOARD_WORDS } from "./page-words";
import { ShortcutHelpOpener } from "./shortcut-help-opener";

const { happyDOM, innerWidth } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};
afterEach(() => act(() => happyDOM.setViewport({ width: innerWidth })));

const PLAN = { ...specArtifact, id: "plan-1", primary: false, slug: "plan" };
const planned: IssueDetails = {
  ...issue,
  artifact_count: 2,
  artifacts: [specArtifact, PLAN],
  plan_artifact_id: PLAN.id,
};
const block = (id: string, type: string) => ({ id, type }) as unknown as ArtifactBlock;

const COVERAGE = {
  requirements: Array.from({ length: 10 }, (_, index) => ({ block_id: `r-${index}` })),
} as unknown as IssueCoverage;
const RESULTS = {
  checks: Array.from({ length: 20 }, (_, index) => ({ id: `c-${index}` })),
} as unknown as IssueCheckResults;

function IssueScope() {
  useKeymapScope("issue");
  return null;
}

function drawRow(
  width: number,
  {
    activeTab = "spec",
    at = `/issues/CORE-1/${activeTab}`,
    onSelect = () => {},
    openKeys,
    tree = true,
    views = "tree",
  }: {
    activeTab?: IssueTab;
    at?: string;
    onSelect?: (tab: IssueTab) => void;
    openKeys?: () => void;
    tree?: boolean;
    views?: TreeViewsDrawn;
  } = {}
) {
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
  client.setQueryData(conversationTreeQuery("CORE-1").queryKey, {
    pageParams: [null],
    pages: [conversationPage(sampleNodes())],
  });
  client.setQueryData(issueCoverageQuery("CORE-1").queryKey, COVERAGE);
  client.setQueryData(standingResultsQuery("CORE-1", false).queryKey, RESULTS);
  client.setQueryData(issueDecisionsQuery("CORE-1", true).queryKey, {
    entries: Array.from({ length: 4 }, (_, index) => ({ ref: `d-${index}` })),
  } as unknown as IssueDecisions);
  client.setQueryData(artifactBlocksQuery(PLAN.id).queryKey, [
    block("p-1", "plan_task"),
    block("p-2", "paragraph"),
    block("p-3", "plan_task"),
  ]);
  return render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ShortcutHelpOpener.Provider value={openKeys}>
            <IssueScope />
            <button type="button">Outside</button>
            <NewIssueTabs
              activeTab={activeTab}
              issue={planned}
              onBeforeTabChange={() => {}}
              onSelect={onSelect}
              page={{
                asked: undefined,
                threads: true,
                tree,
                views,
                works: true,
                written: views !== "tree",
              }}
            />
            <div role="tabpanel">
              <a href="#row">A row</a>
              <textarea aria-label="Words" />
            </div>
            <Tiles
              asks={[]}
              coverage={COVERAGE}
              issue={planned}
              results={RESULTS}
              viewer="alice"
              views={views}
            />
          </ShortcutHelpOpener.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const inTheRow = () =>
  screen
    .getAllByRole("tab")
    .filter((tab) => tab.closest("[inert]") === null)
    .map((tab) => tab.textContent?.trim());
const inTheMenu = async () =>
  (await screen.findAllByRole("menuitemradio")).map((item) => item.textContent?.trim());

const EIGHT = [
  "Dashboard",
  "Conversation",
  "Spec 3",
  "Verification 2",
  "Decisions 4",
  "Plan 2",
  "Threads",
  "Artifacts 2",
];

test("above 1024 px the row's eight tabs stand in their order, and neither Activity nor Collaborators is a tab", () => {
  drawRow(1025);
  expect(inTheRow()).toEqual(EIGHT);
  expect(screen.getByRole("button", { name: "More" }).closest("[inert]")).not.toBeNull();
  expect(screen.queryByRole("tab", { name: "Activity" })).toBeNull();
  expect(screen.queryByRole("tab", { name: "Collaborators" })).toBeNull();
});

test("at 1024 px one control reads the open tab and holds every tab", async () => {
  const user = userEvent.setup();
  drawRow(1024);
  expect(inTheRow()).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Spec 3" }));
  expect(await inTheMenu()).toEqual(EIGHT);
});

test.each([
  ["the tree", "tree", ["Spec 3", "Verification 2"], ["3", "2"]],
  ["the written documents", "today", ["Spec 10", "Verification 20"], ["10", "20"]],
  ["both", "both", ["Spec 13", "Verification 22"], ["13", "22"]],
  ["a view it does not know yet", "wait", ["Spec", "Verification"], ["0", "0"]],
] as const)(
  "Spec and Verification, and Dashboard's tiles of them, count the entries of %s",
  (_, views, counted, whole) => {
    drawRow(1025, { views });
    expect(inTheRow().slice(2, 4)).toEqual([...counted]);
    const { met, passed } = DASHBOARD_WORDS.tiles;
    expect(
      [met, passed].map((name) => screen.getByRole("meter", { name }).getAttribute("aria-valuemax"))
    ).toEqual([...whole]);
  }
);

test("under 1024 px the row offers the conversation's list on the conversation and the views drawn from it", () => {
  const offered = (width: number, activeTab: IssueTab, tree = true) => {
    const view = drawRow(width, { activeTab, tree });
    const offers = screen.queryByRole("button", { name: "Outline" }) !== null;
    view.unmount();
    return offers;
  };
  const tabs = [
    "dashboard",
    "conversation",
    "spec",
    "verification",
    "decisions",
    "plan",
    "graph",
  ] as const;
  const others = ["threads", "artifacts"] as const;
  expect(tabs.filter((tab) => offered(1023, tab))).toEqual(tabs.slice(1));
  expect(others.filter((tab) => offered(1023, tab))).toEqual([]);
  expect(offered(1024, "conversation")).toBe(false);
  expect(offered(1023, "conversation", false)).toBe(false);
});

test.each([
  { activeTab: "spec", to: "conversation" },
  { activeTab: "verification", to: "conversation" },
  { activeTab: "decisions", to: "conversation" },
  { activeTab: "plan", to: "conversation" },
  { activeTab: "artifacts", at: "/issues/CORE-1/artifacts/notes", to: "artifacts" },
  { activeTab: "artifacts", to: undefined },
  { activeTab: "conversation", to: undefined },
  { activeTab: "dashboard", to: undefined },
  { activeTab: "threads", to: undefined },
] as { activeTab: IssueTab; at?: string; to?: IssueTab }[])(
  "Escape on $activeTab ($at) leads to $to, and not from a box of words or from outside the panel",
  async ({ activeTab, at, to }) => {
    const user = userEvent.setup();
    const chosen: IssueTab[] = [];
    drawRow(1280, { activeTab, at, onSelect: (tab) => chosen.push(tab) });
    for (const held of [
      screen.getByRole("textbox", { name: "Words" }),
      screen.getByRole("button", { name: "Outside" }),
    ]) {
      held.focus();
      await user.keyboard("{Escape}");
    }
    expect(chosen).toEqual([]);

    const leads = to === undefined ? [] : [to];
    const row = screen.getByRole("link", { name: "A row" });
    row.focus();
    await user.keyboard("{Escape}");
    expect(chosen).toEqual(leads);
    row.blur();
    await user.keyboard("{Escape}");
    expect(chosen).toEqual([...leads, ...leads]);
  }
);

test("above 1024 px the row ends in Keys, which opens the list of keys, and at 1024 px the row draws none", async () => {
  const user = userEvent.setup();
  const opened: string[] = [];
  const { unmount } = drawRow(1440, { openKeys: () => opened.push("keys") });
  const row = screen.getByTestId("issue-tabs");
  expect(row.hasAttribute(FILTER_ROW_ATTRIBUTE)).toBe(true);
  await user.click(screen.getByRole("button", { name: CONTROL_LABELS.keys }));
  expect(opened).toEqual(["keys"]);
  unmount();

  drawRow(1024, { openKeys: () => opened.push("keys") });
  expect(screen.getByTestId("issue-tabs").hasAttribute(FILTER_ROW_ATTRIBUTE)).toBe(true);
  expect(screen.queryByRole("button", { name: CONTROL_LABELS.keys })).toBeNull();
});
