/** Check c-quiet of the Issues list contract (verification.md v15, plan v22): `/issues`, open in the
 *  view all in the one board order as R and scrolled until three pages are loaded, reads the list
 *  only for what an event can change: none in five minutes with no write; the changed page once
 *  for a retitle; none for an event of C, also one that would move an issue into the view triage;
 *  the arriving issue and the moved issue once per changed page; none while hidden and each marked
 *  page once when shown; and, filtered by L in the order by last update with two pages loaded, at
 *  most one read of each loaded page for a comment on an unloaded issue with L, after which both
 *  loaded pages equal the server's fresh reads of them, and none for a comment on an issue
 *  without L.
 *
 *  One row, in `test.step` sections, as plan v22 says. It first runs all six steps on the home
 *  page `/`, which draws no issue list, with every write the steps on `/issues` make, step 6's two
 *  comments included, and counts the requests of each closed-list query in each step there. It
 *  saves each field those writes change and writes it back through the API before the list phase,
 *  outside every measured window: a title, a status, an issue's place between its original global
 *  neighbours, and A's default repository, which each step's barrier writes. Baseline comments
 *  are withdrawn through the API too. Their history and the `updated_at` times every write moves
 *  stay: the server keeps those, and no route sets them.
 *  Then a fresh signed-in browser context of R runs all six steps on `/issues`, once the traffic of
 *  its setup has settled. Nothing passes between rows: the counts and the data are this row's.
 *
 *  Every request a page sends is recorded with the query that sent it. The shell's queries are a
 *  closed list (`SHELL_QUERIES`): the queries `features/sidebar/Sidebar.tsx` starts and the
 *  deployment health read of `features/shell/DeploymentResilience.tsx`, each with its query key and
 *  the route and parameters it sends, read from the code at this head (no request names its query
 *  key on the wire here, since #7269's read-purpose header has not merged). On `/issues` a
 *  closed-list request counts as the shell's up to the same step's count on `/`, each one beyond
 *  it counts as a read of the list, and so does every request of any other query, whatever its
 *  route or parameters. One closed-list query runs on a timer: the credential-requests read
 *  (`credential-pending`) asks again every `CREDENTIAL_POLL_INTERVAL_MS` while its answer holds a
 *  request, so its count in a step depends on how long the step lasts. On each page, a read of it
 *  sent at least `CREDENTIAL_POLL_INTERVAL_MS` less 1 s after that page's previous read of it is
 *  the shell's timer, in any step: it counts on neither side and is attached apart, as the
 *  timer's. A page's first read of it, and one sent sooner, count by the step rule above. No other
 *  request is left out of either count.
 *
 *  A write "from another session" is alice's, through the API. A step ends once the page's live
 *  socket has delivered a later `project.updated` event of A (`eventsDelivered`), written on both
 *  pages alike, its projects refetch has answered with that barrier's repository while visible,
 *  and the page has had no request in flight for longer than the scheduler's minimum interval.
 *  A socket delivers in order, so every event of the step's writes has reached the page by then;
 *  the list reads nothing for a project's update (the plan's row E24). While hidden, the barrier
 *  waits for the frame and quiet only: the scheduler holds every refetch until the page is shown.
 *  @stack real the server's live socket delivers each write's event to the page, with what the
 *  list's refresh rule decides by, and the server answers each page the list reads again */
import { setTimeout as sleep } from "node:timers/promises";

import { sessionLabel } from "@legion/contracts/actor-label";
import type { APIRequestContext } from "@playwright/test";

import {
  inboxQuery,
  myRepliesCountQuery,
  prioritySummaryQuery,
  projectsQuery,
  userAgentStateQuery,
  whoAmIQuery,
} from "../web/src/api/queries";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { Project } from "../web/src/api/types";
import {
  CREDENTIAL_POLL_INTERVAL_MS,
  credentialPendingQuery,
} from "../web/src/features/credentials/pending";
import {
  createComment,
  deleteComment,
  getIssue,
  type IssueListV2Page,
  listIssuesV2,
  patchIssue,
  putProjectDefaultRepository,
} from "./api";
import {
  drawnEntries,
  entriesOf,
  type IssuesListSeed,
  isListRead,
  LIST_LABEL,
  LIST_PAGE,
  LIST_PROJECTS,
  LIST_READER,
  type ListShape,
  listIdentity,
  listQuery,
  listRow,
  listRows,
  literally,
  pickListControl,
  projectOf,
  readList,
  referenceIssues,
  rowKeys,
  scrollListToTop,
  seedIssuesList,
  viewChip,
  watchListReads,
} from "./issues-list-seed";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Page, type TestInfo, test } from "./test";
import { watchApiRequests } from "./traffic";
import { asUser } from "./users";

/** One query of the shell's closed list: what the check calls it, the query key that sends it,
 *  the route and parameters it sends, and how a request is known to be it. */
