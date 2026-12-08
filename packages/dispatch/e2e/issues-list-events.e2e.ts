/** Check c-quiet of the Issues list contract (verification.md v19, plan v22): `/issues`, open in the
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
 *  route or parameters. Only the shell's timer, below, is left out of both counts.
 *
 *  One closed-list query runs on a timer: the credential-requests read (`credential-pending`) asks
 *  again every `CREDENTIAL_POLL_INTERVAL_MS` while its answer is a list and the tab is visible, and
 *  TanStack starts that interval again after each update of the query. The harness answers it
 *  with a list, so its timer runs on both pages. So, on each page, each write of steps 2, 3, 4 and
 *  6 waits for a credential-requests read to complete and is sent within `WRITE_SEND_MS` of that
 *  completion (`SurfaceRun.write`). For a write on an issue of A or B, whose event R receives, the
 *  run records when that read ended and when the write's live event reached the page; where the
 *  event came more than `EVENT_ARRIVAL_MS` after the completion, the write is tried again, once
 *  the earlier try's events have settled, on a fresh issue that meets the write's own condition,
 *  after a new completed read. Only the try whose event comes in time is judged; the reads of an
 *  earlier try are recorded under a label of their own and decide nothing, and a write with no
 *  such try in `WRITE_TRIES` tries fails its step. A write on an issue of C gets the wait and no
 *  arrival bound, because a head may withhold C's events from R. A credential-requests read in the
 *  `CREDENTIAL_GAP_MS` after a try's completion counts by the step rule; outside those windows, a
 *  read of it sent at least `CREDENTIAL_GAP_MS` after that page's previous read of it is the
 *  shell's timer, counts on neither side and is attached apart. Step 5's writes are sent while the
 *  tab is hidden, when the timer sends nothing.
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
import type { LiveServerFrame, Project } from "../web/src/api/types";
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

/** v19's 14 s, a second under the timer's interval: "A credential-requests read in the 14 s after
 *  that completion counts by the step rule. Outside those windows, a read of it sent at least 14 s
 *  after that page's previous read of it counts as the shell's timer." TanStack starts the
 *  interval again after each update, so the timer's next read after a completed one falls past the
 *  window, and a tick the browser runs a little early is still the timer's. */
const CREDENTIAL_GAP_MS = CREDENTIAL_POLL_INTERVAL_MS - 1_000;

/** v19: the run "sends the write within 5 s of that completion". */
const WRITE_SEND_MS = 5_000;

/** v19: "When an event of A or B reaches the page more than 9 s after that completion, the run
 *  repeats that write"; an event within it makes a read the list starts on it come "in the 14 s
 *  after that read" (control (m)). */
const EVENT_ARRIVAL_MS = 9_000;

/** v19: "A write with no such try in three tries fails its step." */
const WRITE_TRIES = 3;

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

/** One request a page sent, on the surface and under the label it was sent under: a step, or a
 *  later try of a step's write (`Try`). */
interface Sent {
  readonly at: number;
  readonly surface: Surface;
  readonly step: string;
  readonly method: string;
  readonly url: URL;
  /** For a credential-requests read after the page's first, how long after the page's previous
   *  one it was sent; nothing for any other request. */
  readonly credentialGap: number | undefined;
}

/** One try of a write of steps 2, 3, 4 and 6 on one page (`SurfaceRun.write`). */
interface Try {
  readonly surface: Surface;
  /** The step whose write it is. */
  readonly step: string;
  /** What its requests are recorded under: the step itself for the first try, `<step>, try <n>`
   *  for a later one. */
  readonly label: string;
  /** The issue it wrote. */
  readonly key: string;
  /** When the credential-requests read it waited for completed. */
  readonly completedAt: number;
  /** When it sent its write. */
  readonly sentAt: number;
  /** When the write's live event reached the page: nothing for an issue of C, which has no
   *  arrival bound, or for an event that had not come once the try's events settled. */
  arrivedAt: number | undefined;
  /** Whether its step is judged on this try. */
  judged: boolean;
}

/** This row's record: every request of both surfaces, the steps in order, each try of the steps'
 *  writes, and how many barrier writes it made. */
