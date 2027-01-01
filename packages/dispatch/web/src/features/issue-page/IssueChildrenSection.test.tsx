import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import type { IssueChild, IssueDetails } from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { ChildrenTab } from "../issue/ChildrenTab";
import { buildIssuePath } from "../refs/page-routes";
import { useKeymapScope } from "../shell/keymap";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { PRESET_ORDER, type Preset } from "./page-words";
import { SHOW_MORE, showMoreName } from "./show-more-fixture";
import type { ViewSlots } from "./slots/stage";
import { AddressedStage, AppProviders, stubViewRowReads } from "./slots/stage-fixtures";

const FOLD = userPreferenceStorageKey("alice", "issue.children");
const DONE_FOLD = userPreferenceStorageKey("alice", "issue.children.done");

function StandInView(): ReactNode {
  return <div data-stand-in-view="" />;
}

const STAND_INS = Object.fromEntries(
  PRESET_ORDER.map((preset) => [preset, preset === "conversation" ? undefined : StandInView])
) as ViewSlots;

function child(key: string, partial: Partial<IssueChild> = {}): IssueChild {
  return {
    active_at: "2026-11-05T00:00:00Z",
    blockers: [],
    external_links: [],
    key,
    status: "todo",
    subtree_done: 0,
    subtree_total: 1,
    title: `The child ${key}`,
    ...partial,
  };
}

function withChildren(children: readonly IssueChild[]): IssueDetails {
  return { ...issueDetails(), children: [...children] };
}

const at: { path: string } = { path: "" };

function Where(): ReactNode {
  at.path = useLocation().pathname;
  useKeymapScope("issue");
  return null;
}

let restoreReads: () => void = () => {};

beforeEach(() => {
  window.localStorage.removeItem(FOLD);
  window.localStorage.removeItem(DONE_FOLD);
  restoreReads = stubViewRowReads();
});

afterEach(() => {
  cleanup();
  restoreReads();
  window.localStorage.removeItem(FOLD);
  window.localStorage.removeItem(DONE_FOLD);
});

function drawPage(address: string, issue: IssueDetails) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <AddressedStage held={{}} issue={issue} views={STAND_INS} />
        <Where />
      </AppProviders>
    </MemoryRouter>
  );
}

function section(): HTMLElement | null {
  return document.querySelector<HTMLElement>('[data-testid="issue-children"]');
}

async function drawnSection(): Promise<HTMLElement> {
  return waitFor(() => {
    const found = section();
    if (found === null) throw new Error("the page drew no children's section");
    return found;
  });
}

function rowKeys(): string[] {
  return [...document.querySelectorAll<HTMLElement>("[data-child-row]")].map(
    (row) => row.dataset.childRow ?? ""
  );
}

function focusedChild(): string | undefined {
  return document.activeElement?.closest<HTMLElement>("[data-child-row]")?.dataset.childRow;
}

test("a row holds every fact today's Children tab draws for the same child, and its own status, blockers and holder", async () => {
  const facts = child("CORE-2", {
    active_at: "2026-11-04T00:00:00Z",
    claim: { actor: { id: "alice", kind: "user" }, at: "2026-11-05T01:00:00Z" },
    external_links: [{ kind: "url", url: "https://docs.example.com/widgets/rollout" }],
    needs: ["CORE-9"],
    status: "in_progress",
    subtree_done: 2,
    subtree_total: 3,
    title: "Draw the children as rows",
  });
  const issue = withChildren([facts]);
  const today = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <ChildrenTab issue={issue} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const card = today.container.querySelector("li");
  if (card === null) throw new Error("today's tab drew no row");
  const todayLinks = [...card.querySelectorAll("a")].map((link) => link.getAttribute("href"));
  const todayTime = card.querySelector("time")?.textContent;
  const todayTitle = card.querySelector("a")?.textContent;
  const todayPreview = card.querySelector("a")?.getAttribute("data-dispatch-ref");
  expect(card.textContent).toContain("2/3 done");
  today.unmount();

  drawPage(presetPath(KEY, "conversation"), issue);
  const row = await waitFor(() => {
    const found = document.querySelector<HTMLElement>('[data-child-row="CORE-2"]');
    if (found === null) throw new Error("the section drew no row for CORE-2");
    return found;
  });
  const link = row.querySelector<HTMLAnchorElement>("a[data-child-link]");
  expect(link?.textContent).toBe(todayTitle ?? "");
  expect(link?.getAttribute("href")).toBe(buildIssuePath({ key: "CORE-2", kind: "issue" }));
  expect(link?.getAttribute("data-dispatch-ref")).toBe(todayPreview ?? "");
  expect(row.querySelector("[data-child-facts]")?.textContent).toContain("In progress");
  expect(within(row).getByTestId("issue-child-blocked-by").textContent).toContain("CORE-9");
  expect(row.querySelector("[data-child-holder]")).not.toBeNull();
  expect(row.querySelector("[data-child-done]")?.textContent).toBe("2 of 3 done");
  expect(row.querySelector("[data-child-active] time")?.textContent).toBe(todayTime ?? "");
  const drawnLinks = [...row.querySelectorAll("a")].map((one) => one.getAttribute("href"));
  for (const href of todayLinks) expect(drawnLinks).toContain(href);
});