interface ShellQuery {
  readonly name: string;
  readonly key: string;
  readonly route: string;
  readonly sends: (url: URL) => boolean;
}

/** The shell's credential-requests read, part of the inbox count: the one closed-list query that
 *  runs on a timer (`CREDENTIAL_POLL_INTERVAL_MS`). */
const CREDENTIAL_READ: ShellQuery = {
  key: JSON.stringify(credentialPendingQuery().queryKey),
  name: "the inbox count: the credential requests",
  route: "GET /api/v1/credential-requests?approver=me",
  sends: (url) => url.pathname === "/api/v1/credential-requests" && url.search === "?approver=me",
};

/** How long after a page's previous credential-requests read a read of it is the shell's timer: a
 *  second under the timer's interval, so a tick the browser runs a little early is still one. */
const CREDENTIAL_TIMER_MS = CREDENTIAL_POLL_INTERVAL_MS - 1_000;

/** The shell's closed list of queries, from `features/sidebar/Sidebar.tsx` (the inbox, the
 *  pinned issues, the projects, the priority summary, the inbox count - `useInboxCount`, which
 *  reads the unread threads, the inbox, the signed-in person and the credential requests - the
 *  user's agent state and the pinned agents, which read one query) and
 *  `features/shell/DeploymentResilience.tsx`'s deployment health read. */
const SHELL_QUERIES: readonly ShellQuery[] = [
  {
    key: JSON.stringify(inboxQuery().queryKey),
    name: "the inbox",
    route: "GET /api/v1/inbox",
    sends: (url) => url.pathname === "/api/v1/inbox" && url.search === "",
  },
  {
    key: JSON.stringify(["issues", "pinned"]),
    name: "the pinned issues",
    route: "GET /api/v1/issues?pinned=true",
    sends: (url) => url.pathname === "/api/v1/issues" && url.search === "?pinned=true",
  },
  {
    key: JSON.stringify(projectsQuery().queryKey),
    name: "the projects",
    route: "GET /api/v1/projects",
    sends: (url) => url.pathname === "/api/v1/projects" && url.search === "",
  },
  {
    key: JSON.stringify(prioritySummaryQuery().queryKey),
    name: "the priority summary",
    route: "GET /api/v1/priorities?summary=true",
    sends: (url) => url.pathname === "/api/v1/priorities" && url.search === "?summary=true",
  },
  {
    key: JSON.stringify(myRepliesCountQuery().queryKey),
    name: "the inbox count: the unread threads",
    route: "GET /api/v1/me/replies?kind=reply,agent&limit=1",
    sends: (url) =>
      url.pathname === "/api/v1/me/replies" &&
      [...url.searchParams].length === 2 &&
      url.searchParams.get("kind") === "reply,agent" &&
      url.searchParams.get("limit") === "1",
  },
  CREDENTIAL_READ,
  {
    key: JSON.stringify(whoAmIQuery().queryKey),
    name: "the inbox count: the signed-in person",
    route: "GET /auth/whoami",
    sends: (url) => url.pathname === "/auth/whoami" && url.search === "",
  },
  {
    key: JSON.stringify(userAgentStateQuery().queryKey),
    name: "the user's agent state and the pinned agents",
    route: "GET /api/v1/me/agents/state",
    sends: (url) => url.pathname === "/api/v1/me/agents/state" && url.search === "",
  },
  {
    key: "none: the fetch of deploymentChanged (features/shell/DeploymentResilience.tsx)",
    name: "the deployment health read",
    route: "GET /api/v1/dashboard/builds",
    sends: (url) => url.pathname === "/api/v1/dashboard/builds" && url.search === "",
  },
];

/** How long the page sends nothing before a step's edge: beyond the scheduler's deferred fetch. */
const EDGE_QUIET_MS = MIN_REFETCH_INTERVAL_MS * 2;

/** Each quiet observation of step 1: five real minutes. */
const QUIET_OBSERVATION_MS = 300_000;

/** The list step 6 opens: L, in the order by last update. */
const LABELLED_BY_UPDATE: ListShape = { label: [LIST_LABEL], sort: "-updated" };

/** Where a step runs: the home page, whose counts are the shell's, or the list. */
type Surface = "/" | "/issues";

/** One request a page sent, on the surface and in the step it was sent in, and whether it is the
 *  shell's credential-requests timer (`CREDENTIAL_TIMER_MS`). */
interface Sent {
  readonly at: number;
  readonly surface: Surface;
  readonly step: string;
  readonly method: string;
  readonly url: URL;
  readonly timer: boolean;
}

/** This row's record: every request of both surfaces, the steps in order, and how many barrier
 *  writes it made. */
interface Ledger {
  readonly sent: Sent[];
  readonly steps: string[];
  barriers: number;
}