interface Ledger {
  readonly sent: Sent[];
  readonly steps: string[];
  readonly tries: Try[];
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

/** One write of steps 2, 3, 4 and 6, as `SurfaceRun.write` sends it. */
interface TimedWrite {
  /** Every issue that meets the write's condition now, in the order the tries take them; one an
   *  earlier try wrote is passed over. */
  readonly candidates: () => readonly string[] | Promise<readonly string[]>;
  /** What a try does before it waits for the credential-requests read: the baseline saves the
   *  field the write changes, and a step checks the write's condition on the page. */
  readonly prepare?: (key: string) => Promise<void>;
  /** Sends the write on `key`. */
  readonly send: (key: string) => Promise<unknown>;
}

/** One surface's page, with every query request it sends (`fetch` and `xhr`, whatever the route)
 *  recorded in the ledger on its surface and under the label it was sent under. */
interface SurfaceRun {
  /** Opens the surface and waits for its navigation and setup traffic to settle. */
  open(): Promise<void>;
  /** Ends the step running and starts `step`, once the page has gone quiet.
   *  A step is asserted on once the next has started. */
  enter(step: string): Promise<void>;
  /** Writes an event the page's socket delivers after every event before it, and waits for
   *  its projects refetch while visible, then quiet; hidden pages defer every refetch. */
  eventsDelivered(): Promise<void>;
  /** Sends `step`'s write in the step `enter` started, as the module's header says: each try
   *  waits for a credential-requests read to complete and sends the write within
   *  `WRITE_SEND_MS` of it. A write on an issue of C is then done. A write on an issue of A or B
   *  whose event reaches the page more than `EVENT_ARRIVAL_MS` after that completion is tried
   *  again, once that try's events have settled, on a fresh issue under a label of its own, up to
   *  `WRITE_TRIES` tries. Answers the issue of the try the step is judged on. */
  write(step: string, write: TimedWrite): Promise<string>;
}

function watchSurface(page: Page, surface: Surface, ledger: Ledger): SurfaceRun {
  let label = "setup";
  let lastCredentialRead: number | undefined;
  const credentialReadsDone: number[] = [];
  const frames: { at: number; issue: string | undefined; text: string }[] = [];
  const traffic = watchApiRequests(page);
  page.on("request", (request) => {
    if (request.resourceType() !== "fetch" && request.resourceType() !== "xhr") return;
    const at = Date.now();
    const method = request.method();
    const url = new URL(request.url());
    let credentialGap: number | undefined;
    if (method === "GET" && CREDENTIAL_READ.sends(url)) {
      credentialGap = lastCredentialRead === undefined ? undefined : at - lastCredentialRead;
      lastCredentialRead = at;
    }
    ledger.sent.push({ at, credentialGap, method, step: label, surface, url });
  });
  page.on("requestfinished", (request) => {
    if (request.method() === "GET" && CREDENTIAL_READ.sends(new URL(request.url()))) {
      credentialReadsDone.push(Date.now());
    }
  });
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    // Dispatch sends only the contract's server frames, each one JSON object; an event frame
    // names the issue its event is of.
    socket.on("framereceived", (frame) => {
      const text = String(frame.payload);
      const parsed = JSON.parse(text) as LiveServerFrame;
      const issue = parsed.type === "event" ? (parsed.event.issue_key ?? undefined) : undefined;
      frames.push({ at: Date.now(), issue, text });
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

  /** Ends the label running and starts `next`, once the page has gone quiet. */
  const begin = async (next: string) => {
    await quiet();
    label = next;
  };

  /** When the page's next credential-requests read completes: the first to complete from now on,
   *  waited for up to two of the timer's intervals. */
  const credentialRead = async (): Promise<number> => {
    const since = Date.now();
    await expect
      .poll(() => credentialReadsDone.some((at) => at >= since), {
        intervals: [100],
        message: `${surface} completed no credential-requests read`,
        timeout: 2 * CREDENTIAL_POLL_INTERVAL_MS,
      })
      .toBe(true);
    const done = credentialReadsDone.find((at) => at >= since);
    if (done === undefined) throw new Error(`${surface} completed no credential-requests read`);
    return done;
  };

  /** When the first live event of `key`'s issue from `since` on reached the page. */
  const arrival = (key: string, since: number) =>
    frames.find((frame) => frame.at >= since && frame.issue === key)?.at;

  const eventsDelivered = async () => {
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
  };

  return {
    enter: async (next) => {
      await begin(next);
      if (!ledger.steps.includes(next)) ledger.steps.push(next);
    },
    eventsDelivered,
    open: async () => {
      await page.goto(surface);
      await expect(page.getByRole("complementary", { name: "Navigation" })).toBeVisible();
      await quiet();
    },
    write: async (step, write) => {
      const tried: string[] = [];
      for (let nth = 1; nth <= WRITE_TRIES; nth += 1) {
        const tryLabel = nth === 1 ? step : `${step}, try ${nth}`;
        if (nth > 1) await begin(tryLabel);
        const fresh = (await write.candidates()).filter((key) => !tried.includes(key));
        const key = fresh[0];
        if (key === undefined) {
          throw new Error(`step ${step} on ${surface}: no issue meets its write's condition`);
        }
        const bounded = projectOf(key) !== LIST_PROJECTS.c;
        if (nth === 1 && bounded && fresh.length < WRITE_TRIES) {
          throw new Error(
            `step ${step} on ${surface}: ${fresh.length} issues meet its write's condition, fewer than its ${WRITE_TRIES} tries`
          );
        }
        tried.push(key);
        await write.prepare?.(key);
        let completedAt = await credentialRead();
        while (Date.now() - completedAt > WRITE_SEND_MS) completedAt = await credentialRead();
        const attempt: Try = {
          arrivedAt: undefined,
          completedAt,
          judged: !bounded,
          key,
          label: tryLabel,
          sentAt: Date.now(),
          step,
          surface,
        };
        ledger.tries.push(attempt);
        await write.send(key);
        if (!bounded) return key;
        const deadline = completedAt + EVENT_ARRIVAL_MS;
        await expect
          .poll(() => arrival(key, attempt.sentAt) !== undefined || Date.now() > deadline, {
            intervals: [100],
            message: `step ${step} on ${surface}: ${key}'s event, or its arrival bound`,
            timeout: 2 * EVENT_ARRIVAL_MS,
          })
          .toBe(true);
        attempt.arrivedAt = arrival(key, attempt.sentAt);
        if (attempt.arrivedAt !== undefined && attempt.arrivedAt <= deadline) {
          attempt.judged = true;
          return key;
        }
        // The event came late: this try decides nothing, and the next starts once its events
        // have settled. Its arrival, where it has come by then, is recorded all the same.
        await eventsDelivered();
        attempt.arrivedAt = arrival(key, attempt.sentAt);
      }
      throw new Error(
        `step ${step} on ${surface}: in ${WRITE_TRIES} tries no event of its write reached the page within ${EVENT_ARRIVAL_MS} ms of the credential-requests read it waited for`
      );
    },
  };
}

/** Whether `one` is the shell's credential-requests timer, which counts on neither side: a read of
 *  it sent at least `CREDENTIAL_GAP_MS` after that page's previous read of it, and outside the
 *  `CREDENTIAL_GAP_MS` after each completion a try of that page waited for, inside which a read
 *  counts by the step rule. */
function isTimerRead(ledger: Ledger, one: Sent): boolean {
  if (one.credentialGap === undefined || one.credentialGap < CREDENTIAL_GAP_MS) return false;
  return !ledger.tries.some(
    (attempt) =>
      attempt.surface === one.surface &&
      one.at > attempt.completedAt &&
      one.at - attempt.completedAt <= CREDENTIAL_GAP_MS
  );
}

/** The requests of `surface` under `label`. */
function sentIn(ledger: Ledger, surface: Surface, label: string): Sent[] {
  return ledger.sent.filter((one) => one.surface === surface && one.step === label);
}

/** The requests `surface` counts for `step`: those of the try it is judged on where the step has a
 *  write, else those of the step. */
function stepSent(ledger: Ledger, surface: Surface, step: string): Sent[] {
  const judged = ledger.tries.find(
    (attempt) => attempt.surface === surface && attempt.step === step && attempt.judged
  );
  return sentIn(ledger, surface, judged?.label ?? step);
}

function countStep(ledger: Ledger, step: string): StepCount {
  const home = stepSent(ledger, "/", step);
  const list = stepSent(ledger, "/issues", step);
  const homeSent = home.filter((one) => !isTimerRead(ledger, one));
  const listSent = list.filter((one) => !isTimerRead(ledger, one));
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
  const pages = stepSent(ledger, "/issues", step).filter((one) => isListRead(one.url, one.method));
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
 *  route and the credential-requests timer's reads apart, and each try of the step's write on
 *  each surface: its issue, when its credential-requests read completed, when it sent the write,
 *  when the write's event came, whether the step is judged on it, and every request it recorded,
 *  the timer's marked. */
async function attachCounts(ledger: Ledger, testInfo: TestInfo): Promise<void> {
  await testInfo.attach("c-quiet requests by step", {
    body: JSON.stringify(
      {
        shellQueries: SHELL_QUERIES.map(({ key, name, route }) => ({ key, name, route })),
        steps: ledger.steps.map((step) => ({
          ...countStep(ledger, step),
          tries: ledger.tries
            .filter((attempt) => attempt.step === step)
            .map((attempt) => ({
              arrivedAt: attempt.arrivedAt ?? null,
              completedAt: attempt.completedAt,
              judged: attempt.judged,
              key: attempt.key,
              label: attempt.label,
              requests: sentIn(ledger, attempt.surface, attempt.label).map(
                (one) =>
                  `${one.method} ${one.url.pathname}${one.url.search}${isTimerRead(ledger, one) ? " (the shell's timer)" : ""}`
              ),
              sentAt: attempt.sentAt,
              surface: attempt.surface,
            })),
        })),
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

/** The issues of the writes of steps 3 and 4 the seed fixes by their kind: both surfaces write
 *  the same ones, since the baseline's are written back before the list phase. */
interface FixedTargets {
  /** An issue of C, retitled in step 3. */
  readonly retitledInC: string;
  /** An issue of C outside triage, set to triage in step 3. */
  readonly triagedInC: string;
  /** The issues of B outside triage but b1 and b2, in the order the tries of step 4's arrival
   *  take them. */
  readonly arriving: readonly string[];
}

function fixedTargets(seed: IssuesListSeed): FixedTargets {
  const [retitledInC, triagedInC] = seed.issues
    .filter((issue) => issue.project === LIST_PROJECTS.c && issue.status !== "triage")
    .map((issue) => issue.key);
  const arriving = seed.issues
    .filter(
      (issue) =>
        issue.project === LIST_PROJECTS.b &&
        issue.status !== "triage" &&
        issue.key !== seed.b1 &&
        issue.key !== seed.b2
    )
    .map((issue) => issue.key);
  if (retitledInC === undefined || triagedInC === undefined || arriving.length < WRITE_TRIES) {
    throw new Error(`the seed holds no two issues of C and ${WRITE_TRIES} of B outside triage`);
  }
  return { arriving, retitledInC, triagedInC };
}

/** Step 2's retitles, in the order its tries take them: the issues of A in the second page of the
 *  view all, among `drawn` where the list draws rows. */
function secondPageTargets(second: readonly string[], drawn?: readonly string[]): string[] {
  return second.filter(
    (key) => projectOf(key) === LIST_PROJECTS.a && (drawn === undefined || drawn.includes(key))
  );
}

/** Step 4's moves, in the order its tries take them: each issue of B among `firstRows` (not b1 or
 *  b2) with the issue of B ten further down, after which it is put, so a move stays inside the
 *  first page. */
function movePairs(firstRows: readonly string[], seed: IssuesListSeed): Map<string, string> {
  const ofB = firstRows.filter(
    (key) => projectOf(key) === LIST_PROJECTS.b && key !== seed.b1 && key !== seed.b2
  );
  return new Map(ofB.slice(0, -10).map((key, at) => [key, ofB[at + 10] as string]));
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

/** Step 6's first comments, in the order its tries take them: the issues of A and B with L that
 *  `held`, the loaded pages of the list by last update with L, do not hold. */
function unloadedWithLabel(seed: IssuesListSeed, held: readonly string[]): string[] {
  return seed.issues
    .filter(
      (issue) =>
        issue.project !== LIST_PROJECTS.c &&
        issue.labels.includes(LIST_LABEL) &&
        !held.includes(issue.key)
    )
    .map((issue) => issue.key);
}

/** Step 6's second comments, in the order its tries take them: the issues of A and B without L. */
function withoutLabel(seed: IssuesListSeed): string[] {
  return seed.issues
    .filter((issue) => issue.project !== LIST_PROJECTS.c && issue.labels.length === 0)
    .map((issue) => issue.key);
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
async function saveField(key: string, field: "title" | "status", saved?: Saved[]): Promise<void> {
  if (saved === undefined) return;
  const issue = await getIssue(key);
  saved.push(field === "title" ? { key, title: issue.title } : { key, status: issue.status });
}

/** Step 5's retitle, sent while the tab is hidden and so waiting for no credential-requests read. */
async function retitle(key: string, title: string, saved?: Saved[]): Promise<void> {
  await saveField(key, "title", saved);
  await patchIssue(key, { title });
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

/** A timed write that retitles one of `candidates` to `title`. */
function retitling(
  candidates: TimedWrite["candidates"],
  title: string,
  saved?: Saved[]
): TimedWrite {
  return {
    candidates,
    prepare: (key) => saveField(key, "title", saved),
    send: (key) => patchIssue(key, { title }),
  };
}

/** A timed write that sets one of `candidates` to triage. */
function triaging(candidates: TimedWrite["candidates"], saved?: Saved[]): TimedWrite {
  return {
    candidates,
    prepare: (key) => saveField(key, "status", saved),
    send: (key) => patchIssue(key, { status: "triage" }),
  };
}

/** A timed write that comments `body` on one of `candidates`; on `/` the comment is saved, to be
 *  withdrawn before the list phase. */
function commenting(
  candidates: TimedWrite["candidates"],
  body: string,
  saved?: Saved[]
): TimedWrite {
  return {
    candidates,
    send: async (key) => {
      const comment = await createComment(key, { body });
      saved?.push({ comment: comment.id, key });
    },
  };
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

/** The longest one try of a write takes on a passing row: the quiet edge it starts on, a wait of
 *  up to one whole interval of the credential-requests timer, the `EVENT_ARRIVAL_MS` its event may
 *  take, and the barrier that settles a late try's events, given 5 s (baseline step 2, with its
 *  edge, its write and its barrier, took 2.3 s at 571d9dab). */
const TRY_WORST_MS = EDGE_QUIET_MS + CREDENTIAL_POLL_INTERVAL_MS + EVENT_ARRIVAL_MS + 5_000;

/** The most tries a passing row makes: on each of the two pages, `WRITE_TRIES` for each of the
 *  five writes on an issue of A or B (steps 2, 4a, 4b, 6a and 6b) and one for each of the two on
 *  an issue of C (steps 3a and 3b). */
const TRIES_WORST = 2 * (5 * WRITE_TRIES + 2);

// SLOW(>=2s): two required five-minute quiet observations, and before each write of steps 2, 3, 4
// and 6 a wait for the credential-requests timer
test("c-quiet: /issues reads the list once for each page an event changes and for nothing else, against the same six steps on /, none while hidden or quiet, and keeps both loaded pages of the view by last update equal to the server's", async ({
  browser,
}, testInfo) => {
  // The row's limit, from its parts. Measured off-pod at 571d9dab, where it ran out at 660 s: the
  // seed and setup took 9.2 s, the six steps on / 322.8 s and the first four on /issues 327.8 s,
  // each side's 300 s observation and its 2 s quiet edges included, and the write-back 0.2 s. The
  // guard's own timeout keeps the setup's budget, both observations are reserved, and 240 s more
  // covers every other step, its edges and the write-back, as at 900 s before the writes waited.
  // On top, the worst case of a passing row's writes: TRIES_WORST tries of TRY_WORST_MS each, 34
  // of 31 s, 1,054 s: 1,954 s in all.
  testInfo.setTimeout(
    testInfo.timeout + 2 * QUIET_OBSERVATION_MS + 240_000 + TRIES_WORST * TRY_WORST_MS
  );
  const seed = await seedIssuesList();
  const targets = fixedTargets(seed);
  const ledger: Ledger = { barriers: 0, sent: [], steps: [], tries: [] };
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
          await home.write(
            "2",
            retitling(() => secondPageTargets(second), "Row retitled in the second page", saved)
          );
          await home.eventsDelivered();
        });

        await test.step("baseline step 3: a retitle and a change to triage in C", async () => {
          await home.enter("3a");
          await home.write(
            "3a",
            retitling(() => [targets.retitledInC], "Cellar row retitled", saved)
          );
          await home.eventsDelivered();
          await home.enter("3 opens triage");
          await home.enter("3b");
          await home.write(
            "3b",
            triaging(() => [targets.triagedInC], saved)
          );
          await home.eventsDelivered();
        });

        await test.step("baseline step 4: an arrival in triage and a move in the first page", async () => {
          await home.enter("4a");
          await home.write(
            "4a",
            triaging(() => targets.arriving, saved)
          );
          await home.eventsDelivered();
          await home.enter("4 opens all");
          const pairs = movePairs(await freshKeys(context.request, {}, 0), seed);
          await home.enter("4b");
          await home.write("4b", {
            candidates: () => [...pairs.keys()],
            send: (key) => moveAfter(key, pairs.get(key) as string, moves),
          });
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
          await home.enter("6a");
          await home.write(
            "6a",
            commenting(
              async () =>
                unloadedWithLabel(seed, [
                  ...(await freshKeys(context.request, LABELLED_BY_UPDATE, 0)),
                  ...(await freshKeys(context.request, LABELLED_BY_UPDATE, LIST_PAGE)),
                ]),
              "A word on the issue with L no page holds.",
              saved
            )
          );
          await home.eventsDelivered();
          await home.enter("6b");
          await home.write(
            "6b",
            commenting(() => withoutLabel(seed), "A word on an issue without L.", saved)
          );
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
          const second = keysOf(reads.newest(all, LIST_PAGE)?.page);
          const drawn = rowKeys(await drawnEntries(page));
          await list.enter("2");
          const target = await list.write(
            "2",
            retitling(() => secondPageTargets(second, drawn), "Row retitled in the second page")
          );
          await expect(listRow(page, target)).toHaveAccessibleName(
            /Row retitled in the second page/
          );
          await list.eventsDelivered();
          await list.enter("3a");
          expectReadsOf(ledger, "2", all, [LIST_PAGE], "at most once");
        });

        let triage = "";
        await test.step("step 3: a retitle in C, then in the view triage an issue of C set to triage", async () => {
          await list.write(
            "3a",
            retitling(() => [targets.retitledInC], "Cellar row retitled")
          );
          await list.eventsDelivered();
          await list.enter("3 opens triage");
          expectNoListRead(ledger, "3a");
          await viewChip(page, "Triage").click();
          await expect(viewChip(page, "Triage")).toHaveAttribute("aria-pressed", "true");
          await expect(listRows(page).first()).toBeVisible();
          await reads.settled();
          triage = reads.all.at(-1)?.list ?? "";
          await list.enter("3b");
          await list.write(
            "3b",
            triaging(() => [targets.triagedInC])
          );
          await list.eventsDelivered();
          await list.enter("4a");
          expectNoListRead(ledger, "3b");
        });

        await test.step("step 4: an issue of B arrives in the view triage, and in the view all a shown issue moves", async () => {
          const arriving = await list.write("4a", {
            ...triaging(() => targets.arriving),
            prepare: async (key) => {
              expect(
                rowKeys(await readList(page, reads)),
                "the view triage does not show it yet"
              ).not.toContain(key);
            },
          });
          await expect(listRow(page, arriving)).toBeVisible();
          await list.eventsDelivered();
          await list.enter("4 opens all");
          expectReadsOf(ledger, "4a", triage, [0], "at most once");

          await viewChip(page, "All").click();
          await expect(viewChip(page, "All")).toHaveAttribute("aria-pressed", "true");
          await readList(page, reads, 2 * LIST_PAGE + 1);
          await scrollListToTop(page);
          const pairs = movePairs(rowKeys(await drawnEntries(page)), seed);
          await list.enter("4b");
          const moved = await list.write("4b", {
            candidates: () => [...pairs.keys()],
            send: (key) => moveAfter(key, pairs.get(key) as string),
          });
          const anchor = pairs.get(moved) as string;
          await expect
            .poll(
              async () => {
                const keys = rowKeys(await drawnEntries(page));
                const movedAt = keys.indexOf(moved);
                const anchorAt = keys.indexOf(anchor);
                return movedAt !== -1 && anchorAt !== -1 && movedAt > anchorAt;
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

          await list.enter("6a");
          const unloaded = await list.write(
            "6a",
            commenting(
              () =>
                unloadedWithLabel(seed, [
                  ...keysOf(reads.newest(labelled, 0)?.page),
                  ...keysOf(reads.newest(labelled, LIST_PAGE)?.page),
                ]),
              "A word on the issue with L no page holds."
            )
          );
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

          await list.write(
            "6b",
            commenting(() => withoutLabel(seed), "A word on an issue without L.")
          );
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
