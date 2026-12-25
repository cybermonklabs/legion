/** @stack real writes after load, counted reads and the server's event feed */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  patchIssue,
  putProjectDefaultAssignee,
} from "./api";
import { inboxCountBadge, inboxCountText } from "./inbox-threads";
import { expect, type Page, type Request, test } from "./test";
import { isLiveSocket, loadsDocument } from "./traffic";
import { asUser } from "./users";

const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

interface Traffic {
  readonly gets: string[];
  issueReads(key: string): number;
  quietFor(ms: number): boolean;
  reset(): void;
}

function watchTraffic(page: Page): Traffic {
  const gets: string[] = [];
  const issueReads = new Map<string, number>();
  const inFlight = new Set<Request>();
  let lastSettledAt = Date.now();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (loadsDocument(page, request)) inFlight.clear();
    if (!isLiveSocket(url)) inFlight.add(request);
    if (request.method() !== "GET" || !url.pathname.startsWith("/api/")) return;
    gets.push(`${url.pathname}${url.search}`);
    const issue = /^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1];
    if (issue !== undefined) {
      const key = decodeURIComponent(issue);
      issueReads.set(key, (issueReads.get(key) ?? 0) + 1);
    }
  });
  const settle = (request: Request) => {
    if (inFlight.delete(request)) lastSettledAt = Date.now();
  };
  page.on("requestfinished", settle);
  page.on("requestfailed", settle);
  return {
    gets,
    issueReads: (key) => issueReads.get(key) ?? 0,
    quietFor: (ms) => inFlight.size === 0 && Date.now() - lastSettledAt >= ms,
    reset: () => {
      gets.length = 0;
    },
  };
}

async function settled(traffic: Traffic): Promise<void> {
  await expect.poll(() => traffic.quietFor(500), { intervals: [100], timeout: 30_000 }).toBe(true);
}

async function until(at: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, Math.max(0, at - Date.now()));
  await promise;
}

async function drainRefreshWindow(page: Page, traffic: Traffic): Promise<void> {
  await page.clock.runFor(MIN_REFETCH_INTERVAL_MS);
  await settled(traffic);
}

async function eventBarrier(
  page: Page,
  traffic: Traffic,
  key: string,
  title: string
): Promise<string> {
  const header = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
  await expect(header).toHaveText(title);
  const loads = traffic.issueReads(key);
  expect(loads, `the page read ${key} before the barrier`).toBeGreaterThan(0);
  let written = "";
  let attempt = 0;
  let writeDue = 0;
  await expect
    .poll(
      async () => {
        if (Date.now() >= writeDue) {
          attempt += 1;
          written = `${title} (barrier ${attempt})`;
          await patchIssue(key, { title: written }, bob);
          writeDue = Date.now() + 2_000;
        }
        return traffic.issueReads(key) > loads && (await header.textContent())?.trim() === written;
      },
      {
        intervals: [100],
        message: `no event reached the page for ${key} in 10 writes 2 s apart`,
        timeout: 20_000,
      }
    )
    .toBe(true);
  return written;
}

function byPath(gets: readonly string[]): string {
  const counts = new Map<string, number>();
  for (const get of gets) {
    const path = get.split("?")[0] ?? get;
    counts.set(path, (counts.get(path) ?? 0) + 1);
  }
  return [...counts]
    .sort((left, right) => right[1] - left[1])
    .slice(0, 12)
    .map(([path, count]) => `${count} × ${path}`)
    .join("\n");
}

async function createIssues(
  count: number,
  input: (index: number) => { project: string; title: string }
) {
  const issues = [];
  for (let start = 0; start < count; start += 10) {
    issues.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(10, count - start) }, (_value, offset) =>
          createIssue(input(start + offset))
        )
      ))
    );
  }
  return issues;
}