/** What one step counts on `/issues`, against the same step on `/`. */
interface StepCount {
  readonly step: string;
  readonly shell: readonly {
    readonly name: string;
    readonly key: string;
    readonly route: string;
    readonly home: number;
    readonly list: number;
    readonly beyond: number;
  }[];
  /** The credential-requests reads of the shell's timer on each surface, counted apart: they are
   *  in neither side's count of `shell`. */
  readonly timer: { readonly key: string; readonly home: number; readonly list: number };
  /** Each request of `/issues` outside the closed list, `METHOD /path?query`. */
  readonly others: readonly string[];
  /** The reads of the list: every request outside the closed list, and each closed-list request
   *  beyond the step's count on `/`. */
  readonly listReads: number;
}

/** One surface's page, with every query request it sends (`fetch` and `xhr`, whatever the route)
 *  recorded in the ledger on its surface and in the step it was sent in. */
interface SurfaceRun {
  /** Opens the surface and waits for its navigation and setup traffic to settle. */
  open(): Promise<void>;
  /** Ends the step running and starts `step`, once the page has gone quiet.
   *  A step is asserted on once the next has started. */
  enter(step: string): Promise<void>;
  /** Writes an event the page's socket delivers after every event before it, and waits for
   *  its projects refetch while visible, then quiet; hidden pages defer every refetch. */
  eventsDelivered(): Promise<void>;
}

function watchSurface(page: Page, surface: Surface, ledger: Ledger): SurfaceRun {
  let step = "setup";
  let lastCredentialRead: number | undefined;
  const frames: { at: number; text: string }[] = [];
  const traffic = watchApiRequests(page);
  page.on("request", (request) => {
    if (request.resourceType() !== "fetch" && request.resourceType() !== "xhr") return;
    const at = Date.now();
    const method = request.method();
    const url = new URL(request.url());
    let timer = false;
    if (method === "GET" && CREDENTIAL_READ.sends(url)) {
      timer = lastCredentialRead !== undefined && at - lastCredentialRead >= CREDENTIAL_TIMER_MS;
      lastCredentialRead = at;
    }
    ledger.sent.push({ at, method, step, surface, timer, url });
  });
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framereceived", (frame) => {
      frames.push({ at: Date.now(), text: String(frame.payload) });
    });
  });

  const quiet = () =>
    expect
      .poll(() => traffic.quietFor(EDGE_QUIET_MS), {
        intervals: [100],
        message: `${surface} never went quiet`,
        timeout: 30_000,
      })
      .toBe(true);

  return {
    enter: async (next) => {
      await quiet();
      if (!ledger.steps.includes(next)) ledger.steps.push(next);
      step = next;
    },
    eventsDelivered: async () => {
      ledger.barriers += 1;
      const repository = `acme/list-barrier-${ledger.barriers}`;
      // Each step awaits its visibility changes before this barrier, never during it.
      const refetched = (await page.evaluate(() => document.hidden))
        ? undefined
        : page.waitForResponse(async (response) => {
            const url = new URL(response.url());
            if (
              response.request().method() !== "GET" ||
              url.pathname !== "/api/v1/projects" ||
              url.search !== ""
            ) {
              return false;
            }
            const projects = (await response.json()) as Project[];
            return projects.some(
              (project) => project.key === LIST_PROJECTS.a && project.default_repo === repository
            );
          });
      const since = Date.now();
      await putProjectDefaultRepository(LIST_PROJECTS.a, repository);
      await expect
        .poll(
          () =>
            frames.some(
              (frame) =>
                frame.at >= since &&
                frame.text.includes("project.updated") &&
                frame.text.includes(LIST_PROJECTS.a)
            ),
          { message: `${surface}'s live socket delivered the barrier's project.updated` }
        )
        .toBe(true);
      await refetched;
      await quiet();
    },
    open: async () => {
      await page.goto(surface);
      await expect(page.getByRole("complementary", { name: "Navigation" })).toBeVisible();
      await quiet();
    },
  };
}

/** The requests of `surface` in `step`. */
function sentIn(ledger: Ledger, surface: Surface, step: string): Sent[] {
  return ledger.sent.filter((one) => one.surface === surface && one.step === step);
}

function countStep(ledger: Ledger, step: string): StepCount {
  const home = sentIn(ledger, "/", step);
  const list = sentIn(ledger, "/issues", step);
  const homeSent = home.filter((one) => !one.timer);
  const listSent = list.filter((one) => !one.timer);
  const shell = SHELL_QUERIES.map((query) => {
    const homeCount = homeSent.filter((one) => one.method === "GET" && query.sends(one.url)).length;
    const listCount = listSent.filter((one) => one.method === "GET" && query.sends(one.url)).length;
    return {
      beyond: Math.max(0, listCount - homeCount),
      home: homeCount,
      key: query.key,
      list: listCount,
      name: query.name,
      route: query.route,
    };
  });
  const others = listSent
    .filter((one) => one.method !== "GET" || !SHELL_QUERIES.some((query) => query.sends(one.url)))
    .map((one) => `${one.method} ${one.url.pathname}${one.url.search}`);
  return {
    listReads: others.length + shell.reduce((sum, query) => sum + query.beyond, 0),
    others,
    shell,
    step,
    timer: {
      home: home.length - homeSent.length,
      key: CREDENTIAL_READ.key,
      list: list.length - listSent.length,
    },
  };
}

