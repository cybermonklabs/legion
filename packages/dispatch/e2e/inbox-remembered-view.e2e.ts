/** @stack real the browser reloads the server-backed Inbox and follows links across routes and tabs. */
import { INBOX_DISMISSED_PAGE } from "@legion/contracts";
import type { Page } from "@playwright/test";

import { openAgents, setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  devSignInPath,
  dismissInbox,
  patchIssue,
  resolveAsk,
} from "./api";
import { barAction, openFilterPanel, shutDisplayMenu } from "./filters";
import {
  clearAssigneeFilter,
  closeAssigneeFilter,
  doneControl,
  hidePhoneOptions,
  inboxSearchBox,
  openFilterFields,
  pressDone,
  showPhoneOptions,
} from "./inbox-filter";
import { inboxRow } from "./inbox-pane";
import {
  asSession,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { chooseView, drawnIds, openField } from "./inbox-view";
import { pressOnceTheShellListens } from "./keyboard";
import { inboxRead } from "./pick-writes";
import { expect, test } from "./test";
import { asUser } from "./users";

function viewOf(page: Page) {
  const params = new URL(page.url()).searchParams;
  return {
    assignee: params.get("assignee"),
    group: params.get("group"),
    sort: params.get("sort"),
    urgency: params.get("urgency"),
  };
}

// SLOW(>=2s): set a real view, leave by two routes, reload and check it in a second tab.
test("the Inbox restores its chosen view on reload and navigation until Clear filters", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Check the replay" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(
    issue.key,
    { question: "Replay the mirror?", urgency: "high" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Rotate the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    const filter = await openFilterPanel(page);
    await filter.getByRole("button", { name: /^Filter by urgency/ }).click();
    const urgencies = page.getByRole("listbox", { name: "Urgency options" });
    await urgencies.getByRole("option", { name: /^High(?:,|$)/ }).click();
    await page.keyboard.press("Escape");
    await expect(urgencies).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(filter).toHaveCount(0);
    await chooseView(page, "Sort by", "urgency");
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    const remembered = { assignee: "everyone", group: "project", sort: "urgency", urgency: "high" };
    await expect.poll(() => viewOf(page)).toEqual(remembered);
    await expect(inboxRow(page, high.id)).toBeVisible();
    await expect(inboxRow(page, high.id)).toHaveAttribute("data-inbox-group", "KEEP");
    await expect(inboxRow(page, low.id)).toHaveCount(0);

    await openAgents(page);
    const sidebar = page.getByRole("navigation", { name: "Navigation" });
    await sidebar.getByRole("link", { name: /^Inbox/ }).click();
    await expect.poll(() => viewOf(page)).toEqual(remembered);

    await page.evaluate(() => history.replaceState(history.state, "", "/"));
    await page.reload();
    await expect.poll(() => viewOf(page)).toEqual(remembered);
    const other = await context.newPage();
    await other.goto("/");
    await expect.poll(() => viewOf(other)).toEqual(remembered);
    await expect(inboxRow(other, high.id)).toHaveAttribute("data-inbox-group", "KEEP");
    await other.goto("/?urgency=low&assignee=everyone");
    await expect
      .poll(() => viewOf(other))
      .toEqual({
        assignee: "everyone",
        group: null,
        sort: null,
        urgency: "low",
      });
    await expect(inboxRow(other, low.id)).toBeVisible();
    await expect(inboxRow(other, high.id)).toHaveCount(0);
    await other.goto("/");
    await expect.poll(() => viewOf(other)).toEqual(remembered);
    await other.close();

    await openAgents(page);
    const agentsAddress = page.url();
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { exact: true, name: "Inbox" });
    await expect(drawer.locator(`[data-inbox-row="${high.id}"]`)).toHaveAttribute(
      "data-inbox-group",
      "KEEP"
    );
    await expect(drawer.locator(`[data-inbox-row="${low.id}"]`)).toHaveCount(0);
    await expect(page).toHaveURL(agentsAddress);
    await drawer.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(drawer).toHaveCount(0);
    await pressOnceTheShellListens(page, "g");
    await page.keyboard.press("i");
    await expect.poll(() => viewOf(page)).toEqual(remembered);
    await page.getByRole("button", { name: /^Blocked on you/ }).click();
    await expect.poll(() => new URL(page.url()).searchParams.get("section")).toBe("needs-you");
    await chooseView(page, "Group by", "none");
    await shutDisplayMenu(page);
    await page.getByRole("button", { exact: true, name: "All" }).click();
    await expect.poll(() => viewOf(page)).toEqual({ ...remembered, group: "none" });
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);

    await page.goto("/?urgency=low");
    await (await barAction(page, "Clear filters")).click();
    await page.goto("/");
    await expect
      .poll(() => viewOf(page))
      .toEqual({
        assignee: null,
        group: "project",
        sort: "urgency",
        urgency: null,
      });
    await page.goto("/?urgency=low&group=project&sort=urgency");
    await (await barAction(page, "Clear filters")).click();
    const cleared = { assignee: null, group: "project", sort: "urgency", urgency: null };
    await expect.poll(() => viewOf(page)).toEqual(cleared);
    await page.goto("/");
    await expect.poll(() => viewOf(page)).toEqual(cleared);
    await expect(page.getByRole("button", { name: /^Remove .* filter$/ })).toHaveCount(0);
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);
    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    await expect(drawer.locator(`[data-inbox-row="${low.id}"]`)).toHaveAttribute(
      "data-inbox-group",
      "KEEP"
    );
    await chooseView(page, "Group by", "priority");
    await shutDisplayMenu(page, drawer);
    await drawer.getByRole("button", { exact: true, name: "Close" }).click();
    await pressOnceTheShellListens(page, "g");
    await page.keyboard.press("i");
    await expect.poll(() => viewOf(page)).toEqual({ ...cleared, group: null });
    await expect(inboxRow(page, high.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);
    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    await expect(drawer.locator(`[data-inbox-row="${low.id}"]`)).toHaveAttribute(
      "data-inbox-group",
      "P0"
    );
  } finally {
    await context.close();
  }
});

