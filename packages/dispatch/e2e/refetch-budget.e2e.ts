/** @stack real writes after load, counted reads and the server's event feed */
import { writeFile } from "node:fs/promises";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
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
import { issueLandingKey, landingWithout } from "./landing";
import { drawnScope, requestedScope } from "./landing-scope";
import { COMPONENT_MODEL, COMPONENT_REFERENCE, COMPONENT_REPO } from "./reference-surfaces";
import { navigateInApp } from "./sends";
import { type Browser, expect, type Page, type Request, type TestInfo, test } from "./test";
import { isLiveSocket, loadsDocument } from "./traffic";
import { asUser } from "./users";

// INFRA-492: how many reads one open tab sends while other sessions write. As #2324 wrote it, the
// file ran unchanged at the commit before the change (16e4bb0f758e) and at the change, where the
// budget and sidebar tests failed and passed on their counts. This copy is ported to the live
// socket (`/ws/live`), which that commit did not serve, so it runs only from the live socket on.
// The writer is an autonomous session acting through the bearer API, as in `live.e2e.ts`; only
// alice's browser is real.
const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

/** The issue detail read, whether direct or carried by its cold landing. */
function issueReadOf(url: URL): string | undefined {
  const detail = /^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1];
  return detail !== undefined ? decodeURIComponent(detail) : issueLandingKey(url);
}

// Timer-driven reads are counted separately from refreshes caused by a write.
const TIMED_POLLS: readonly string[] = ["/api/v1/credential-requests", "/api/v1/agents/states"];

/** The intervals of `TIMED_POLLS`, which two constants hold apart (`pending.ts` says why). */
const POLL_INTERVALS_MS: readonly number[] = [CREDENTIAL_POLL_INTERVAL_MS, AGENT_REGISTRY_POLL_MS];

/** The header `tagTimedPolls` puts on a read that a page starts on a poll's own timer. */
const TIMED_POLL_HEADER = "x-dispatch-e2e-timed-poll";

/** Where `tagTimedPolls` counts, on the page's `window`, the poll intervals it has wrapped: each
 *  one the credential list's query starts, and each one a query of the states read starts, one
 *  query per chunk of the sessions and roles the page draws. */
const TIMED_POLL_COUNT = "dispatchE2eTimedPollIntervals";

/**
 * Tags each read `page` starts on a poll's own timer, so a counted window can leave those reads
 * out and still count the same paths whenever anything else sends them. A poll's read starts
 * inside its timer's callback, before the callback returns: the interval calls `Query.fetch`,
 * which runs the query function at once (`createRetryer`'s `start`), and the query function
 * reaches `fetch` through `DispatchApiClient.read`, `exchange` and `answered` with no `await`
 * before it. So the script wraps the page's `setInterval`: while the callback of an interval of
 * `POLL_INTERVALS_MS` runs, every `fetch` the page starts carries `TIMED_POLL_HEADER`. A read a
 * write sets off starts elsewhere - in the event feed's batch timeout, a render or an effect - and
 * carries none. The script is added after `page.clock.install()`, whose own script runs first, so
 * it wraps the clock's `setInterval`; `TIMED_POLL_COUNT` says whether it did.
 */
async function tagTimedPolls(page: Page): Promise<void> {
  await page.addInitScript(
    ({ count, delays, header }) => {
      let running = 0;
      const wrapped = { started: 0 };
      Object.assign(window, { [count]: wrapped });
      const setIntervalOf = window.setInterval;
      window.setInterval = ((handler: TimerHandler, timeout?: number, ...rest: unknown[]) => {
        if (typeof handler !== "function" || !delays.includes(Number(timeout))) {
          return setIntervalOf(handler, timeout, ...rest);
        }
        const callback = handler;
        wrapped.started += 1;
        const timed = (...args: unknown[]) => {
          running += 1;
          try {
            callback(...args);
          } finally {
            running -= 1;
          }
        };
        return setIntervalOf(timed, timeout, ...rest);
      }) as typeof window.setInterval;
      const fetchOf = window.fetch;
      window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
        if (running === 0) return fetchOf(input, init);
        const headers = new Headers(
          init?.headers ?? (input instanceof Request ? input.headers : undefined)
        );
        headers.set(header, "1");
        return fetchOf(input, { ...init, headers });
      }) as typeof window.fetch;
    },
    { count: TIMED_POLL_COUNT, delays: POLL_INTERVALS_MS, header: TIMED_POLL_HEADER }
  );
}