/** Each closed-list query `/issues` sent more often in a step than `/` did, with how many. */
function beyondShell(counted: StepCount): string[] {
  return counted.shell
    .filter((query) => query.beyond > 0)
    .map((query) => `${query.name} ${query.key}: ${query.list} against ${query.home} on /`);
}

/** Holds that `/issues` made no read of the list in `step`. */
function expectNoListRead(ledger: Ledger, step: string): void {
  const counted = countStep(ledger, step);
  expect(
    counted.listReads,
    `step ${step} makes no read of the list; beyond the shell: ${beyondShell(counted).join("; ")}; other queries: ${counted.others.join(", ")}`
  ).toBe(0);
}

/** Holds that every read of the list in `step` was a read of a page of `list` at one of
 *  `offsets`, each read at most once, or each read exactly once. */
function expectReadsOf(
  ledger: Ledger,
  step: string,
  list: string,
  offsets: readonly number[],
  each: "at most once" | "exactly once"
): void {
  const counted = countStep(ledger, step);
  expect(beyondShell(counted), `step ${step}: no closed-list query beyond /`).toEqual([]);
  const pages = sentIn(ledger, "/issues", step).filter((one) => isListRead(one.url, one.method));
  expect(
    counted.others.length,
    `step ${step}: each read of the list reads a page of it (${counted.others.join(", ")})`
  ).toBe(pages.length);
  expect(
    pages.map((one) => listIdentity(one.url)).filter((identity) => identity !== list),
    `step ${step}: no read of another list`
  ).toEqual([]);
  const times = new Map<number, number>();
  for (const one of pages) {
    const offset = Number(one.url.searchParams.get("offset") ?? "0");
    times.set(offset, (times.get(offset) ?? 0) + 1);
  }
  expect(
    [...times.keys()].filter((offset) => !offsets.includes(offset)),
    `step ${step}: no read of a page it does not change`
  ).toEqual([]);
  for (const offset of offsets) {
    const read = times.get(offset) ?? 0;
    if (each === "exactly once") {
      expect(read, `step ${step}: the page at ${offset} read exactly once`).toBe(1);
    } else {
      expect(read, `step ${step}: the page at ${offset} read at most once`).toBeLessThanOrEqual(1);
    }
  }
}

/** Attaches each step's counts on both surfaces and the closed list, with each query's key and
 *  route, and the credential-requests timer's reads apart. */
async function attachCounts(ledger: Ledger, testInfo: TestInfo): Promise<void> {
  await testInfo.attach("c-quiet requests by step", {
    body: JSON.stringify(
      {
        shellQueries: SHELL_QUERIES.map(({ key, name, route }) => ({ key, name, route })),
        steps: ledger.steps.map((step) => countStep(ledger, step)),
      },
      null,
      2
    ),
    contentType: "application/json",
  });
}

/** Hides or shows `page`'s tab: the `visibilityState` override and `visibilitychange` event of
 *  `agents.e2e.ts`, which TanStack's `focusManager` and the refresh scheduler read. */
async function setVisibility(page: Page, state: "hidden" | "visible"): Promise<void> {
  await page.evaluate((value) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, value });
    Object.defineProperty(document, "hidden", { configurable: true, value: value === "hidden" });
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, state);
}

/** The keys of the issues `page` holds, in order. */
function keysOf(page: IssueListV2Page | undefined): string[] {
  return (page?.items ?? []).map((issue) => issue.key);
}

/** The keys of the first `count` rows `page` draws now, for a poll that waits on them. */
async function drawnTop(page: Page, count: number): Promise<string[]> {
  return rowKeys(await drawnEntries(page)).slice(0, count);
}

/** The keys of page `offset` of `shape`, read by R through `via`: the server's own read of a page,
 *  made outside the list. */
async function freshKeys(
  via: APIRequestContext,
  shape: ListShape,
  offset: number
): Promise<string[]> {
  return keysOf(await listIssuesV2({ ...listQuery(shape), offset }, { via }));
}

/** The first shown issue a session claims, which the list draws among its first rows. */
function claimedRow(seed: IssuesListSeed): { key: string; holder: string } {
  for (const issue of seed.issues) {
    if (issue.holder !== undefined && issue.project !== LIST_PROJECTS.c) {
      return { holder: sessionLabel(issue.holder.sessionId, issue.holder.title), key: issue.key };
    }
  }
  throw new Error("the seed claimed no shown issue");
}