async function switchLogin(page: Page, login: string, next: string): Promise<void> {
  const signIn = page.getByRole("link", { name: "Sign in with Google" });
  await page.getByRole("button", { exact: true, name: "Sign out" }).click();
  await expect(signIn).toBeVisible();
  const destination = await signIn.getAttribute("href");
  expect(new URL(destination ?? "", page.url()).searchParams.get("next")).toBe(next);
  await page.route(
    "**/auth/start?*",
    async (route) => {
      const start = new URL(route.request().url());
      const dev = new URL(devSignInPath(login), start);
      dev.searchParams.set("next", start.searchParams.get("next") ?? "/");
      await route.fulfill({ headers: { location: dev.href }, status: 302 });
    },
    { times: 1 }
  );
  await signIn.click();
  await expect(page.getByRole("link", { exact: true, name: login })).toBeVisible();
}

// SLOW(>=2s): switch real accounts in one browser, then open the same account in a fresh browser.
test("the remembered Inbox view stays with its login in the same browser", async ({ browser }) => {
  const viewport = { width: 1440, height: 900 };
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's only issue" });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = await createAsk(issue.key, { question: "Is the mirror ready?" }, asSession());
  const browserWithView = await asUser(browser, "alice", { viewport });
  const freshBrowser = await browser.newContext({ viewport });
  try {
    await browserWithView.addInitScript(observeSignOutChannel);
    const page = await browserWithView.newPage();
    reportSignOutChannel(page, "remembered-login-main");
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page).group).toBe("project");
    await page.goto("/");
    await expect.poll(() => viewOf(page).group).toBe("project");
    const sibling = await browserWithView.newPage();
    reportSignOutChannel(sibling, "remembered-login-sibling");
    await sibling.goto("/");
    await expect.poll(() => viewOf(sibling).group).toBe("project");
    await expect.poll(() => new URL(sibling.url()).searchParams.get("item")).toBe(ask.id);
    await switchLogin(page, "bob", "/");
    await expect(page.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
    expect(viewOf(page).group).toBeNull();
    await expect(sibling.getByRole("link", { exact: true, name: "bob" })).toBeVisible();
    await expect.poll(() => viewOf(sibling).group).toBeNull();
    await expect.poll(() => new URL(sibling.url()).searchParams.get("item")).toBeNull();
    await chooseView(page, "Group by", "none");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page).group).toBe("none");
    await switchLogin(page, "alice", "/");
    await expect.poll(() => viewOf(page).group).toBe("project");
    await expect(sibling.getByRole("link", { exact: true, name: "alice" })).toBeVisible();
    await expect.poll(() => viewOf(sibling).group).toBe("project");
    await sibling.close();

    const shared = "/?urgency=low";
    await page.goto(shared);
    await expect.poll(() => viewOf(page).urgency).toBe("low");
    await switchLogin(page, "bob", shared);
    await expect(page).toHaveURL(shared);
    await page.goto("/");
    await expect.poll(() => viewOf(page).group).toBe("none");

    const freshPage = await freshBrowser.newPage();
    await freshPage.goto(devSignInPath("bob"));
    await expect(freshPage.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
    expect(viewOf(freshPage).group).toBeNull();
  } finally {
    await browserWithView.close();
    await freshBrowser.close();
  }
});