test("open children stand first and the done ones under one closed row that a press opens, and the choice is kept", async () => {
  const issue = withChildren([
    child("CORE-2", { status: "done", subtree_done: 1 }),
    child("CORE-3"),
    child("CORE-4", { status: "done", subtree_done: 1 }),
    child("CORE-5", { status: "in_progress" }),
    child("CORE-6", { status: "done", subtree_done: 1 }),
  ]);
  const user = userEvent.setup();
  const page = drawPage(presetPath(KEY, "conversation"), issue);
  const drawn = await drawnSection();
  await waitFor(() => expect(rowKeys()).toEqual(["CORE-5", "CORE-3"]));
  const toggle = within(drawn).getByRole("button", { name: "3 done" });
  expect(toggle.getAttribute("aria-expanded")).toBe("false");

  await user.click(toggle);
  await waitFor(() =>
    expect(rowKeys()).toEqual(["CORE-5", "CORE-3", "CORE-2", "CORE-4", "CORE-6"])
  );
  expect(window.localStorage.getItem(DONE_FOLD)).toBe("open");

  page.unmount();
  drawPage(presetPath(KEY, "conversation"), issue);
  await waitFor(() => expect(rowKeys()).toHaveLength(5));
});

test("the open child nearest to done stands first: its own done of total, then its status in the order of work", async () => {
  drawPage(
    presetPath(KEY, "conversation"),
    withChildren([
      child("CORE-2"),
      child("CORE-3", { status: "in_progress" }),
      child("CORE-4", { subtree_done: 2, subtree_total: 4 }),
      child("CORE-5", { status: "testing", subtree_done: 1, subtree_total: 4 }),
      child("CORE-6", { status: "needs_review" }),
    ])
  );
  await drawnSection();
  await waitFor(() =>
    expect(rowKeys()).toEqual(["CORE-4", "CORE-5", "CORE-6", "CORE-3", "CORE-2"])
  );
});

test("the section draws 20 rows and a control that says how many are left, and its press draws the rest with the focus on the first new row", async () => {
  const many = Array.from({ length: 25 }, (_, index) => child(`CORE-${index + 2}`));
  const user = userEvent.setup();
  drawPage(presetPath(KEY, "conversation"), withChildren(many));
  const drawn = await drawnSection();
  await waitFor(() => expect(rowKeys()).toHaveLength(20));
  const more = within(drawn).getByRole("button", { name: SHOW_MORE });
  expect(more.textContent).toBe(showMoreName(5));
  await user.click(more);
  await waitFor(() => expect(rowKeys()).toHaveLength(25));
  await waitFor(() => expect(focusedChild()).toBe("CORE-22"));
  expect(within(drawn).queryByRole("button", { name: SHOW_MORE })).toBeNull();
});

