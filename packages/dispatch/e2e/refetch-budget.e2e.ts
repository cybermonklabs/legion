import { writeFile } from "node:fs/promises";

import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { plannerSession, setLiveSessions } from "./agents";
import {
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  patchIssue,
  putArchitectureSource,
  putIssueState,
  putProjectDefaultAssignee,
  syncArchitectureSource,
} from "./api";
import { blockId } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { inboxCountBadge, inboxCountText } from "./inbox-threads";
import { COMPONENT_MODEL, COMPONENT_REFERENCE, COMPONENT_REPO } from "./reference-surfaces";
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

/** The one read a cold page makes for its viewer, which carries the shell every page draws and
 *  the page its address names (`web/src/api/queries.ts`, `readLanding`). */
const LANDING_PATH = "/api/v1/landing";

/** Which issue `url` reads in full, or `undefined` where it reads no issue: `GET
 *  /api/v1/issues/<key>` (the detail, not its summary), and the landing of that issue's page,
 *  whose one answer carries the same issue and seeds it under the same key
 *  (`web/src/api/queries.ts`, `seedIssuePage`). A cold page reads the issue inside the landing
 *  and asks the detail route not at all; every later read - the refresh an event owes - is the
 *  detail route's own. Either request is one read of that issue, which is what the counts below
 *  are about. */
function issueReadOf(url: URL): string | undefined {
  const detail = /^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1];
  if (detail !== undefined) return decodeURIComponent(detail);
  if (url.pathname !== LANDING_PATH || url.searchParams.get("page") !== "issue") return undefined;
  return url.searchParams.get("key") ?? undefined;
}

/** What one page sends: its GETs under `/api/` since the last `reset`, every read of one issue's
 *  detail since the page opened, and whether any request is still in flight. The event feed rides
 *  the page's live socket (`/ws/live`). Playwright can report the socket's upgrade as a request
 *  that stays in flight for as long as the socket is open, so a request whose path starts with
 *  `/ws/` is left out of the requests in flight (`isLiveSocket`), and no count here holds it. */