/** The targets of the writes of steps 3 and 4 that name an issue by its kind: both surfaces write
 *  the same ones, since the baseline's are written back before the list phase. */
interface FixedTargets {
  /** An issue of C, retitled in step 3. */
  readonly retitledInC: string;
  /** An issue of C outside triage, set to triage in step 3. */
  readonly triagedInC: string;
  /** An issue of B outside triage, set to triage in step 4. */
  readonly arriving: string;
}

function fixedTargets(seed: IssuesListSeed): FixedTargets {
  const [retitledInC, triagedInC] = seed.issues
    .filter((issue) => issue.project === LIST_PROJECTS.c && issue.status !== "triage")
    .map((issue) => issue.key);
  const arriving = seed.issues.find(
    (issue) =>
      issue.project === LIST_PROJECTS.b &&
      issue.status !== "triage" &&
      issue.key !== seed.b1 &&
      issue.key !== seed.b2
  )?.key;
  if (retitledInC === undefined || triagedInC === undefined || arriving === undefined) {
    throw new Error("the seed holds no two issues of C and one of B outside triage");
  }
  return { arriving, retitledInC, triagedInC };
}

/** Step 2's retitle: an issue of A in the second page of the view all, among `drawn` where the
 *  list draws rows. */
function secondPageTarget(second: readonly string[], drawn?: readonly string[]): string {
  const target = second.find(
    (key) => projectOf(key) === LIST_PROJECTS.a && (drawn === undefined || drawn.includes(key))
  );
  if (target === undefined) throw new Error("the second page holds no issue of A to retitle");
  return target;
}

/** Step 4's move: an issue of B among `firstRows` (not b1 or b2) put after another a few rows
 *  below it, so the move stays inside the first page. */
function movePair(firstRows: readonly string[], seed: IssuesListSeed): [string, string] {
  const ofB = firstRows.filter(
    (key) => projectOf(key) === LIST_PROJECTS.b && key !== seed.b1 && key !== seed.b2
  );
  const moved = ofB[0];
  const anchor = ofB[Math.min(10, ofB.length - 1)];
  if (moved === undefined || anchor === undefined || moved === anchor) {
    throw new Error("the first rows hold no two issues of B");
  }
  return [moved, anchor];
}

/** Step 5's writes, from the first three pages of the view all: a retitle in the first page, one
 *  in the second, and an issue of A of the first page moved into the third. */
interface HiddenWrites {
  readonly retitledFirst: string;
  readonly retitledSecond: string;
  readonly moved: string;
  readonly target: string;
}

function hiddenWrites(pages: readonly (readonly string[])[], seed: IssuesListSeed): HiddenWrites {
  const [first, second, third] = pages;
  const retitledFirst = first?.[2];
  const retitledSecond = second?.[10];
  const moved = first?.find(
    (key, at) => at > 2 && projectOf(key) === LIST_PROJECTS.a && key !== seed.a1
  );
  const target = third?.slice(10).find((key) => projectOf(key) === LIST_PROJECTS.a);
  if (!retitledFirst || !retitledSecond || !moved || !target) {
    throw new Error("the view all holds no three pages to change");
  }
  return { moved, retitledFirst, retitledSecond, target };
}

/** Step 6's two comments' issues: one with L that `held`, the first two pages of the list by
 *  last update with L, does not hold, and one without L. */
function commentTargets(seed: IssuesListSeed, held: ReadonlySet<string>): [string, string] {
  const unloaded = seed.issues.find(
    (issue) =>
      issue.project !== LIST_PROJECTS.c && issue.labels.includes(LIST_LABEL) && !held.has(issue.key)
  );
  const unlabelled = seed.issues.find(
    (issue) => issue.project !== LIST_PROJECTS.c && issue.labels.length === 0
  );
  if (unloaded === undefined || unlabelled === undefined) {
    throw new Error("the seed holds no unloaded issue with L or no issue without L");
  }
  return [unloaded.key, unlabelled.key];
}

/** A field a baseline write changes, as it stood before the write: what the list phase gets back. */
interface Saved {
  readonly key: string;
  readonly title?: string;
  readonly status?: string;
  /** A comment the baseline created, withdrawn before the list phase. */
  readonly comment?: string;
  /** A project's default repository before the baseline's barrier writes. */
  readonly repository?: string | null;
  /** The issue's adjacent keys in the original global rank/created_at/key order. */
  readonly between?: { readonly after?: string; readonly before?: string };
}

/** The global order read once before any baseline write, and the fields to restore afterward. */
interface BaselineMoves {
  readonly originalOrder: readonly string[];
  readonly fields: Saved[];
}

/** The steps' writes. On `/` each first saves the field it changes into `saved`; on `/issues`
 *  there is nothing to write back, so `saved` is absent. */
async function retitle(key: string, title: string, saved?: Saved[]): Promise<void> {
  if (saved !== undefined) saved.push({ key, title: (await getIssue(key)).title });
  await patchIssue(key, { title });
}