// SLOW(>=2s): enter a temporary view by address, choose All, then sign out through the sidebar.
test("leaving a shared Blocked on you view keeps restored filters private to the reader", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    await expect.poll(() => viewOf(page).assignee).toBe("everyone");
    await page.goto("/?section=needs-you&group=project");
    await page.getByRole("button", { exact: true, name: "All" }).click();
    await expect.poll(() => viewOf(page).assignee).toBe("everyone");
    await switchLogin(page, "bob", "/?group=project");
    await expect(page.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
    expect(viewOf(page).assignee).toBeNull();
    expect(viewOf(page).group).toBe("project");
  } finally {
    await context.close();
  }
});

function observeSignOutChannel(): void {
  const channelName = "dispatch-sign-in";
  const label = "census-sign-out-phase";
  const NativeChannel = window.BroadcastChannel;
  const relevant = ["hello", "here", "gone", "ask", "answer"] as const;
  const report = (phase: string, details: Record<string, unknown> = {}) => {
    console.info(
      label,
      JSON.stringify({
        phase,
        time: performance.timeOrigin + performance.now(),
        document: performance.timeOrigin,
        visibility: document.visibilityState,
        ...details,
      })
    );
  };
  const record = (direction: string, data: unknown) => {
    if (typeof data !== "object" || data === null) return;
    for (const field of relevant) {
      const value: unknown = Reflect.get(data, field);
      if (value !== true && typeof value !== "string") continue;
      report(direction, { field, peer: Reflect.get(data, "tab"), value });
      return;
    }
    const peer: unknown = Reflect.get(data, "tab");
    if (typeof peer === "string") report(direction, { field: "other", peer });
  };
  class ObservedChannel extends NativeChannel {
    constructor(name: string) {
      super(name);
      if (name === channelName) {
        report("open");
        this.addEventListener("message", (event: MessageEvent<unknown>) =>
          record("receive", event.data)
        );
      }
    }

    override postMessage(message: unknown): void {
      if (this.name === channelName) record("send", message);
      super.postMessage(message);
    }
  }
  window.BroadcastChannel = ObservedChannel;
  document.addEventListener("visibilitychange", () => report("visibility"));
  window.addEventListener("pagehide", (event) =>
    report("pagehide", { persisted: event.persisted })
  );
  window.addEventListener("pageshow", (event) =>
    report("pageshow", { persisted: event.persisted })
  );
  new PerformanceObserver((list) => {
    for (const task of list.getEntries()) {
      report("longtask", {
        start: performance.timeOrigin + task.startTime,
        duration: task.duration,
      });
    }
  }).observe({ type: "longtask", buffered: true });
  if (PerformanceObserver.supportedEntryTypes.includes("long-animation-frame")) {
    interface ScriptWork extends PerformanceEntry {
      readonly sourceURL: string;
      readonly sourceFunctionName: string;
      readonly forcedStyleAndLayoutDuration: number;
    }
    interface FrameWork extends PerformanceEntry {
      readonly blockingDuration: number;
      readonly scripts: readonly ScriptWork[];
    }
    new PerformanceObserver((list) => {
      for (const frame of list.getEntries() as FrameWork[]) {
        report("slow-frame", {
          start: performance.timeOrigin + frame.startTime,
          duration: frame.duration,
          blocking: frame.blockingDuration,
          scripts: frame.scripts.map((script) => ({
            path: script.sourceURL === "" ? "" : new URL(script.sourceURL, location.href).pathname,
            name: script.sourceFunctionName,
            duration: script.duration,
            layout: script.forcedStyleAndLayoutDuration,
          })),
        });
      }
    }).observe({ type: "long-animation-frame", buffered: true });
  }
  const paint = new MutationObserver(() => {
    if (document.querySelector('[data-testid="inbox-pane"] [data-ask-card]') === null) return;
    paint.disconnect();
    requestAnimationFrame(() => report("first-item-card-frame"));
  });
  paint.observe(document, {
    attributeFilter: ["data-ask-card", "data-testid"],
    childList: true,
    subtree: true,
  });
}