/** What one page sends: its GETs under `/api/` since the last `reset`, every read of one issue's
 *  detail since the page opened, and whether any request is still in flight. The event feed rides
 *  the page's live socket (`/ws/live`). Playwright can report the socket's upgrade as a request
 *  that stays in flight for as long as the socket is open, so a request whose path starts with
 *  `/ws/` is left out of the requests in flight (`isLiveSocket`), and no count here holds it. */
interface Traffic {
  /** Path and query of each GET under `/api/` since the last `reset`, but a poll a page whose
   *  polls are tagged (`tagTimedPolls`) sent on its own timer. */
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
    const timedPoll =
      request.headers()[TIMED_POLL_HEADER] === "1" && TIMED_POLLS.includes(url.pathname);
    if (!timedPoll) gets.push(`${url.pathname}${url.search}`);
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
  // party, whose name comes in the registry's states read of the sessions the page draws; a
  // component, read with its project's architecture; and a block, read with the document holding
  // it. A page that read once per party, per component or per block at the mount would be over
  // the budget below, which a body of issue references alone would never notice.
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
    // Each of the 50 links draws its status mark and its key, with no title, and is named by its
    // key, its status's words and its title, `CORE-<n>, Triage, Budget reference <nn>`. A body of
    // two or more references draws no card, so no title is drawn anywhere in the turns.
    await expect(
      turns.getByRole("link", { name: /^CORE-\d+, Triage, Budget reference \d\d$/ })
    ).toHaveCount(50, { timeout: 60_000 });
    await expect(turns.locator('a[data-dispatch-ref] svg[data-status-glyph="○"]')).toHaveCount(50);
    await expect(turns).not.toContainText("Budget reference");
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

