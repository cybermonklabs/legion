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

// INFRA-492: how many reads one open tab sends while other sessions write. As #2324 wrote it, the
// file ran unchanged at the commit before the change (16e4bb0f758e) and at the change, where the
// budget and sidebar tests failed and passed on their counts. This copy is ported to the live
// socket (`/ws/live`), which that commit did not serve, so it runs only from the live socket on.
// The writer is an autonomous session acting through the bearer API, as in `live.e2e.ts`; only
// alice's browser is real.
const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

/** What one page sends: its GETs under `/api/` since the last `reset`, every read of one issue's
 *  detail since the page opened, and whether any request is still in flight. The event feed rides
 *  the page's live socket (`/ws/live`). Playwright can report the socket's upgrade as a request
 *  that stays in flight for as long as the socket is open, so a request whose path starts with
 *  `/ws/` is left out of the requests in flight (`isLiveSocket`), and no count here holds it. */
interface Traffic {
  /** Path and query of each GET under `/api/` since the last `reset`. */
  readonly gets: string[];
  /** How many times `GET /api/v1/issues/<key>` (the full issue, not its summary) was sent. */
  issueReads(key: string): number;
  /** Whether no request has been in flight for `ms`. */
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

/** Waits until no request has been in flight for 500 ms. */
async function settled(traffic: Traffic): Promise<void> {
  await expect.poll(() => traffic.quietFor(500), { intervals: [100], timeout: 30_000 }).toBe(true);
}

/** The gap between two paced writes: above `BATCH_WINDOW_MS` (100 ms,
 *  `web/src/api/event-feed.ts`), so each write is still its own event batch, and no wider, so the
 *  span the budget below is derived from is as short as that rule allows. */
const WRITE_PACING_MS = 150;

/** Sleeps until `at` (a `Date.now()` time), or not at all once it has passed. */
async function until(at: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, Math.max(0, at - Date.now()));
  await promise;
}

/** Ends a counting window the way the page would: a refresh the scheduler owes starts at most
 *  `MIN_REFETCH_INTERVAL_MS` after the fetch before it (`web/src/api/query-refresh.ts`), a page
 *  timer, so the page's clock fires it at once rather than the row waiting that long; `settled`
 *  then waits out whatever it sent. A read the page sends late is still counted, and one it never
 *  owed cannot appear. Each window also opens with it: the barrier's own write lands within a
 *  second of the page's first reads, so the refresh it owes waits for the interval, longer than
 *  `settled`'s quiet, and would otherwise be sent inside the window it does not belong to. */
async function drainRefreshWindow(page: Page, traffic: Traffic): Promise<void> {
  await page.clock.runFor(MIN_REFETCH_INTERVAL_MS);
  await settled(traffic);
}

/**
 * The event barrier, which needs nothing but the page and the API at either commit. Once the
 * header shows the open issue's current `title` (its first load landed), bob writes a new title,
 * again every 2 s, until the page has read `GET /api/v1/issues/<key>` once more than its loads so
 * far and the header shows the new title. Both can only happen after the page's event feed
 * delivered the write and the page handled it, so past this the feed is subscribed and every
 * event written before the barrier's has been handled. Returns the title it left.
 */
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
  // The poll is the whole barrier. It writes a new title whenever the one before it has had its
  // 2 s and has not arrived - the page may still have been subscribing when the first went out,
  // and an event it missed never comes again - and it ends on the first title the page both read
  // and drew. Ten writes 2 s apart is the budget the row spends here, as before.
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

/** The GETs of one window grouped by path, most sent first, for an assertion's message. */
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
// the page has to show.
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
    // The shell's one Inbox number, wherever this width draws it: the sidebar's entry from
    // 1280 px, the compact top bar's badge below. Nothing waits on alice yet, so it is bare.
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
    // Events reach the page in order: once the barrier's write shows, the reply's was handled.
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