function reportSignOutChannel(page: Page, tab: string): void {
  const prefix = "census-sign-out-phase ";
  page.on("console", (message) => {
    const text = message.text();
    if (text.startsWith(prefix)) {
      process.stdout.write(`${prefix}${tab} ${text.slice(prefix.length)}\n`);
    }
  });
}

// SLOW(>=2s): leave Alice's automatically opened item in one tab while signing in as Bob in another.
test("a bare Inbox with an automatic item restores the other login's saved view", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's only issue" });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = await createAsk(issue.key, { question: "Is the mirror ready?" }, asSession());
  const context = await asUser(browser, "bob", { viewport: { height: 900, width: 1440 } });
  try {
    await context.addInitScript(observeSignOutChannel);
    const signInTab = await context.newPage();
    reportSignOutChannel(signInTab, "sign-in");
    await signInTab.goto("/");
    await chooseView(signInTab, "Group by", "none");
    await shutDisplayMenu(signInTab);
    await expect.poll(() => viewOf(signInTab).group).toBe("none");
    await switchLogin(signInTab, "alice", "/");

    const inbox = await context.newPage();
    reportSignOutChannel(inbox, "inbox");
    await inbox.goto("/");
    await expect.poll(() => new URL(inbox.url()).searchParams.get("item")).toBe(ask.id);
    expect(viewOf(inbox).group).toBeNull();

    await switchLogin(signInTab, "bob", "/");
    await expect(inbox.getByRole("link", { exact: true, name: "bob" })).toBeVisible();
    await expect.poll(() => viewOf(inbox).group).toBe("none");
    await expect.poll(() => new URL(inbox.url()).searchParams.get("item")).toBeNull();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): exercise automatic selection and the sign-in destination with a real saved view.
test("an explicit default Inbox link survives automatic selection and the next login", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's open issue" });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = await createAsk(issue.key, { question: "Is the mirror ready?" }, asSession());
  const browserWithView = await asUser(browser, "bob", {
    viewport: { width: 1440, height: 900 },
  });
  try {
    const page = await browserWithView.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await chooseView(page, "Sort by", "urgency");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });
    await switchLogin(page, "alice", "/");

    const shared = "/?sort=newest&group=priority";
    await page.goto(shared);
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(ask.id);
    await switchLogin(page, "bob", shared);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "priority", sort: "newest" });
    expect(new URL(page.url()).searchParams.get("item")).toBeNull();
    await page.goto("/");
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });
  } finally {
    await browserWithView.close();
  }
});