    // A change the page shows still lands: a referenced issue's new title in its reference's
    // name ...
    const renamed = `${targets[0]?.title ?? ""} renamed`;
    await patchIssue(targets[0]?.key ?? "", { title: renamed }, bob);
    await expect(
      turns.getByRole("link", { exact: true, name: `${targets[0]?.key ?? ""}, Triage, ${renamed}` })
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

/** The page the two rows below read: the Conversation of an issue whose one message, bob's,
 *  cites 50 issues of CORE by their bare addresses after a line of words. A body with words beside
 *  its references draws no card, so what the page reads is what its references read. */
async function seedCitations() {
  await createProject({ key: "CORE", name: "Core" });
  const pad = (index: number) => String(index + 1).padStart(2, "0");
  const targets = await createIssues(50, (index) => ({
    project: "CORE",
    title: `Cited issue ${pad(index)}`,
  }));
  const source = await createIssue({ project: "CORE", title: "Citing source" });
  const addresses = targets.map((target) => `dispatch://${target.key}`);
  await createMessage(
    source.key,
    { body: ["The issues this one waits on:", ...addresses].join("\n") },
    bob
  );
  return { source, targets };
}

/** The reads of each of `issues`' summaries among `gets`, sorted. */
function summaryReads(gets: readonly string[], issues: readonly { key: string }[]): string[] {
  const paths = new Set(issues.map(({ key }) => `/api/v1/issues/${key}/summary`));
  return gets.filter((get) => paths.has(get)).sort();
}

/** GETs under `/api/` the citing page sends loaded cold, a poll's own tick left out
 *  (`tagTimedPolls`): its landing, two event reads, the Conversation's first page of comment
 *  threads (`?order=activity`), which no landing carries, and the scoped shell's direct
 *  waiting-count, credential and displayed-session states reads. */
const COLD_LOAD_GETS = 7;

/** GETs under `/api/` the citing page sends when the reader reaches it in the app from the
 *  project's issues (`navigateInApp`), a poll's own tick left out (`tagTimedPolls`): the 50
 *  summaries, the 10 reads the page sends of its issue whatever the message cites, and the scoped
 *  read of the message's author. The issue reads each use their own route, since no landing is
 *  read on the way: the issue, its asks with their threads and without, its comments and the
 *  Conversation's first page of comment threads (`?order=activity`) beside them, its messages,
 *  handoffs and subscribers, and its first event past the reader's read mark and its newest.
 *  The shell's reads, the reader's state and the project's architecture sources are the project's
 *  issues' own, which their landing carried, and are not read again. */
const IN_APP_LOAD_GETS = 61;

// The status mark adds no read to a page's first load, since each cited issue's mark comes with the
// summary its name is read from: one summary read of each cited issue, and none for its mark. A
// cold load's landing now carries the summary of each issue the page's texts cite
// (`page.issue.cited`, at most `landingCitedMax`, 64, in
// `packages/envoy/internal/dispatch/api/landing_names.go`), so the claim is held where no landing
// seeds the page: the page reached in the app from the project's issues, which cite none of the 50,
// where each of its reads is its own route's, with its count of reads as measured
// (`IN_APP_LOAD_GETS`). The cold load makes the same claim over the request it now sends: no
// summary read at all, and its count (`COLD_LOAD_GETS`). The two loads are two documents of one
// page, one after the other, so one seed serves both and neither load's cache holds what the other
// read.
// A tick of the credential list's or the agent registry's 15 s poll is no read of either load: the
// page's clock is installed and the polls' reads tagged in each document, as the status writes row
// does, so a load that takes past 15 s counts the same.
// SLOW(>=2s): seeding 51 issues, then a page drawing 50 references twice - loaded cold, and reached
// in the app from the project's issues, where each reference reads its target - each load waited
// out to half a second of quiet traffic.
test(`first load: a page citing 50 issues, reached in the app, sends one summary read of each, so the status mark adds no read, and ${IN_APP_LOAD_GETS} reads in all; loaded cold, it sends none of the 50, which its landing carries, and ${COLD_LOAD_GETS} reads in all`, async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const { source, targets } = await seedCitations();
  const address = `/issues/${source.key}/conversation`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    await page.clock.install();
    await tagTimedPolls(page);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    /** Waits until the page draws its 50 references, each named, and its traffic is quiet, then
     *  answers the GETs since the last `reset`. */
    const loaded = async (): Promise<string[]> => {
      // Each reference is named by its issue's title once its summary is read, at either commit:
      // after its key in its words before the mark, and in its accessible name, after its key and
      // its status's words, since.
      await expect(
        turns.getByRole("link", { name: /^CORE-\d+(, Triage,)? Cited issue \d\d$/ })
      ).toHaveCount(50, { timeout: 60_000 });
      await settled(traffic);
      // The credential poll has started its timer in this document by now; none wrapped would
      // mean a tick's read is counted, and the row would only fail more often, never less.
      expect(
        await page.evaluate(
          (count) =>
            (window as unknown as Record<string, { started: number } | undefined>)[count]?.started,
          TIMED_POLL_COUNT
        ),
        "poll intervals the timed-poll tag wrapped"
      ).toBeGreaterThan(0);
      return [...traffic.gets];
    };

    await page.goto(address);
    const coldLoad = await loaded();
    const coldDrawnScope = await drawnScope(page);
    const coldScope = requestedScope(
      coldLoad.map((path) => {
        const url = new URL(path, page.url());
        return { pathname: url.pathname, search: url.search };
      })
    );
    expect(
      coldScope.sessions,
      "the cold scoped read names exactly the sessions the page draws"
    ).toEqual(coldDrawnScope.sessions);
    expect(coldScope.roles).toEqual(coldDrawnScope.roles);
    await writeFile(testInfo.outputPath("cold-load-gets.txt"), `${coldLoad.join("\n")}\n`);
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ at the cold load: ${coldLoad.length}`
    );

    // A new document at the project's issues, whose landing carries no summary of the 50, and
    // from there the page, reached in the app with no landing.
    await page.goto("/projects/CORE/issues");
    await expect(
      page.getByTestId("issues-table-scroll").locator("[data-issue-row]").first()
    ).toBeVisible();
    await settled(traffic);
    traffic.reset();
    await navigateInApp(page, address);
    const inAppLoad = await loaded();
    // loaded() settled the references and traffic before this one-time scope snapshot.
    const inAppDrawnScope = await drawnScope(page);
    const inAppScope = requestedScope(
      inAppLoad.map((path) => {
        const url = new URL(path, page.url());
        return { pathname: url.pathname, search: url.search };
      })
    );
    expect(
      inAppScope.sessions,
      "the in-app scoped read names exactly the sessions the page draws"
    ).toEqual(inAppDrawnScope.sessions);
    expect(inAppScope.roles).toEqual(inAppDrawnScope.roles);
    await writeFile(testInfo.outputPath("in-app-load-gets.txt"), `${inAppLoad.join("\n")}\n`);
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ at the load reached in the app: ${inAppLoad.length}`
    );

    expect(
      summaryReads(coldLoad, targets),
      "summary reads of the cited issues at the cold load, whose landing carries each cited issue's summary (`page.issue.cited`)"
    ).toEqual([]);
    expect(coldLoad.length, `GETs at the cold load, by path:\n${byPath(coldLoad)}`).toBe(
      COLD_LOAD_GETS
    );
    expect(
      coldLoad.map((path) => new URL(path, page.url()).pathname).sort(),
      `the cold load's complete read inventory:\n${coldLoad.join("\n")}`
    ).toEqual(
      [
        "/api/v1/agents/states",
        "/api/v1/credential-requests",
        `/api/v1/issues/${source.key}/comments`,
        `/api/v1/issues/${source.key}/events`,
        `/api/v1/issues/${source.key}/events`,
        "/api/v1/landing",
        "/api/v1/me/asks/waiting-count",
      ].sort()
    );
    expect(
      summaryReads(inAppLoad, targets),
      "summary reads of the cited issues at the load reached in the app"
    ).toEqual(targets.map(({ key }) => `/api/v1/issues/${key}/summary`).sort());
    expect(
      inAppLoad.length,
      `GETs at the load reached in the app, by path:\n${byPath(inAppLoad)}`
    ).toBe(IN_APP_LOAD_GETS);
    const inAppSummaries = new Set(summaryReads(inAppLoad, targets));
    expect(
      inAppLoad.filter((path) => !inAppSummaries.has(path)).sort(),
      `the in-app load's complete non-summary read inventory:\n${inAppLoad.join("\n")}`
    ).toEqual(
      [
        `/api/v1/issues/${source.key}`,
        `/api/v1/issues/${source.key}/comments`,
        `/api/v1/issues/${source.key}/comments?limit=${MAX_THREAD_PAGE_LIMIT}&order=activity`,
        `/api/v1/issues/${source.key}/asks?state=all`,
        `/api/v1/issues/${source.key}/subscribers`,
        `/api/v1/issues/${source.key}/asks?state=all&thread=1`,
        `/api/v1/issues/${source.key}/messages`,
        `/api/v1/issues/${source.key}/handoffs`,
        `/api/v1/issues/${source.key}/events?after=0&limit=1`,
        `/api/v1/issues/${source.key}/events?limit=1&order=desc`,
        `/api/v1/agents/states?id=${encodeURIComponent(bob.actor.id)}`,
      ].sort()
    );
  } finally {
    await alice.close();
  }
});