test("folded by the reader the header keeps its bar and its two counts, and the fold is kept after a reload", async () => {
  const issue = withChildren([
    child("CORE-2", { status: "done", subtree_done: 1 }),
    child("CORE-3", { subtree_done: 1, subtree_total: 3 }),
  ]);
  const user = userEvent.setup();
  const page = drawPage(presetPath(KEY, "conversation"), issue);
  const drawn = await drawnSection();
  const header = () => drawn.querySelector("h2");
  const words = "Children 1 of 2";
  const whole = "All issues under it 2 of 4";
  await waitFor(() => expect(rowKeys()).toEqual(["CORE-3"]));
  const toggle = within(drawn).getByRole("button", { expanded: true });

  await user.click(toggle);
  await waitFor(() => expect(rowKeys()).toEqual([]));
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(header()?.textContent).toContain(words);
  expect(header()?.textContent).toContain(whole);
  expect(header()?.querySelector("[data-children-bar]")).not.toBeNull();
  expect(window.localStorage.getItem(FOLD)).toBe("folded");

  page.unmount();
  drawPage(presetPath(KEY, "conversation"), issue);
  const again = await drawnSection();
  expect(rowKeys()).toEqual([]);
  expect(again.querySelector("h2")?.textContent).toContain(whole);
});

test("the section stands on Conversation and every filter, and not on Dashboard, Threads or the documents", async () => {
  const issue = withChildren([child("CORE-2")]);
  const drawnOn: Record<string, boolean> = {};
  const presets: readonly Preset[] = PRESET_ORDER;
  for (const preset of presets) {
    const page = drawPage(presetPath(KEY, preset), issue);
    await waitFor(() =>
      expect(
        document.querySelector("[data-stand-in-view], [data-issue-body], [data-view-loading]")
      ).not.toBeNull()
    );
    drawnOn[preset] = section() !== null;
    page.unmount();
  }
  const documents = drawPage(buildIssuePath({ key: KEY, kind: "artifacts" }), issue);
  await waitFor(() =>
    expect(document.querySelector("[data-stand-in-view], [data-issue-body]")).not.toBeNull()
  );
  drawnOn.documents = section() !== null;
  documents.unmount();
  expect(drawnOn).toEqual({
    conversation: true,
    dashboard: false,
    decisions: true,
    documents: false,
    plan: true,
    spec: true,
    threads: false,
    verification: true,
  });
});

test("the children's address opens a folded section for the visit, with the focus on its first row, and keeps the fold", async () => {
  window.localStorage.setItem(FOLD, "folded");
  const issue = withChildren([child("CORE-2"), child("CORE-3")]);
  drawPage(buildIssuePath({ key: KEY, kind: "children" }), issue);
  await drawnSection();
  await waitFor(() => expect(rowKeys()).toEqual(["CORE-2", "CORE-3"]));
  await waitFor(() => expect(focusedChild()).toBe("CORE-2"));
  expect(document.activeElement?.matches("a[data-child-link]")).toBe(true);
  expect(window.localStorage.getItem(FOLD)).toBe("folded");
});

test("t h moves to the children's address with the focus on the section's first row, again after the reader moved on", async () => {
  const user = userEvent.setup();
  drawPage(presetPath(KEY, "spec"), withChildren([child("CORE-2"), child("CORE-3")]));
  await drawnSection();
  await user.keyboard("th");
  await waitFor(() => expect(at.path).toBe(buildIssuePath({ key: KEY, kind: "children" })));
  await waitFor(() => expect(focusedChild()).toBe("CORE-2"));
  await user.tab();
  await waitFor(() => expect(focusedChild()).not.toBe("CORE-2"));
  await user.keyboard("th");
  await waitFor(() => expect(focusedChild()).toBe("CORE-2"));
});

test("with only done children the children's address puts the focus on the row that holds them", async () => {
  drawPage(
    buildIssuePath({ key: KEY, kind: "children" }),
    withChildren([child("CORE-2", { status: "done", subtree_done: 1 })])
  );
  await drawnSection();
  await waitFor(() =>
    expect(document.activeElement?.matches("[data-children-done-toggle]")).toBe(true)
  );
});

test("an issue without children draws no section and t h moves nothing, and its children's address says it has none with the focus there", async () => {
  const user = userEvent.setup();
  const page = drawPage(presetPath(KEY, "spec"), withChildren([]));
  await waitFor(() => expect(document.querySelector("[data-stand-in-view]")).not.toBeNull());
  expect(section()).toBeNull();
  const before = at.path;
  await user.keyboard("th");
  expect(at.path).toBe(before);
  page.unmount();

  drawPage(buildIssuePath({ key: KEY, kind: "children" }), withChildren([]));
  const drawn = await drawnSection();
  const heading = within(drawn).getByRole("heading", { name: "No child issues" });
  await waitFor(() => expect(document.activeElement).toBe(heading));
});