// SLOW(>=2s): two seeded threads, two reply writes and three event barriers, each a real write
// If this test fails because it is brittle, delete it.
test("replies: a reply in a thread alice wrote in moves her Inbox count, and one in a thread she never wrote in reads nothing", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const strangers = await createIssue({ project: "CORE", title: "Somebody else's thread" });
  const own = await createIssue({ project: "CORE", title: "Alice's thread" });
  const strangerRoot = await createComment(strangers.key, { body: "Bob asks." }, { login: "bob" });
  const ownRoot = await createComment(own.key, { body: "Alice asks." });
  const session = { actor: { id: "e2e-replier", kind: "session" as const }, as: "agent" as const };

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let repliesReads = 0;
    page.on("request", (request) => {
      if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/me/replies") {
        repliesReads += 1;
      }
    });
    const inboxCount = inboxCountBadge(page);

    await page.clock.install();
    await page.goto(`/issues/${strangers.key}/conversation`);
    const title = await eventBarrier(page, traffic, strangers.key, strangers.title);
    await expect(inboxCount).toHaveText(inboxCountText(0));
    await drainRefreshWindow(page, traffic);
    repliesReads = 0;

    await createComment(
      strangers.key,
      { body: "A reply alice is not party to.", reply_to: strangerRoot.id },
      session
    );
    await eventBarrier(page, traffic, strangers.key, title);
    await drainRefreshWindow(page, traffic);
    console.log(
      `REFETCH-REPLIES [${testInfo.project.name}] Replies reads after a reply in a stranger's thread: ${repliesReads}`
    );
    expect(repliesReads, "Replies reads after a reply in a thread alice never wrote in").toBe(0);

    await createComment(own.key, { body: "A reply to alice.", reply_to: ownRoot.id }, session);
    await expect(inboxCount).toHaveText(inboxCountText(1), { timeout: 2_000 });
    expect(repliesReads).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seeded project and three issues, an event barrier before the count and another
