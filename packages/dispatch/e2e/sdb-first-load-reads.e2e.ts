/** @stack probe: the new issue page's first-load GETs with Details closed and opened at once, and the widths of the body column and the drawer */
import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import {
  createComment,
  createHandoff,
  createIssue,
  createProject,
  getIssueEvents,
  patchIssue,
  putIssueState,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { detailsControl, issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { resetDatabase } from "./reset";
import { expect, type Page, type Request, test } from "./test";
import { activityAfterFrames, isLiveSocket, loadsDocument } from "./traffic";
import { asUser } from "./users";

// The lines below, to settled(), are refetch-budget.e2e.ts's own method of counting the first
// load's GETs, copied unchanged.

const TIMED_POLLS: readonly string[] = ["/api/v1/credential-requests", "/api/v1/agents/states"];

const POLL_INTERVALS_MS: readonly number[] = [CREDENTIAL_POLL_INTERVAL_MS, AGENT_REGISTRY_POLL_MS];

const TIMED_POLL_HEADER = "x-dispatch-e2e-timed-poll";

const TIMED_POLL_COUNT = "dispatchE2eTimedPollIntervals";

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
    const timedPoll =
      request.headers()[TIMED_POLL_HEADER] === "1" && TIMED_POLLS.includes(url.pathname);
    if (!timedPoll) gets.push(`${url.pathname}${url.search}`);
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

// The probe's own part.

const PREFIX = "SDB-FIRST-LOAD-READS";

const VIEWPORTS = [
  { height: 720, width: 1280 },
  { height: 900, width: 1440 },
] as const;

const STATES = ["closed", "open"] as const;

type DrawerState = (typeof STATES)[number];

const LATE_MS = 3_000;

// GitHubLink's reads poll every 30 s (GITHUB in api/queries.ts), so a look past the load that is
// longer than that shows what an open drawer keeps reading.
const AFTER_MS = 35_000;

const PROJECT = "SDB";
const REPOSITORY = "acme/first-load-reads";
const PULL_NUMBER = 21;
const OTHER_LINK = `https://github.com/${REPOSITORY}/issues/4`;
const MAIN_TITLE = "The issue the reader arrives on";

interface Seeded {
  readonly key: string;
  readonly roles: ReadonlyMap<string, string>;
}

async function seedIssue(): Promise<Seeded> {
  await createProject({ key: PROJECT, name: "First-load reads" });
  await seedFakeGithub({
    [REPOSITORY]: {
      contents: "read",
      installation_id: 521,
      pull_requests: "read",
      pulls: {
        [PULL_NUMBER]: { head_sha: "c".repeat(40), state: "open", title: "The issue's work" },
      },
    },
  });
  const parent = await createIssue({ force: true, project: PROJECT, title: "The parent" });
  const blocker = await createIssue({ force: true, project: PROJECT, title: "The blocker" });
  const main = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: "The spec of the issue.\n\n- [ ] Read it.\n",
    title: MAIN_TITLE,
  });
  await patchIssue(main.key, {
    blocked_by: [blocker.key],
    external_links: [
      { kind: "github_pr", url: `https://github.com/${REPOSITORY}/pull/${PULL_NUMBER}` },
      { kind: "github_issue", url: OTHER_LINK },
    ],
    labels: ["drawer", "reads"],
    repo: REPOSITORY,
  });
  const firstChild = await createIssue({
    force: true,
    parent: main.key,
    project: PROJECT,
    title: "The first child",
  });
  const secondChild = await createIssue({
    force: true,
    parent: main.key,
    project: PROJECT,
    title: "The second child",
  });
  const blocked = await createIssue({
    blocked_by: [main.key],
    force: true,
    project: PROJECT,
    title: "Waits on the issue",
  });
  await createHandoff(main.key, "implement", { head: "The hand-off of the issue" });
  await createComment(main.key, { body: "A comment the reader has read." });
  const [read] = await getIssueEvents(main.key, { limit: 1, order: "desc" });
  if (read === undefined) throw new Error(`setup: ${main.key} has no event to mark as read`);
  await putIssueState(main.key, { last_read_seq: read.seq }, { login: "alice" });
  await createComment(main.key, { body: "A comment the reader has not read yet." });
  return {
    key: main.key,
    roles: new Map([
      [main.key, "main"],
      [parent.key, "parent"],
      [blocker.key, "blocker"],
      [firstChild.key, "child1"],
      [secondChild.key, "child2"],
      [blocked.key, "blocked"],
    ]),
  };
}

const UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;
const ISSUE_KEY = /\b[A-Z][A-Z0-9]*-\d+\b/g;
const TIME = /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?/g;
const NUMBER_SEGMENT = /\/\d+(?=[/?]|$)/g;

function shape(get: string, name: (key: string) => string): string {
  let text = get;
  try {
    text = decodeURIComponent(get);
  } catch {}
  return text
    .replace(TIME, "{time}")
    .replace(UUID, "{id}")
    .replace(ISSUE_KEY, (key) => `{${name(key)}}`)
    .replace(NUMBER_SEGMENT, "/{id}");
}

function sorted(gets: readonly string[], name: (key: string) => string): string[] {
  return gets.map((get) => shape(get, name)).sort();
}

function without(from: readonly string[], take: readonly string[]): string[] {
  const left = new Map<string, number>();
  for (const one of take) left.set(one, (left.get(one) ?? 0) + 1);
  return from.filter((one) => {
    const count = left.get(one) ?? 0;
    if (count === 0) return true;
    left.set(one, count - 1);
    return false;
  });
}

function blocksReads(gets: readonly string[]): string[] {
  return gets.filter((get) => {
    const url = new URL(get, "http://probe.invalid");
    return url.pathname === "/api/v1/references" && url.searchParams.get("kind") === "blocked_by";
  });
}

interface Box {
  readonly left: number;
  readonly right: number;
  readonly width: number;
}

interface Widths {
  readonly clientWidth: number;
  readonly column: Box | null;
  readonly drawer: Box | null;
  readonly drawerHidden: boolean | null;
  readonly drawers: number;
  readonly viewport: number;
}

interface Drawn {
  readonly nodeRows: number;
  readonly outlineEnd: number;
  readonly trees: readonly { readonly label: string | null; readonly width: number }[];
}

function drawn(page: Page): Promise<Drawn> {
  return page.evaluate(() => ({
    nodeRows: document.querySelectorAll("[data-issue-page] [data-node-row]").length,
    outlineEnd: document.querySelectorAll("[data-outline-end]").length,
    trees: [...document.querySelectorAll('[data-issue-page] [role="tree"]')].map((tree) => ({
      label: tree.getAttribute("aria-label"),
      width: tree.getBoundingClientRect().width,
    })),
  }));
}

function widths(page: Page): Promise<Widths> {
  return page.evaluate(() => {
    const box = (element: Element | null | undefined) => {
      if (element === null || element === undefined) return null;
      const rect = element.getBoundingClientRect();
      return { left: rect.left, right: rect.right, width: rect.width };
    };
    const drawers = document.querySelectorAll<HTMLElement>("aside[data-details]");
    const drawer = drawers[0];
    return {
      clientWidth: document.documentElement.clientWidth,
      column: box(document.querySelector('[data-testid="issue-column"]')),
      drawer: box(drawer),
      drawerHidden: drawer === undefined ? null : drawer.hidden,
      drawers: drawers.length,
      viewport: window.innerWidth,
    };
  });
}

interface Measured {
  readonly ids: string[];
  readonly named: string[];
  readonly raw: string[];
  readonly state: DrawerState;
  readonly wrapped: number | undefined;
  readonly width: number;
}