async function setStatus(key: string, status: string, saved?: Saved[]): Promise<void> {
  if (saved !== undefined) saved.push({ key, status: (await getIssue(key)).status });
  await patchIssue(key, { status });
}

async function moveAfter(key: string, after: string, baseline?: BaselineMoves): Promise<void> {
  if (baseline !== undefined) {
    const order = baseline.originalOrder;
    const at = order.indexOf(key);
    if (at === -1) throw new Error(`${key} is absent from the original global board order`);
    baseline.fields.push({
      between: { after: order[at - 1], before: order[at + 1] },
      key,
    });
  }
  await patchIssue(key, { rank: { after } });
}

/** Writes back what the baseline changed, newest first. Each moved issue returns between its
 *  original global neighbours, regardless of project; the API allocates its rank string.
 *  A's saved default repository is restored after the barrier writes. */
async function writeBack(saved: readonly Saved[]): Promise<void> {
  for (const field of [...saved].reverse()) {
    if (field.comment !== undefined) await deleteComment(field.comment);
    if (field.repository !== undefined) {
      await putProjectDefaultRepository(field.key, field.repository);
    }
    if (field.title !== undefined) await patchIssue(field.key, { title: field.title });
    if (field.status !== undefined) await patchIssue(field.key, { status: field.status });
    if (field.between !== undefined) {
      await patchIssue(field.key, {
        rank: {
          ...(field.between.after === undefined ? {} : { after: field.between.after }),
          ...(field.between.before === undefined ? {} : { before: field.between.before }),
        },
      });
    }
  }
}