// A status change of a cited issue costs no more reads than a title change of it, since the summary
// that names a cited issue is read again on either. A status write also refreshes what counts work
// by its status whatever the page cites - the rail's priority counts (`["priorities"]`,
// `web/src/api/event-refresh.ts`) - so the title change it is held to is measured beside the same
// status write to an issue the page does not cite. Its negative controls: an issue the page comes
// to cite after its first load has its summary read once, and the control rows below, where a move
// sets off a read of a poll's path and the row fails.
/**
 * The status writes row, whole. Its windows count every GET but a poll's read that the page sent
 * on the poll's own timer (`tagTimedPolls`, `TIMED_POLLS`). `setOff`, for the control rows, is a
 * path of `TIMED_POLLS` the page reads once more as soon as each move shows: a read the move sets
 * off, on no timer, which the move's window counts.
 */
async function statusWrites(browser: Browser, testInfo: TestInfo, setOff?: string): Promise<void> {
  const { source, targets } = await seedCitations();
  const cited = targets[0];
  if (cited === undefined) throw new Error("setup: no cited issue");
  const uncited = await createIssue({ project: "CORE", title: "Uncited issue" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    // The scheduler's trailing window is fired on this clock rather than waited out.
    await page.clock.install();
    await tagTimedPolls(page);
    await page.goto(`/issues/${source.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(
      turns.getByRole("link", { name: /^CORE-\d+, Triage, Cited issue \d\d$/ })
    ).toHaveCount(50, { timeout: 60_000 });
    await eventBarrier(page, traffic, source.key, source.title);
    await drainRefreshWindow(page, traffic);
    // Both polls have started their timers by now; none wrapped would mean every poll read is
    // counted, and the row would only fail more often, never less.
    expect(
      await page.evaluate(
        (count) =>
          (window as unknown as Record<string, { started: number } | undefined>)[count]?.started,
        TIMED_POLL_COUNT
      ),
      "poll intervals the timed-poll tag wrapped"
    ).toBeGreaterThan(0);
    const named = (words: string, title: string) =>
      turns.getByRole("link", { exact: true, name: `${cited.key}, ${words}, ${title}` });
    /** The GETs `write` sends, from its first write until the window it leaves is drained.
     *  `write` waits for what it changes to show, which only its last event can bring. */
    const windowOf = async (write: () => Promise<void>): Promise<string[]> => {
      traffic.reset();
      await write();
      await drainRefreshWindow(page, traffic);
      return [...traffic.gets];
    };
    const issueReads = (gets: readonly string[]) =>
      gets.filter((get) => get.startsWith("/api/v1/issues/"));

    const renaming = await windowOf(async () => {
      await patchIssue(cited.key, { title: `${cited.title} renamed` }, bob);
      await expect(named("Triage", `${cited.title} renamed`)).toHaveCount(1);
    });
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ after a rename: ${renaming.length}`
    );

    for (const { before, glyph, status, words } of [
      { before: "Triage", glyph: "◐", status: "in_progress", words: "In progress" },
      { before: "In progress", glyph: "✓", status: "done", words: "Done" },
    ] as const) {
      const title = `${cited.title} renamed before ${status}`;
      // The same status write to the uncited issue, then a rename of the cited one, which shows
      // only once the event before it was handled too.
      const owed = await windowOf(async () => {
        await patchIssue(uncited.key, { status }, bob);
        await patchIssue(cited.key, { title }, bob);
        await expect(named(before, title)).toHaveCount(1);
      });
      const moving = await windowOf(async () => {
        await patchIssue(cited.key, { status }, bob);
        const reference = named(words, title);
        await expect(reference).toHaveCount(1);
        await expect(reference.locator("svg[data-status-glyph]")).toHaveAttribute(
          "data-status-glyph",
          glyph
        );
        if (setOff !== undefined) {
          await page.evaluate((path) => {
            void fetch(path);
          }, setOff);
        }
      });
      console.log(
        `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ after the move to ${status}: ${moving.length}; after a rename beside the uncited issue's move: ${owed.length}`
      );
      expect(
        moving.length,
        `GETs after the move to ${status}, by path:\n${byPath(moving)}\nafter a rename beside the uncited issue's move:\n${byPath(owed)}`
      ).toBeLessThanOrEqual(owed.length);
      // Of an issue, the move reads what the rename read: the cited issue's summary.
      expect(issueReads(moving), `issue reads after the move to ${status}`).toEqual(
        issueReads(renaming)
      );
    }

    const fresh = await createIssue({ project: "CORE", title: "Newly cited issue" });
    await createMessage(source.key, { body: `Next, dispatch://${fresh.key} goes out.` }, bob);
    await expect(
      turns.getByRole("link", { exact: true, name: `${fresh.key}, Triage, ${fresh.title}` })
    ).toHaveCount(1);
    await drainRefreshWindow(page, traffic);
    expect(summaryReads(traffic.gets, [fresh]), "summary reads of the newly cited issue").toEqual([
      `/api/v1/issues/${fresh.key}/summary`,
    ]);
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): seeding 52 issues, an event barrier, and seven writes in five windows, each drained
// to half a second of quiet traffic.
test("status writes: moving and closing a cited issue each send no more reads than renaming it, and a newly cited issue's summary is read once", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await statusWrites(browser, testInfo);
});

// The status writes row's negative control, for each poll's path: the page reads the path once
// more as soon as the move to in_progress shows, a read the move sets off and no timer does, and
// the row fails on the move's count. A row that left the path out of its windows whatever sent it
// would pass here.
for (const path of TIMED_POLLS) {
  // SLOW(>=2s): the status writes row up to its first move: seeding 52 issues, an event barrier
  // and three windows.
  test(`status writes' control: a read of ${path} that a move sets off counts against the move, and the row fails`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(120_000);
    const failure = await statusWrites(browser, testInfo, path).then(
      () => undefined,
      (error: unknown) => error
    );
    const message = failure instanceof Error ? failure.message : String(failure);
    console.log(
      `REFETCH-BUDGET-CONTROL [${testInfo.project.name}] ${path}: ${message.replaceAll("\n", " | ")}`
    );
    expect(failure, "the status writes row fails").toBeInstanceOf(Error);
    // The failure is the first move's count, and the move's window holds the read it set off.
    const [moved = ""] = message.split("\nafter a rename");
    expect(moved).toContain("GETs after the move to in_progress, by path:");
    expect(moved).toMatch(new RegExp(`^1 × ${path}$`, "m"));
  });
}