// SLOW(>=2s): give newest and urgency sort opposite row orders, then clear a shared filter.
test("Clear filters preserves the group and sort displayed by a shared Inbox link", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Replay order" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(
    issue.key,
    { question: "Check the mirror?", urgency: "high" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Check the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1024, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await chooseView(page, "Sort by", "urgency");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);

    await page.goto("/?urgency=low");
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect(inboxRow(page, high.id)).toHaveCount(0);
    await (await barAction(page, "Clear filters")).click();
    await expect(inboxRow(page, high.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => drawnIds(page)).toEqual([low.id, high.id]);
    await expect(page.getByRole("button", { name: /^Remove .* filter$/ })).toHaveCount(0);
    await page.goto("/");
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "KEEP");
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): below the split no row is picked, so only the filter keeps the shared address.
test("removing a shared Inbox link's last chip does not bring the saved view back", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const own = await createIssue({ project: "KEEP", title: "Alice's replay" });
  await patchIssue(own.key, { assignee: "alice", priority: 0 });
  const other = await createIssue({ project: "KEEP", title: "Bob's replay" });
  await patchIssue(other.key, { assignee: "bob", priority: 0 });
  const mine = await createAsk(
    own.key,
    { question: "Check the mirror?", urgency: "low" },
    asSession()
  );
  const theirs = await createAsk(
    other.key,
    { question: "Check the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1000, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    await expect(inboxRow(page, theirs.id)).toHaveAttribute("data-inbox-group", "KEEP");

    const links = ["/?urgency=low", "/?assignee=alice", `/?agent=${THREAD_SESSION.session_id}`];
    for (const link of links) {
      await page.goto(link);
      await expect(inboxRow(page, mine.id)).toHaveAttribute("data-inbox-group", "P0");
      const panel = await openFilterFields(page);
      const chip = panel.getByRole("button", { name: /^Remove .* filter$/ });
      await chip.click();
      await expect(chip).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(panel).toHaveCount(0);
      await hidePhoneOptions(page);
      await expect(inboxRow(page, mine.id)).toHaveAttribute("data-inbox-group", "P0");
      await expect(inboxRow(page, theirs.id)).toHaveCount(0);
    }
    await page.goto("/");
    await expect(inboxRow(page, mine.id)).toHaveAttribute("data-inbox-group", "KEEP");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): save an order and a grouping, then leave a section link and a search link.
test("All and an emptied search keep the order and grouping a shared Inbox link shows", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Replay order" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(
    issue.key,
    { question: "Check the mirror?", urgency: "high" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Check the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1000, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await chooseView(page, "Sort by", "urgency");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);

    await page.goto("/?section=needs-you");
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "P0");
    await showPhoneOptions(page);
    await page.getByRole("button", { exact: true, name: "All" }).click();
    await expect.poll(() => new URL(page.url()).searchParams.get("section")).toBeNull();
    await hidePhoneOptions(page);
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => drawnIds(page)).toEqual([low.id, high.id]);

    await page.goto("/?q=records");
    await expect(inboxRow(page, high.id)).toHaveCount(0);
    await inboxSearchBox(page).fill("");
    await expect(inboxRow(page, high.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => drawnIds(page)).toEqual([low.id, high.id]);

    await page.goto("/");
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "KEEP");
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): remove an explicitly opened question from another client before changing logins.
test("a passive Inbox neighbor does not become the next login's explicit item", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's work" });
  await patchIssue(issue.key, { assignee: "alice" });
  const first = await createAsk(issue.key, { question: "Is the first mirror ready?" }, asSession());
  const second = await createAsk(
    issue.key,
    { question: "Is the second mirror ready?" },
    asSession()
  );
  const context = await asUser(browser, "bob", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page).group).toBe("project");
    await switchLogin(page, "alice", "/");
    await page.goto(`/?item=${encodeURIComponent(first.id)}`);
    await expect(inboxRow(page, first.id)).toHaveAttribute("aria-current", "true");
    await resolveAsk(
      first.id,
      { kind: "retracted", reason: "Replaced by the second question." },
      asSession()
    );
    await expect(inboxRow(page, first.id)).toHaveCount(0);
    await expect(inboxRow(page, second.id)).toHaveAttribute("aria-current", "true");
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(second.id);
    await switchLogin(page, "bob", "/");
    await expect.poll(() => viewOf(page).group).toBe("project");
    expect(new URL(page.url()).searchParams.get("item")).toBeNull();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): select a real row from an explicit Inbox address and follow the sign-in destination.
test("an explicit show=inbox survives automatic selection and the next login", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's work" });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = await createAsk(issue.key, { question: "Is the mirror ready?" }, asSession());
  const context = await asUser(browser, "bob", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page).group).toBe("project");
    await switchLogin(page, "alice", "/");
    await page.goto("/?show=inbox");
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(ask.id);
    await switchLogin(page, "bob", "/?show=inbox");
    await expect(page.getByRole("searchbox", { name: "Search asks" })).toBeVisible();
    expect(viewOf(page).group).toBeNull();
    await page.goto("/");
    await expect.poll(() => viewOf(page).group).toBe("project");
  } finally {
    await context.close();
  }
});