// SLOW(>=2s): two required five-minute quiet observations
test("c-quiet: /issues reads the list once for each page an event changes and for nothing else, against the same six steps on /, none while hidden or quiet, and keeps both loaded pages of the view by last update equal to the server's", async ({
  browser,
}, testInfo) => {
  // The row's limit, from its parts as measured off-pod at 571d9dab, where it ran out at 660 s:
  // the seed and setup took 9.2 s, the six steps on / 322.8 s and the first four on /issues
  // 327.8 s, each side's 300 s observation and its 2 s quiet edges included, and the write-back
  // 0.2 s, so a passing row needs about 680 s. The guard's own timeout keeps the setup's budget,
  // both observations are reserved, and 240 s more covers every other step, its edges and the
  // write-back with margin: 900 s in all.
  testInfo.setTimeout(testInfo.timeout + 2 * QUIET_OBSERVATION_MS + 240_000);
  const seed = await seedIssuesList();
  const targets = fixedTargets(seed);
  const ledger: Ledger = { barriers: 0, sent: [], steps: [] };
  const saved: Saved[] = [];
  const moves: BaselineMoves = {
    fields: saved,
    originalOrder: rowKeys(entriesOf(await referenceIssues(seed))),
  };
  try {
    await test.step("the six steps on /, which draws no list", async () => {
      const context = await asUser(browser, LIST_READER);
      try {
        const response = await context.request.get("/api/v1/projects");
        expect(response.ok(), "the baseline reads A's original default repository").toBe(true);
        const projects = (await response.json()) as Project[];
        const project = projects.find((candidate) => candidate.key === LIST_PROJECTS.a);
        if (project === undefined) throw new Error("the seed's project A is absent");
        saved.push({ key: project.key, repository: project.default_repo || null });
        const page = await context.newPage();
        await page.setViewportSize({ height: 1800, width: 1440 });
        const home = watchSurface(page, "/", ledger);
        await home.open();

        await test.step("baseline step 1: five minutes with no write", async () => {
          await home.enter("1");
          // The contract measures idle requests over five real minutes, not time to reach a state.
          await sleep(QUIET_OBSERVATION_MS);
          await home.enter("done");
        });

        await test.step("baseline step 2: a retitle in the second page", async () => {
          const second = await freshKeys(context.request, {}, LIST_PAGE);
          await home.enter("2");
          await retitle(secondPageTarget(second), "Row retitled in the second page", saved);
          await home.eventsDelivered();
        });

        await test.step("baseline step 3: a retitle and a change to triage in C", async () => {
          await home.enter("3a");
          await retitle(targets.retitledInC, "Cellar row retitled", saved);
          await home.eventsDelivered();
          await home.enter("3 opens triage");
          await home.enter("3b");
          await setStatus(targets.triagedInC, "triage", saved);
          await home.eventsDelivered();
        });

        await test.step("baseline step 4: an arrival in triage and a move in the first page", async () => {
          await home.enter("4a");
          await setStatus(targets.arriving, "triage", saved);
          await home.eventsDelivered();
          await home.enter("4 opens all");
          const [moved, anchor] = movePair(await freshKeys(context.request, {}, 0), seed);
          await home.enter("4b");
          await moveAfter(moved, anchor, moves);
          await home.eventsDelivered();
        });

        await test.step("baseline step 5: two retitles and a move while hidden, then shown", async () => {
          const pages = [
            await freshKeys(context.request, {}, 0),
            await freshKeys(context.request, {}, LIST_PAGE),
            await freshKeys(context.request, {}, 2 * LIST_PAGE),
          ];
          const whileHidden = hiddenWrites(pages, seed);
          await home.enter("5 hidden");
          await setVisibility(page, "hidden");
          await retitle(whileHidden.retitledFirst, "Row retitled while hidden", saved);
          await retitle(whileHidden.retitledSecond, "Another row retitled while hidden", saved);
          await moveAfter(whileHidden.moved, whileHidden.target, moves);
          await home.eventsDelivered();
          await home.enter("5 shown");
          await setVisibility(page, "visible");
          await home.eventsDelivered();
        });

        await test.step("baseline step 6: matching and nonmatching comments by last update", async () => {
          await home.enter("6 opens the filtered view");
          const held = new Set([
            ...(await freshKeys(context.request, LABELLED_BY_UPDATE, 0)),
            ...(await freshKeys(context.request, LABELLED_BY_UPDATE, LIST_PAGE)),
          ]);
          const [unloaded, unlabelled] = commentTargets(seed, held);
          await home.enter("6a");
          const matching = await createComment(unloaded, {
            body: "A word on the issue with L no page holds.",
          });
          saved.push({ comment: matching.id, key: unloaded });
          await home.eventsDelivered();
          await home.enter("6b");
          const nonmatching = await createComment(unlabelled, {
            body: "A word on an issue without L.",
          });
          saved.push({ comment: nonmatching.id, key: unlabelled });
          await home.eventsDelivered();
          await home.enter("done");
        });
      } finally {
        await context.close();
      }
    });

    await test.step("the baseline's writes written back, outside every measured window", async () => {
      await writeBack(saved);
    });

    await test.step("the six steps on /issues, in a fresh signed-in context", async () => {
      const context = await asUser(browser, LIST_READER);
      try {
        const page = await context.newPage();
        await page.setViewportSize({ height: 1800, width: 1440 });
        const reads = watchListReads(page);
        const list = watchSurface(page, "/issues", ledger);
        const fresh = (shape: ListShape, offset: number) =>
          freshKeys(context.request, shape, offset);
        await list.open();
        await expect(listRow(page, seed.a1)).toBeVisible();
        const all = reads.all[0]?.list;
        if (all === undefined) throw new Error("the list read nothing on its load");
        // Control (h)'s scope: a row's holder is a session, drawn by name.
        const claimed = claimedRow(seed);
        await expect(listRow(page, claimed.key)).toHaveAccessibleName(
          new RegExp(literally(claimed.holder))
        );
        await readList(page, reads, 2 * LIST_PAGE + 1);

        await test.step("step 1: five minutes with no write", async () => {
          await list.enter("1");
          // The contract measures idle requests over five real minutes, not time to reach a state.
          await sleep(QUIET_OBSERVATION_MS);
          await list.enter("done");
          expectNoListRead(ledger, "1");
        });

        await test.step("step 2: a retitle in the second loaded page", async () => {
          const target = secondPageTarget(
            keysOf(reads.newest(all, LIST_PAGE)?.page),
            rowKeys(await drawnEntries(page))
          );
          await list.enter("2");
          await retitle(target, "Row retitled in the second page");
          await expect(listRow(page, target)).toHaveAccessibleName(
            /Row retitled in the second page/
          );
          await list.eventsDelivered();
          await list.enter("3a");
          expectReadsOf(ledger, "2", all, [LIST_PAGE], "at most once");
        });

        let triage = "";
        await test.step("step 3: a retitle in C, then in the view triage an issue of C set to triage", async () => {
          await retitle(targets.retitledInC, "Cellar row retitled");
          await list.eventsDelivered();
          await list.enter("3 opens triage");
          expectNoListRead(ledger, "3a");
          await viewChip(page, "Triage").click();
          await expect(viewChip(page, "Triage")).toHaveAttribute("aria-pressed", "true");
          await expect(listRows(page).first()).toBeVisible();
          await reads.settled();
          triage = reads.all.at(-1)?.list ?? "";
          await list.enter("3b");
          await setStatus(targets.triagedInC, "triage");
          await list.eventsDelivered();
          await list.enter("4a");
          expectNoListRead(ledger, "3b");
        });

        await test.step("step 4: an issue of B arrives in the view triage, and in the view all a shown issue moves", async () => {
          expect(
            rowKeys(await readList(page, reads)),
            "the view triage does not show it yet"
          ).not.toContain(targets.arriving);
          await setStatus(targets.arriving, "triage");
          await expect(listRow(page, targets.arriving)).toBeVisible();
          await list.eventsDelivered();
          await list.enter("4 opens all");
          expectReadsOf(ledger, "4a", triage, [0], "at most once");

          await viewChip(page, "All").click();
          await expect(viewChip(page, "All")).toHaveAttribute("aria-pressed", "true");
          await readList(page, reads, 2 * LIST_PAGE + 1);
          await scrollListToTop(page);
          const [moved, anchor] = movePair(rowKeys(await drawnEntries(page)), seed);
          await list.enter("4b");
          await moveAfter(moved, anchor);
          await expect
            .poll(
              async () => {
                const keys = rowKeys(await drawnEntries(page));
                return keys.indexOf(moved) > keys.indexOf(anchor);
              },
              { message: "the moved issue in its new place" }
            )
            .toBe(true);
          await list.eventsDelivered();
          await list.enter("5 hidden");
          expectReadsOf(ledger, "4b", all, [0], "at most once");
          expect(
            keysOf(reads.newest(all, 0)?.page),
            "the first page as the server reads it"
          ).toEqual(await fresh({}, 0));
        });

        await test.step("step 5: two retitles and a move while hidden, read once each when shown", async () => {
          const whileHidden = hiddenWrites(
            [0, LIST_PAGE, 2 * LIST_PAGE].map((offset) => keysOf(reads.newest(all, offset)?.page)),
            seed
          );
          await setVisibility(page, "hidden");
          await retitle(whileHidden.retitledFirst, "Row retitled while hidden");
          await retitle(whileHidden.retitledSecond, "Another row retitled while hidden");
          await moveAfter(whileHidden.moved, whileHidden.target);
          await list.eventsDelivered();
          await list.enter("5 shown");
          expectNoListRead(ledger, "5 hidden");

          const shownAt = Date.now();
          await setVisibility(page, "visible");
          await expect
            .poll(
              () =>
                [0, LIST_PAGE, 2 * LIST_PAGE].every((offset) =>
                  reads
                    .since(shownAt)
                    .some(
                      (read) =>
                        read.list === all && read.offset === offset && read.answeredAt !== undefined
                    )
                ),
              { message: "the list read each marked page once shown" }
            )
            .toBe(true);
          await reads.settled();
          await list.eventsDelivered();
          await list.enter("6 opens the filtered view");
          expectReadsOf(ledger, "5 shown", all, [0, LIST_PAGE, 2 * LIST_PAGE], "exactly once");
          for (const offset of [0, LIST_PAGE, 2 * LIST_PAGE]) {
            expect(
              keysOf(reads.newest(all, offset)?.page),
              `the page at ${offset} as the server reads it`
            ).toEqual(await fresh({}, offset));
          }
          await scrollListToTop(page);
          const drawn = rowKeys(await drawnEntries(page));
          expect(drawn, "the rows the list shows").toEqual(
            (await fresh({}, 0)).slice(0, drawn.length)
          );
        });

        await test.step("step 6: by last update with L, a comment on an unloaded issue with L and on one without", async () => {
          await pickListControl(page, "Has label", LIST_LABEL);
          await pickListControl(page, "Sort by", "Last updated");
          await reads.settled();
          const labelled = reads.all.at(-1)?.list ?? "";
          await readList(page, reads, LIST_PAGE + 1);
          await reads.settled();
          expect(
            [
              ...new Set(
                reads.all.filter((read) => read.list === labelled).map((read) => read.offset)
              ),
            ].sort((left, right) => left - right),
            "two pages loaded, and no third"
          ).toEqual([0, LIST_PAGE]);
          const held = new Set([
            ...keysOf(reads.newest(labelled, 0)?.page),
            ...keysOf(reads.newest(labelled, LIST_PAGE)?.page),
          ]);
          const [unloaded, unlabelled] = commentTargets(seed, held);

          await list.enter("6a");
          await createComment(unloaded, { body: "A word on the issue with L no page holds." });
          await scrollListToTop(page);
          await expect
            .poll(() => drawnTop(page, 1), { message: "the issue with L first in the list" })
            .toEqual([unloaded]);
          await reads.settled();
          await list.eventsDelivered();
          await list.enter("6b");
          expectReadsOf(ledger, "6a", labelled, [0, LIST_PAGE], "at most once");
          for (const offset of [0, LIST_PAGE]) {
            expect(
              keysOf(reads.newest(labelled, offset)?.page),
              `the loaded page at ${offset} equals the server's`
            ).toEqual(await fresh(LABELLED_BY_UPDATE, offset));
          }
          const drawn = rowKeys(await drawnEntries(page));
          expect(drawn, "the rows the list shows").toEqual(
            (await fresh(LABELLED_BY_UPDATE, 0)).slice(0, drawn.length)
          );

          await createComment(unlabelled, { body: "A word on an issue without L." });
          await list.eventsDelivered();
          await list.enter("done");
          expectNoListRead(ledger, "6b");
        });
      } finally {
        await context.close();
      }
    });
  } finally {
    await attachCounts(ledger, testInfo);
  }
});