// The two writes that move which person a question reaches without touching the question: an
// assignee write and a project-default write. A reader's issue page holds no Inbox list - only the
// Inbox page and its drawer read one - but the count of the asks waiting on her
// (`GET /api/v1/me/asks/waiting-count`, the asks part of her Inbox number), which holds no row
// for a refresh rule to test. Either write moves only the counts of the people it names
// (`thread_logins`: the old and the new assignee, the previous and the new default), so her page
// reads her count again when the write names her or she wrote it, and never otherwise
// (`namesViewer`, `web/src/api/event-refresh.ts`); the open Inboxes of the people it names read
// their whole list too, which `e2e/project-default-assignee.e2e.ts` measures.
//
// The assignee write below moves an issue between two other people, so she owes no read. The
// project-default rows move a project's default to her first, which hands her the question on
// the project's issue nobody holds, so she owes one read and her number moves; and then a second
// project's default between two other people, which carries such a question between their counts
// and not hers, so she owes no more.
//
// SLOW(>=2s): a seeded project and three issues, an event barrier before the count and another
// after the write, and a window drained to half a second of quiet traffic.
test("assignee write: an assignee moved between two other people sends no read from this reader's page", async ({
  browser,
}, testInfo) => {
  // CORE names carol, so nothing the shared token makes here is ever alice's.
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  // The page's own issue carries no question either, so the barrier's title writes on it move no
  // count of asks whatever the rule.
  const open = await createIssue({ project: "CORE", title: "Alice's open page" });
  // Her one question, on an issue no write below touches: it is what her count counts, so the
  // count this row watches is a count with an ask in it.
  const hers = await createIssue({ project: "CORE", title: "Alice's own" });
  await createAsk(hers.key, { question: "Alice's decision" }, bob);
  // The issue the write moves, which holds no question at all, for the reason above this test.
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
    // The shell's one Inbox number, wherever this width draws it: one question waits on her,
    // the one on her other issue.
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    expect(countReads, "count reads at the page's load").toBeGreaterThan(0);
    const title = await eventBarrier(page, traffic, open.key, open.title);
    await drainRefreshWindow(page, traffic);
    traffic.reset();
    countReads = 0;

    // The write: bob's issue goes to carol. The event names those two and nobody else
    // (`thread_logins`), and alice's page owes nothing for it - her count holds no ask of this
    // issue, and her Reply rows hold no thread on it.
    await patchIssue(theirs.key, { assignee: "carol" }, bob);
    // Events reach the page in order: once the barrier's write shows, the assignee write was
    // handled.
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
// after each of the two writes, and a window drained to half a second of quiet traffic after each.
test("project default: a project's default moved to this reader reads her Inbox count once, and one moved between two other people not at all", async ({
  browser,
}, testInfo) => {
  // CORE names bob, and the first write moves it to alice: the question on CORE's issue nobody
  // holds moves from bob's count to hers. OPS is carol's own project, which is how she is a person
  // who has signed in and so a person the route takes; the second write moves it to bob, and the
  // question on OPS's issue nobody holds with it, from carol's count to his.
  await createProject({ key: "CORE", name: "Core" }, { login: "bob" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "carol" });
  // The page's own issue carries no question, for the reason the row above gives.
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

    // Each write, made by its project's default as themself: the route takes a person, and the
    // default it moves is the last step of the chain that decides who a question reaches.
    const counted = async (move: () => Promise<unknown>, label: string) => {
      traffic.reset();
      countReads = 0;
      await move();
      // Events reach the page in order: once the barrier's write shows, the move was handled.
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
// default project view is the issues table, which reads two kinds of thing - the project
// listing, and the detail of each parent neither listing carries, because it is closed - so
// this budget counts both. The parents are read once, with no staleness of their own, so a
// project event refreshes one listing and nothing else.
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
    // Every row knows its epic, so the closed parents have been read by now.
    await expect(page.getByText("No epic").first()).toBeVisible();
    // The table's barrier: a row shows a title only an event can have brought.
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

    // Rows are virtualized, so the window's own first row is the one a title change is read
    // from; the writes run from the last row back to it, so its new title is the last to land.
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