test("a filtered Done whose answers read failed shows that failure and does not say that nothing matches", async ({
  browser,
}) => {
  await createProject({ key: "KEEP", name: "Remembered view" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.route("**/api/v1/me/answers**", (route) =>
      route.fulfill({ json: { code: "TEST_REFUSED" }, status: 403 })
    );
    await page.goto("/?show=done&project=KEEP");
    await expect(page.getByRole("alert")).toContainText("Could not load your answers");
    await expect(page.getByText("Nothing matches these filters")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a Done whose answers read failed offers Retry, and Retry from the keyboard reads them again and lands the focus on New message", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    let refuse = true;
    await page.route("**/api/v1/me/answers**", (route) =>
      refuse ? route.fulfill({ json: { code: "TEST_REFUSED" }, status: 403 }) : route.fallback()
    );
    await page.goto("/?show=done");
    const failure = page.getByRole("alert").filter({ hasText: "Could not load your answers" });
    const retry = failure.getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible();
    refuse = false;
    const reread = page.waitForResponse(
      (response) => response.url().includes("/api/v1/me/answers") && response.ok()
    );
    await retry.focus();
    await page.keyboard.press("Enter");
    await reread;
    await expect(failure).toHaveCount(0);
    await expect(page.getByRole("button", { name: "New message" })).toBeFocused();
  } finally {
    await context.close();
  }
});

const PROJECT_ROWS_FAILED = "Could not load every row, so a project may be missing.";

// SLOW(>=2s): seed two threads, refuse the replies refresh a dismissal starts, then search projects.
test("after a refused refresh of the replies, the Project list says its rows did not all load, not that no project matches", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "REVD", name: "Review" });
  const kept = await createIssue({ project: "CORE", title: "Mirror retries" });
  const dismissed = await createIssue({ project: "CORE", title: "Mirror cleanup" });
  await seedCommentThread(kept.key, "Which mirror first?", "The east one.");
  await seedCommentThread(dismissed.key, "Clean the old mirror?", "Done.");
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    let refuse = false;
    await page.route(inboxRead, (route) =>
      refuse ? route.fulfill({ json: { code: "TEST_REFUSED" }, status: 403 }) : route.fallback()
    );
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    refuse = true;
    const review = await createIssue({ project: "REVD", title: "Review queue" });
    await seedCommentThread(review.key, "Who reviews next?", "Bob does.");
    await rows.last().getByRole("checkbox").check();
    await page
      .getByRole("toolbar", { name: "Selected rows" })
      .getByRole("button", { name: "Dismiss selected threads" })
      .click();
    await expect(
      page.getByRole("alert").filter({ hasText: "Could not load your replies." })
    ).toHaveCount(1);
    const options = await openField(page, "project");
    await page.getByRole("combobox", { name: "Search project" }).fill("REVD");
    await expect(options.getByRole("option")).toHaveCount(0);
    await expect(page.getByText(PROJECT_ROWS_FAILED)).toBeVisible();
    await expect(page.getByText("No matching project.", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): empty a search link's box beside the split's automatic row, then narrow the window.
test("an emptied search keeps the shown view after the split's automatic row goes", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Replay order" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(
    issue.key,
    { question: "Check the mirror?", urgency: "high" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Check the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await chooseView(page, "Sort by", "urgency");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });

    await page.goto("/?q=records");
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(low.id);
    await inboxSearchBox(page).fill("");
    await expect(inboxRow(page, high.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(low.id);
    await page.setViewportSize({ width: 1000, height: 900 });
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBeNull();
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "P0");
    await expect.poll(() => drawnIds(page)).toEqual([low.id, high.id]);
    expect(viewOf(page)).toMatchObject({ group: null, sort: null });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seed a full page of dismissed threads and one older, then hold the second page.
test("while Done's second page of dismissed threads is out, the Project list says more rows are still to read, and lists that page's project once it lands", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "REVD", name: "Review" });
  const review = await createIssue({ project: "REVD", title: "Review queue" });
  await seedBulkReplyThreads({ count: 1, issueKey: review.key, prefix: "Review" });
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: review.key });
  const core = await createIssue({ project: "CORE", title: "Mirror retries" });
  await seedBulkReplyThreads({ count: INBOX_DISMISSED_PAGE, issueKey: core.key, prefix: "Mirror" });
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: core.key });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const release = Promise.withResolvers<void>();
    await page.route("**/api/v1/me/replies**", async (route) => {
      if (new URL(route.request().url()).searchParams.has("cursor")) await release.promise;
      await route.fallback();
    });
    await page.goto("/?show=done");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(more).toHaveText("Show more");
    const held = page.waitForRequest(
      (request) =>
        request.url().includes("/api/v1/me/replies") &&
        new URL(request.url()).searchParams.has("cursor")
    );
    await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await held;
    const options = await openField(page, "project");
    await page.getByRole("combobox", { name: "Search project" }).fill("REVD");
    await expect(options.getByRole("option")).toHaveCount(0);
    await expect(page.getByText("More rows to read, so a project may be missing.")).toBeVisible();
    await expect(page.getByText("No matching project.", { exact: true })).toHaveCount(0);
    release.resolve();
    await expect(options.getByRole("option", { name: /^REVD/ })).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): save a view, then leave Done from a bare Done link and from a narrowed one.