test("sidebar: an issue event while the sidebar's first reads are in flight discards none of them", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const subject = await createIssue({ project: "OTHER", title: "Sidebar subject" });
  // One question waiting on alice, on an issue the event below does not touch, so her Inbox number
  // is drawn only once the held count answer has landed: with nothing waiting it reads `Inbox`
  // alone, as it does before any answer.
  const elsewhere = await createIssue({ project: "CORE", title: "Waiting elsewhere" });
  await createAsk(elsewhere.key, { question: "Alice's decision" }, bob);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    const reads = {
      pinned: (url: URL) =>
        url.pathname === "/api/v1/issues" && url.searchParams.get("pinned") === "true",
      projects: (url: URL) => url.pathname === "/api/v1/projects",
      waitingCount: (url: URL) => url.pathname === "/api/v1/me/asks/waiting-count",
    };
    type Read = keyof typeof reads;
    const sent: Record<Read, number> = { pinned: 0, projects: 0, waitingCount: 0 };
    page.on("request", (request) => {
      if (request.method() !== "GET") return;
      const url = new URL(request.url());
      for (const name of Object.keys(reads) as Read[]) {
        if (reads[name](url)) sent[name] += 1;
      }
    });
    // Pinned and projects are landing parts; the waiting count is always a direct read.
    // Leave both lists unread so all three requests can be held while the event arrives.
    await landingWithout(page, "pinned_issues", "projects");
    // The first request of each is answered by the server now and held on the wire, so the body
    // that lands is older than the event below; any later one goes straight through.
    const release = Promise.withResolvers<void>();
    const arrived = (Object.keys(reads) as Read[]).map((name) => {
      const reached = Promise.withResolvers<void>();
      let routed = 0;
      return {
        reached: reached.promise,
        route: page.route(reads[name], async (route) => {
          routed += 1;
          if (routed > 1) {
            await route.fallback();
            return;
          }
          const response = await route.fetch();
          reached.resolve();
          await release.promise;
          // A page that drops this request once the event arrives leaves its answer nowhere to
          // land.
          await route.fulfill({ response }).catch(() => undefined);
        }),
      };
    });
    await Promise.all(arrived.map(({ route }) => route));

    await page.clock.install();
    await page.goto(`/issues/${subject.key}`);
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await Promise.all(arrived.map(({ reached }) => reached));
    // A title change moves none of the three: the issue is in no pinned row, holds no open ask,
    // and a title moves no count of asks.
    await eventBarrier(page, traffic, subject.key, subject.title);
    release.resolve();

    await expect(inboxCountBadge(page)).toHaveText(inboxCountText(1));
    await expect(navigation.locator('a[href="/projects/OTHER"]')).toBeVisible();
    await expect(navigation.locator('a[href="/projects/CORE"]')).toBeVisible();
    await drainRefreshWindow(page, traffic);
    console.log(
      `REFETCH-SIDEBAR [${testInfo.project.name}] requests sent: waiting count ${sent.waitingCount}, pinned ${sent.pinned}, projects ${sent.projects}`
    );
    expect(sent).toEqual({ pinned: 1, projects: 1, waitingCount: 1 });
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