interface Traffic {
  /** Path and query of each GET under `/api/` since the last `reset`. */
  readonly gets: string[];
  /** How many times the full issue `key` was read, by whichever request carried it
   *  (`issueReadOf`). */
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
    const issue = issueReadOf(url);
    if (issue !== undefined) {
      issueReads.set(issue, (issueReads.get(issue) ?? 0) + 1);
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

// SLOW(>=2s): seeding 72 issues, rendering 50 references that each read their target, and 20
// writes paced above the event batch window - the span the budget is read against.
test("budget: 20 title writes to issues the page does not show send at most 5 reads, and a change the page shows lands within 2 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  // The two sources the new references read from: the live session the registry holds, and
  // CORE's one architecture component.
  await setLiveSessions([plannerSession]);
  await seedFakeGithub({
    [COMPONENT_REPO]: { contents: "read", files: COMPONENT_MODEL, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: COMPONENT_REPO });
  expect((await syncArchitectureSource("CORE", COMPONENT_REPO)).last_error).toBeNull();
  const pad = (index: number) => String(index + 1).padStart(2, "0");
  const targets = await createIssues(50, (index) => ({
    project: "CORE",
    title: `Budget reference ${pad(index)}`,
  }));
  const unshown = await createIssues(20, (index) => ({
    project: index % 2 === 0 ? "CORE" : "OTHER",
    title: `Unshown issue ${pad(index)}`,
  }));
  const links = targets.map((target) => `dispatch://${target.key}`).join("\n");
  const anchor = "The budget anchor sits here.";
  const source = await createIssue({
    project: "CORE",
    spec: [anchor, links].join("\n\n"),
    title: "Budget source",
  });
  const child = await createIssue({ parent: source.key, project: "CORE", title: "Budget child" });
  await patchIssue(child.key, { status: "todo" });
  // One reference of each kind whose target is read from somewhere other than an issue: a
  // party, whose name the shell's own registry poll already holds; a component, read with its
  // project's architecture; and a block, read with the document holding it. A page that read
  // once per party, per component or per block at the mount would be over the budget below,
  // which a body of issue references alone would never notice.
  // Three bare session references besides: two sessions that ended, which Dispatch holds a
  // record of (a message sent to each) and the registry no longer lists, and one id no agent ever
  // held. Each one the registry does not list is asked about in the page's one batched read
  // (`GET /api/v1/agents/known`), which a page reading once per session would exceed.
  const ended = [crypto.randomUUID(), crypto.randomUUID()];
  for (const session of ended) {
    await createAgentMessage(session, { body: "Before you go: the hand-off.", delivery: "aside" });
  }
  const neverHeld = "00000000-0000-4000-8000-000000000002";
  const extras = [
    `[${plannerSession.title}](dispatch://agent/${plannerSession.session_id})`,
    ...ended.map((session) => `dispatch://agent/${session}`),
    `dispatch://agent/${neverHeld}`,
    COMPONENT_REFERENCE,
    `dispatch://${source.key}/spec#b-${await blockId(source.primary_artifact_id, anchor)}`,
  ].join("\n");
  // The live spec editor renders a link with its author's text and reads nothing, so the 50
  // references that each read their target are this message's, on the Conversation tab.
  await createMessage(source.key, { body: [links, extras].join("\n") }, bob);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    // The scheduler's trailing window is fired on this clock rather than waited out.
    await page.clock.install();
    await page.goto(`/issues/${source.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    // INFRA-869's R4: "A `dispatch://` reference reads as its target's title ... an issue as
    // its key and title", so each of the 50 links reads `CORE-<n> Budget reference <nn>` where
    // it read the title alone before.
    await expect(turns.getByRole("link", { name: /^CORE-\d+ Budget reference \d\d$/ })).toHaveCount(
      50,
      { timeout: 60_000 }
    );
    for (const session of ended) {
      await expect(
        turns.getByRole("link", { exact: true, name: `dispatch://agent/${session}` })
      ).toHaveCount(1);
    }
    await expect(
      turns.getByRole("link", { exact: true, name: `dispatch://agent/${neverHeld}` })
    ).toHaveCount(0);
    await eventBarrier(page, traffic, source.key, source.title);
    await drainRefreshWindow(page, traffic);
    // The page asked about every session the registry does not list in one read, whatever their
    // number: three here.
    expect(
      traffic.gets.filter((get) => get.startsWith("/api/v1/agents/known")),
      "batched session reads at the mount"
    ).toHaveLength(1);
    traffic.reset();

    const written = new Set<string>();
    const startedAt = Date.now();
    for (const [index, issue] of unshown.entries()) {
      await until(startedAt + index * WRITE_PACING_MS);
      await patchIssue(issue.key, { title: `${issue.title} renamed` }, bob);
      written.add(issue.key);
    }
    await drainRefreshWindow(page, traffic);
    const window = [...traffic.gets];
    await writeFile(testInfo.outputPath("budget-window-gets.txt"), `${window.join("\n")}\n`);
    const untouched = window.filter((get) => {
      const key = /^\/api\/v1\/issues\/([^/?]+)(\/summary)?(\?|$)/.exec(get)?.[1];
      return key !== undefined && !written.has(decodeURIComponent(key));
    });
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ in the window: ${window.length}; reads of an issue no write touched: ${untouched.length}`
    );
    expect(window.length, `GETs in the window, by path:\n${byPath(window)}`).toBeLessThanOrEqual(5);
    expect(untouched, "reads of an issue no write touched").toEqual([]);

    // A change the page shows still lands: a referenced issue's new title in its reference ...
    const renamed = `${targets[0]?.title ?? ""} renamed`;
    await patchIssue(targets[0]?.key ?? "", { title: renamed }, bob);
    await expect(
      turns.getByRole("link", { exact: true, name: `${targets[0]?.key ?? ""} ${renamed}` })
    ).toBeVisible({ timeout: 2_000 });

    // ... and a child's new status in the open parent's Children tab, which reads the parent's
    // own detail: only the child's event can refresh it once the tab shows the old status.
    await page.getByRole("tab", { name: "Children" }).click();
    const childRow = page
      .getByRole("tabpanel")
      .locator("li")
      .filter({ hasText: `${child.key} · ${child.title}` });
    await expect(childRow).toContainText("Todo");
    await patchIssue(child.key, { status: "in_progress" }, bob);
    await expect(childRow).toContainText("In progress", { timeout: 2_000 });
  } finally {
    await alice.close();
  }
});

test("sidebar: an issue event while the sidebar's first reads are in flight discards none of them", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const subject = await createIssue({ project: "OTHER", title: "Sidebar subject" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    // The three lists the sidebar draws, each matched by whichever request carries it. On a cold
    // page that request is the landing: its one answer carries all three and seeds them under the
    // keys the sidebar reads them by (`web/src/api/queries.ts`, `seedShell`), so the page asks
    // their own routes not at all. A refresh the page owes later asks those routes. Either is one
    // read of that list, and what this row counts is reads, not requests.
    const landing = (url: URL) => url.pathname === LANDING_PATH;
    const reads = {
      inbox: (url: URL) => url.pathname === "/api/v1/inbox" || landing(url),
      pinned: (url: URL) =>
        (url.pathname === "/api/v1/issues" && url.searchParams.get("pinned") === "true") ||
        landing(url),
      projects: (url: URL) => url.pathname === "/api/v1/projects" || landing(url),
    };
    type Read = keyof typeof reads;
    const sent: Record<Read, number> = { inbox: 0, pinned: 0, projects: 0 };
    page.on("request", (request) => {
      if (request.method() !== "GET") return;
      const url = new URL(request.url());
      for (const name of Object.keys(reads) as Read[]) {
        if (reads[name](url)) sent[name] += 1;
      }
    });
    // The page's first read is answered by the server now and held on the wire, so the body that
    // lands is older than the event below; any later request goes straight through.
    const release = Promise.withResolvers<void>();
    const reached = Promise.withResolvers<void>();
    let routed = 0;
    await page.route(landing, async (route) => {
      routed += 1;
      if (route.request().method() !== "GET" || routed > 1) {
        await route.fallback();
        return;
      }
      const response = await route.fetch();
      reached.resolve();
      await release.promise;
      // The commit before the change dropped this request once the event arrived; its
      // answer then has nowhere to land.
      await route.fulfill({ response }).catch(() => undefined);
    });

    await page.clock.install();
    await page.goto(`/issues/${subject.key}`);
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await reached.promise;
    // Written while that read is in flight, and so after the head its answer carries: the page's
    // event feed resumes from that head, so Dispatch replays this write on the socket the page
    // opens once the read lands. A title change moves none of the three: the issue is in no
    // pinned row, no Inbox row and holds no open ask.
    const renamed = `${subject.title} renamed in flight`;
    await patchIssue(subject.key, { title: renamed }, bob);
    release.resolve();

    // The header reading that title is the event written during the read reaching this page, so
    // past this the page has handled an event that arrived while its first read was in flight.
    await eventBarrier(page, traffic, subject.key, renamed);

    await expect(navigation.getByRole("link", { name: /^Inbox/ })).toBeVisible();
    await expect(navigation.locator('a[href="/projects/OTHER"]')).toBeVisible();
    await expect(navigation.locator('a[href="/projects/CORE"]')).toBeVisible();
    await drainRefreshWindow(page, traffic);
    console.log(
      `REFETCH-SIDEBAR [${testInfo.project.name}] requests sent: inbox ${sent.inbox}, pinned ${sent.pinned}, projects ${sent.projects}`
    );
    expect(sent).toEqual({ inbox: 1, pinned: 1, projects: 1 });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an event barrier - a real write the page has to show before the count starts - the
// pin written from another tab, and two windows drained to half a second of quiet traffic.
// @pr: A two-context race with a budget: a pin from another tab shows here within 2 s, on one pinned-list read.
test("pin: a pin from another tab shows in this tab's sidebar within 2 s with one pinned-list read @pr", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pinned elsewhere" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let pinnedReads = 0;
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        request.method() === "GET" &&
        url.pathname === "/api/v1/issues" &&
        url.searchParams.get("pinned") === "true"
      ) {
        pinnedReads += 1;
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.locator('a[href="/projects/CORE"]')).toBeVisible();
    const title = await eventBarrier(page, traffic, issue.key, issue.title);
    await drainRefreshWindow(page, traffic);
    pinnedReads = 0;

    // The other tab: alice's own write through the API, which this page did not make.
    await putIssueState(issue.key, { pinned: true });
    await expect(
      navigation.getByRole("link", { name: issue.key }).filter({ hasText: title })
    ).toBeVisible({ timeout: 2_000 });
    await drainRefreshWindow(page, traffic);
    console.log(`REFETCH-PIN [${testInfo.project.name}] pinned-list reads: ${pinnedReads}`);
    expect(pinnedReads).toBe(1);
  } finally {
    await alice.close();
  }
});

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
// assignee write and a project-default write. A reader holds one unfiltered Inbox read and narrows
// it in the browser, so her list holds every open question she can see with the person it waits
// on, and a write is a read she is owed exactly when her list holds a row it moves. The assignee
// write tests her rows for one of the issue (`inboxRowsOf`), and the project-default write for
// one of the project whose person its default decides (`inboxRowsDecidedByDefault`, both in
// `web/src/api/event-refresh.ts`); the two people either write names (`thread_logins`) read their
// whole Inbox too, which `e2e/project-default-assignee.e2e.ts` measures. These rows read a third
// reader, whom neither write names.
//
// The assignee write below moves an issue carrying no question at all, so her list holds no row
// it moves and she owes no read. The project-default write moves the person a question in her
// list reaches, so she owes one read, and then a second project's default, of whose questions her
// list holds none, so she owes no more.
//
// SLOW(>=2s): a seeded project and three issues, an event barrier before the count and another
// after the write, and a window drained to half a second of quiet traffic.
test("assignee write: an assignee moved between two other people sends no read from this reader's page", async ({
  browser,
}, testInfo) => {
  // CORE names carol, so nothing the shared token makes here is ever alice's.
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  // The page's own issue carries no question either, so no Inbox row names it: the barrier's
  // title writes on an issue her list holds would be a read she is owed as well, and would
  // count below as if the move had sent it.
  const open = await createIssue({ project: "CORE", title: "Alice's open page" });
  // Her one question, on an issue no write below touches: it is what the count reads, and what
  // makes the list this row watches a list with a row in it.
  const hers = await createIssue({ project: "CORE", title: "Alice's own" });
  await createAsk(hers.key, { question: "Alice's decision" }, bob);
  // The issue the write moves, which holds no question at all, for the reason above this test.
  const theirs = await createIssue({ project: "CORE", title: "Bob's issue" }, { login: "bob" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let inboxReads = 0;
    page.on("request", (request) => {
      if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/inbox") {
        inboxReads += 1;
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${open.key}`);
    // The shell's one Inbox number, wherever this width draws it: one question waits on her,
    // the one on her other issue.
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    const title = await eventBarrier(page, traffic, open.key, open.title);
    await drainRefreshWindow(page, traffic);
    traffic.reset();
    inboxReads = 0;

    // The write: bob's issue goes to carol. The event names those two and nobody else
    // (`thread_logins`), and alice's page owes nothing for it - her Inbox read holds no row of
    // this issue, and her Reply rows hold no thread on it.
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
      `REFETCH-ASSIGNEE [${testInfo.project.name}] GETs in the window: ${window.length}; Inbox reads: ${inboxReads}`
    );
    expect(inboxReads, "Inbox reads after an assignee move between two other people").toBe(0);
    expect(window.length, `GETs in the window, by path:\n${byPath(window)}`).toBeLessThanOrEqual(5);
    expect(untouched, "reads of an issue no write touched").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two seeded projects and three issues, an event barrier before the count and one
// after each of the two writes, and a window drained to half a second of quiet traffic after each.
test("project default: a project's default moved between two other people reads this reader's Inbox once when it holds a question the default decides, and not at all when it holds none", async ({
  browser,
}, testInfo) => {
  // CORE names bob, and the first write moves it to carol: alice is neither, and the question on
  // the issue nobody holds, which her Inbox lists, is the one the move carries between their two
  // lists. OPS is carol's own project, which is how she is a person who has signed in and so a
  // person the route takes; it holds no question, and the second write moves it to bob.
  await createProject({ key: "CORE", name: "Core" }, { login: "bob" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "carol" });
  // The page's own issue carries no question, for the reason the row above gives.
  const open = await createIssue({ project: "CORE", title: "Alice's open page" });
  const hers = await createIssue({ project: "CORE", title: "Alice's own" });
  await createAsk(hers.key, { question: "Alice's decision" }, bob);
  // A create always lands on a person, so the issue nobody holds is created and then cleared.
  const unheld = await createIssue({ project: "CORE", title: "Nobody holds this" }, bob);
  await patchIssue(unheld.key, { assignee: null }, bob);
  await createAsk(unheld.key, { question: "Anyone's decision" }, bob);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let inboxReads = 0;
    page.on("request", (request) => {
      if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/inbox") {
        inboxReads += 1;
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${open.key}`);
    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    let title = await eventBarrier(page, traffic, open.key, open.title);
    await drainRefreshWindow(page, traffic);

    // Each write, made by its project's default as themself: the route takes a person, and the
    // default it moves is the last step of the chain that decides who a question reaches.
    const counted = async (move: () => Promise<unknown>, label: string) => {
      traffic.reset();
      inboxReads = 0;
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
        `REFETCH-PROJECT-DEFAULT ${label} [${testInfo.project.name}] GETs in the window: ${window.length}; Inbox reads: ${inboxReads}`
      );
      expect(untouched, "reads of an issue no write touched").toEqual([]);
      return { inboxReads, window };
    };

    // 1. Her list holds the question on CORE's issue nobody holds, whose person moves from bob
    // to carol: one read of it, and no more.
    const core = await counted(
      () => putProjectDefaultAssignee("CORE", { assignee: "carol" }, { as: "user", login: "bob" }),
      "CORE"
    );
    expect(
      core.inboxReads,
      "Inbox reads after a project default holding a question in her list moved"
    ).toBe(1);
    expect(
      core.window.length,
      `GETs in the window, by path:\n${byPath(core.window)}`
    ).toBeLessThanOrEqual(5);

    // 2. Her list holds no question of OPS: nothing in it moves, and she reads nothing.
    const ops = await counted(
      () => putProjectDefaultAssignee("OPS", { assignee: "bob" }, { as: "user", login: "carol" }),
      "OPS"
    );
    expect(
      ops.inboxReads,
      "Inbox reads after a project default holding no question in her list moved"
    ).toBe(0);
    expect(
      ops.window.length,
      `GETs in the window, by path:\n${byPath(ops.window)}`
    ).toBeLessThanOrEqual(5);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the 20 writes 250 ms apart the title names: their span is the measurement.
test("project board: 20 title writes 250 ms apart send at most 7 list reads and the last title shows within 2 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issues = await createIssues(20, (index) => ({
    project: "CORE",
    title: `Board card ${String(index + 1).padStart(2, "0")}`,
  }));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let listReads = 0;
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        request.method() === "GET" &&
        url.pathname === "/api/v1/issues" &&
        url.searchParams.get("project") === "CORE"
      ) {
        listReads += 1;
      }
    });
    await page.clock.install();
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board", exact: true }).click();
    const board = page.getByRole("region", { name: "Project board", exact: true });
    const first = issues[0];
    const last = issues[issues.length - 1];
    if (first === undefined || last === undefined) throw new Error("no issues seeded");
    await expect(
      board.getByRole("article", { name: `${last.key} ${last.title}`, exact: true })
    ).toBeVisible();
    await expect(page.getByRole("table", { name: "Project issues table" })).toHaveCount(0);
    // The board's barrier: a card shows a title only an event can have brought.
    let barrier = 0;
    await expect
      .poll(
        async () => {
          barrier += 1;
          const title = `${first.title} (barrier ${barrier})`;
          await patchIssue(first.key, { title }, bob);
          try {
            await expect(
              board.getByRole("article", { name: `${first.key} ${title}`, exact: true })
            ).toBeVisible({ timeout: 2_000 });
            return true;
          } catch {
            return false;
          }
        },
        { intervals: [0], timeout: 30_000 }
      )
      .toBe(true);
    await drainRefreshWindow(page, traffic);
    listReads = 0;

    const startedAt = Date.now();
    for (const [index, issue] of issues.entries()) {
      await until(startedAt + index * 250);
      await patchIssue(issue.key, { title: `${issue.title} renamed` }, bob);
    }
    await expect(
      board.getByRole("article", { name: `${last.key} ${last.title} renamed`, exact: true })
    ).toBeVisible({ timeout: 2_000 });
    await drainRefreshWindow(page, traffic);
    console.log(`REFETCH-BOARD [${testInfo.project.name}] project list reads: ${listReads}`);
    expect(listReads).toBeLessThanOrEqual(7);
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