// SLOW(>=2s): four cold loads of a seeded issue, each after its own seed, each watched 35 s.
test("probe: the first load's GETs and the widths with Details closed, and opened at once after the header", async ({
  browser,
}) => {
  test.setTimeout(600_000);
  const measured: Measured[] = [];
  let first = true;
  for (const viewport of VIEWPORTS) {
    for (const state of STATES) {
      if (!first) await resetDatabase();
      first = false;
      const seeded = await seedIssue();
      const name = (key: string) => seeded.roles.get(key) ?? "id";
      const context = await asUser(browser, "alice", { viewport: { ...viewport } });
      try {
        await withIssuePage(context, "alice");
        const page = await context.newPage();
        const traffic = watchTraffic(page);
        const failed: string[] = [];
        page.on("response", (response) => {
          const request = response.request();
          const url = new URL(request.url());
          if (request.method() !== "GET" || !url.pathname.startsWith("/api/")) return;
          if (response.status() >= 400) failed.push(`${response.status()} ${url.pathname}`);
        });
        await page.clock.install();
        await tagTimedPolls(page);
        const startedAt = Date.now();
        await page.goto(`/issues/${seeded.key}`);
        const heading = issuePage(page).getByRole("heading", { level: 1 }).first();
        await expect(heading, "the header drew no heading").toBeVisible({ timeout: 60_000 });
        const atHeader = traffic.gets.length;
        if (state === "open") {
          await detailsControl(page).click();
          await expect(page.locator("aside[data-details]"), "Details did not open").toBeVisible();
        }
        await expect(heading).toContainText(MAIN_TITLE);
        await settled(traffic);
        const loadMs = Date.now() - startedAt;
        const wrapped = await page.evaluate(
          (count) =>
            (window as unknown as Record<string, { started: number } | undefined>)[count]?.started,
          TIMED_POLL_COUNT
        );
        const activity = await activityAfterFrames(page);
        const gets = [...traffic.gets];
        const box = await widths(page);
        const census = await drawn(page);
        const lateWait = Promise.withResolvers<void>();
        setTimeout(lateWait.resolve, LATE_MS);
        await lateWait.promise;
        const late = traffic.gets.slice(gets.length);
        const afterWait = Promise.withResolvers<void>();
        setTimeout(afterWait.resolve, AFTER_MS - LATE_MS);
        await afterWait.promise;
        const after = traffic.gets.slice(gets.length);
        let closedAgain: Widths | undefined;
        if (state === "open") {
          await page.locator('aside[data-details] [data-testid="details-close"]').click();
          await expect(page.locator("aside[data-details]"), "Details did not close").toBeHidden();
          closedAgain = await widths(page);
        }
        const record = {
          activity,
          after: sorted(after, name),
          afterMs: AFTER_MS,
          census,
          afterHeader: sorted(gets.slice(atHeader), name),
          blocksReads: blocksReads(gets).map((get) => shape(get, name)),
          closedAgain,
          count: gets.length,
          drawerWidth: box.drawer?.width ?? null,
          failed,
          gets: sorted(gets, () => "id"),
          height: viewport.height,
          kind: "state",
          late: sorted(late, name),
          loadMs,
          named: sorted(gets, name),
          state,
          timedPollIntervalsWrapped: wrapped,
          bodyColumnWidth: box.column?.width ?? null,
          width: viewport.width,
          widths: box,
        };
        console.log(`${PREFIX} ${JSON.stringify(record)}`);
        measured.push({
          ids: record.gets,
          named: record.named,
          raw: gets,
          state,
          wrapped,
          width: viewport.width,
        });
      } finally {
        await context.close();
      }
    }
  }
  const problems: string[] = [];
  for (const viewport of VIEWPORTS) {
    const closed = measured.find((one) => one.width === viewport.width && one.state === "closed");
    const open = measured.find((one) => one.width === viewport.width && one.state === "open");
    if (closed === undefined || open === undefined) {
      problems.push(`${viewport.width}: a state was not measured`);
      continue;
    }
    const diff = {
      closedCount: closed.raw.length,
      closedOnly: without(closed.ids, open.ids),
      closedOnlyNamed: without(closed.named, open.named),
      kind: "diff",
      openCount: open.raw.length,
      openOnly: without(open.ids, closed.ids),
      openOnlyNamed: without(open.named, closed.named),
      width: viewport.width,
    };
    console.log(`${PREFIX} ${JSON.stringify(diff)}`);
    if (blocksReads(open.raw).length === 0) {
      problems.push(`${viewport.width}: the open state sent no Blocks read (references blocked_by)`);
    }
    if (blocksReads(closed.raw).length > 0) {
      problems.push(`${viewport.width}: the closed state sent the Blocks read`);
    }
    for (const one of [closed, open]) {
      if ((one.wrapped ?? 0) === 0) {
        problems.push(`${viewport.width} ${one.state}: the timed-poll tag wrapped no interval`);
      }
    }
  }
  expect(problems, "the probe's controls").toEqual([]);
});