// If this test fails because it is brittle, delete it.
test("assignee write: an assignee moved between two other people sends no read from this reader's page", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const open = await createIssue({ project: "CORE", title: "Alice's open page" });
  const hers = await createIssue({ project: "CORE", title: "Alice's own" });
  await createAsk(hers.key, { question: "Alice's decision" }, bob);
  const theirs = await createIssue({ project: "CORE", title: "Bob's issue" }, { login: "bob" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let countReads = 0;
    page.on("request", (request) => {
      if (
        request.method() === "GET" &&
        new URL(request.url()).pathname === "/api/v1/me/asks/waiting-count"
      ) {
        countReads += 1;
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${open.key}`);
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    expect(countReads, "count reads at the page's load").toBeGreaterThan(0);
    const title = await eventBarrier(page, traffic, open.key, open.title);
    await drainRefreshWindow(page, traffic);
    traffic.reset();
    countReads = 0;

    await patchIssue(theirs.key, { assignee: "carol" }, bob);
    await eventBarrier(page, traffic, open.key, title);
    await drainRefreshWindow(page, traffic);
    const window = [...traffic.gets];
    const written = new Set([theirs.key, open.key]);
    const untouched = window.filter((get) => {
      const key = /^\/api\/v1\/issues\/([^/?]+)(\/summary)?(\?|$)/.exec(get)?.[1];
      return key !== undefined && !written.has(decodeURIComponent(key));
    });
    console.log(
      `REFETCH-ASSIGNEE [${testInfo.project.name}] GETs in the window: ${window.length}; count reads: ${countReads}`
    );
    expect(countReads, "count reads after an assignee move between two other people").toBe(0);
    expect(window.length, `GETs in the window, by path:\n${byPath(window)}`).toBeLessThanOrEqual(5);
    expect(untouched, "reads of an issue no write touched").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two seeded projects and four issues, an event barrier before the count and one
// If this test fails because it is brittle, delete it.
test("project default: a project's default moved to this reader reads her Inbox count once, and one moved between two other people not at all", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "bob" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "carol" });
  const open = await createIssue({ project: "CORE", title: "Alice's open page" });
  const hers = await createIssue({ project: "CORE", title: "Alice's own" });
  await createAsk(hers.key, { question: "Alice's decision" }, bob);
  for (const project of ["CORE", "OPS"]) {
    const unheld = await createIssue({ project, title: `Nobody holds this in ${project}` }, bob);
    await patchIssue(unheld.key, { assignee: null }, bob);
    await createAsk(unheld.key, { question: `Anyone's decision in ${project}` }, bob);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let countReads = 0;
    page.on("request", (request) => {
      if (
        request.method() === "GET" &&
        new URL(request.url()).pathname === "/api/v1/me/asks/waiting-count"
      ) {
        countReads += 1;
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${open.key}`);
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    expect(countReads, "count reads at the page's load").toBeGreaterThan(0);
    let title = await eventBarrier(page, traffic, open.key, open.title);
    await drainRefreshWindow(page, traffic);

    const counted = async (move: () => Promise<unknown>, label: string) => {
      traffic.reset();
      countReads = 0;
      await move();
      title = await eventBarrier(page, traffic, open.key, title);
      await drainRefreshWindow(page, traffic);
      const window = [...traffic.gets];
      const untouched = window.filter((get) => {
        const key = /^\/api\/v1\/issues\/([^/?]+)(\/summary)?(\?|$)/.exec(get)?.[1];
        return key !== undefined && decodeURIComponent(key) !== open.key;
      });
      console.log(
        `REFETCH-PROJECT-DEFAULT ${label} [${testInfo.project.name}] GETs in the window: ${window.length}; count reads: ${countReads}`
      );
      expect(untouched, "reads of an issue no write touched").toEqual([]);
      return { countReads, window };
    };

    const core = await counted(
      () => putProjectDefaultAssignee("CORE", { assignee: "alice" }, { as: "user", login: "bob" }),
      "CORE"
    );
    expect(core.countReads, "count reads after a project default moved to her").toBe(1);
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(2));
    expect(
      core.window.length,
      `GETs in the window, by path:\n${byPath(core.window)}`
    ).toBeLessThanOrEqual(5);

    const ops = await counted(
      () => putProjectDefaultAssignee("OPS", { assignee: "bob" }, { as: "user", login: "carol" }),
      "OPS"
    );
    expect(
      ops.countReads,
      "count reads after a project default moved between two other people"
    ).toBe(0);
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(2));
    expect(
      ops.window.length,
      `GETs in the window, by path:\n${byPath(ops.window)}`
    ).toBeLessThanOrEqual(5);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the 20 writes 250 ms apart the title names: their span is the measurement. The
// If this test fails because it is brittle, delete it.
test("project issues table: 20 title writes 250 ms apart send at most 7 project reads and the last title shows within 2 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const parents = await createIssues(3, (index) => ({
    project: "CORE",
    title: `Closed parent ${index + 1}`,
  }));
  for (const parent of parents) {
    await createMessage(parent.key, { body: "Finished this parent." });
    await patchIssue(parent.key, { status: "done" });
  }
  const issues = await createIssues(20, (index) => ({
    project: "CORE",
    title: `Table row ${String(index + 1).padStart(2, "0")}`,
  }));
  for (const [index, issue] of issues.entries())
    await patchIssue(issue.key, { parent: parents[index % parents.length]?.key });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let projectReads = 0;
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() !== "GET") return;
      if (url.pathname === "/api/v1/issues" && url.searchParams.get("project") === "CORE")
        projectReads += 1;
      if (/^\/api\/v1\/issues\/CORE-\d+$/.test(url.pathname)) projectReads += 1;
    });
    await page.clock.install();
    await page.goto("/projects/CORE");
    const table = page.getByRole("table", { name: "Project issues table" });
    await expect(table).toBeVisible();
    const first = issues[0];
    if (first === undefined) throw new Error("no issues seeded");
    await expect(page.getByText(`${issues.length} of ${issues.length} issues`)).toBeVisible();
    await expect(page.getByText("No epic").first()).toBeVisible();
    let barrier = 0;
    await expect
      .poll(
        async () => {
          barrier += 1;
          const title = `${first.title} (barrier ${barrier})`;
          await patchIssue(first.key, { title }, bob);
          try {
            await expect(table.getByRole("row", { name: `${first.key} ${title}` })).toBeVisible({
              timeout: 2_000,
            });
            return true;
          } catch {
            return false;
          }
        },
        { intervals: [0], timeout: 30_000 }
      )
      .toBe(true);
    await drainRefreshWindow(page, traffic);
    projectReads = 0;

    const startedAt = Date.now();
    for (const [index, issue] of [...issues].reverse().entries()) {
      await until(startedAt + index * 250);
      await patchIssue(issue.key, { title: `${issue.title} renamed` }, bob);
    }
    await expect(
      table.getByRole("row", { name: `${first.key} ${first.title} renamed` })
    ).toBeVisible({ timeout: 2_000 });
    await drainRefreshWindow(page, traffic);
    console.log(`REFETCH-TABLE [${testInfo.project.name}] project reads: ${projectReads}`);
    expect(projectReads).toBeLessThanOrEqual(7);
  } finally {
    await alice.close();
  }
});