test("leaving Done opens the saved view only where the address names nothing else", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Replay order" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(
    issue.key,
    { question: "Check the mirror?", urgency: "high" },
    asSession()
  );
  const low = await createAsk(
    issue.key,
    { question: "Check the records?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1000, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await chooseView(page, "Group by", "project");
    await chooseView(page, "Sort by", "urgency");
    await shutDisplayMenu(page);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });

    await page.goto("/?show=done");
    await pressDone(page, "inbox");
    await expect(inboxRow(page, low.id)).toHaveAttribute("data-inbox-group", "KEEP");
    await expect.poll(() => drawnIds(page)).toEqual([high.id, low.id]);
    await expect.poll(() => viewOf(page)).toMatchObject({ group: "project", sort: "urgency" });

    const agent = THREAD_SESSION.session_id;
    await page.goto(`/?show=done&q=records&agent=${agent}&urgency=low&sort=newest&group=none`);
    await showPhoneOptions(page);
    await doneControl(page.getByRole("dialog", { name: "Inbox options" })).click();
    await hidePhoneOptions(page);
    await expect.poll(() => new URL(page.url()).searchParams.get("show")).toBeNull();
    await expect(inboxRow(page, low.id)).toBeVisible();
    await expect(inboxRow(page, high.id)).toHaveCount(0);
    const params = new URL(page.url()).searchParams;
    expect({
      agent: params.get("agent"),
      group: params.get("group"),
      q: params.get("q"),
      show: params.get("show"),
      sort: params.get("sort"),
      urgency: params.get("urgency"),
    }).toEqual({ agent, group: "none", q: "records", show: null, sort: "newest", urgency: "low" });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): remember a filter that hides the reader's only ask, then open the plain Inbox at two widths.
test("a remembered filter that hides every row says so at the plain Inbox address, and its Clear filters from the keyboard brings the list back, at 1440 and 390 px", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "KEEP", name: "Remembered view" });
  const issue = await createIssue({ project: "KEEP", title: "Alice's only issue" });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = await createAsk(
    issue.key,
    { question: "Is the mirror ready?", urgency: "low" },
    asSession()
  );
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    for (const viewport of [
      { height: 900, width: 1440 },
      { height: 664, width: 390 },
    ]) {
      const where = `${viewport.width}x${viewport.height}`;
      await page.setViewportSize(viewport);
      await page.goto("/");
      await expect(inboxRow(page, ask.id), where).toBeVisible();
      const urgencies = await openField(page, "urgency");
      await urgencies.getByRole("option", { name: /^High(?:,|$)/ }).click();
      await page.keyboard.press("Escape");
      await expect(urgencies).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(page.getByRole("dialog", { name: /^Filter$/ })).toHaveCount(0);
      await hidePhoneOptions(page);
      await expect(inboxRow(page, ask.id), where).toHaveCount(0);

      await page.goto("/");
      await expect.poll(() => viewOf(page).urgency, where).toBe("high");
      const empty = page.getByRole("region", { name: "Inbox empty state" });
      await expect(empty, where).toHaveText(/^Nothing matches these filters/);
      await expect(page.getByText("Nothing needs you"), where).toHaveCount(0);
      const clear = empty.getByRole("button", { exact: true, name: "Clear filters" });
      await expect(clear, `${where}: Clear filters in the empty state`).toBeInViewport();
      await clear.focus();
      await page.keyboard.press("Enter");

      await expect(inboxRow(page, ask.id), where).toBeVisible();
      await expect.poll(() => viewOf(page).urgency, where).toBeNull();
      await expect(empty, where).toHaveCount(0);
      await expect(
        page.getByRole("region", { exact: true, name: "Inbox list" }),
        `${where}: the focus after Clear filters`
      ).toBeFocused();
    }
  } finally {
    await context.close();
  }
});
