/** @stack real writes after load, counted reads and the server's event feed */
import { writeFile } from "node:fs/promises";
import { DISPATCH_WEB_READ_HEADER } from "@legion/contracts/dispatch-api-limits";

import { BACKGROUND_REFILL_MS } from "../web/src/api/background-budget";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/api/credential-pending";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import { fakeBrokerSessionHeaders } from "./acceptance/broker-session";
import { plannerSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  dashboardOrigin,
  getComment,
  getIssue,
  patchIssue,
  putArchitectureSource,
  putClaimPlan,
  putClaimStepState,
  putIssueClaim,
  putIssueState,
  putProjectDefaultAssignee,
  syncArchitectureSource,
} from "./api";
import { apiPath, issueKeyOf } from "./api-path";
import { blockId } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { inboxCountBadge, inboxCountText } from "./inbox-threads";
import { putPlan } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { planFixture } from "./plan-fixture";
import { COMPONENT_MODEL, COMPONENT_REFERENCE, COMPONENT_REPO } from "./reference-surfaces";
import { type Browser, expect, type Page, type Request, type TestInfo, test } from "./test";
import { isLiveSocket, loadsDocument } from "./traffic";
import { asUser } from "./users";

const bob = { actor: { id: "bob", kind: "session" as const }, as: "agent" as const };

const TIMED_POLLS: readonly string[] = ["/api/v1/credential-requests", "/api/v2/agents/states"];

const POLL_INTERVALS_MS: readonly number[] = [CREDENTIAL_POLL_INTERVAL_MS, AGENT_REGISTRY_POLL_MS];

const TIMED_POLL_HEADER = "x-dispatch-e2e-timed-poll";

const TIMED_POLL_COUNT = "dispatchE2eTimedPollIntervals";

const isCountRead = (url: URL): boolean =>
  url.pathname === "/api/v2/me/inbox" && url.searchParams.get("shape") === "counts";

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

const WRITE_PACING_MS = 150;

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

// SLOW(>=2s): two real pages read ten milestone rows and their linked work.
test("milestone forecast: the outline timeline and priority table agree without a plan document", async ({
  browser,
}) => {
  await createProject({ key: "MNP", name: "Milestones without a plan" });
  const owner = await createIssue({
    project: "MNP",
    title: "Deliver ten pieces",
    labels: ["priority"],
  });
  const members = await createIssues(10, (index) => ({
    project: "MNP",
    title: `Milestone member ${index + 1}`,
  }));
  const [planned, unmeasured, claimed] = members;
  if (planned === undefined || unmeasured === undefined || claimed === undefined)
    throw new Error("The forecast fixture needs three member issues");
  const plan = planFixture("plan-tasks-two-of-ten-hours-one-needing-the-other", planned.key);
  const { artifact } = await createIssueArtifact(planned.key, {
    name: "plan.md",
    content: plan.markdown,
  });
  await putPlan(
    planned.key,
    plan.tasks.map(({ id, needs }) => ({ id, needs: [...needs], steps: ["implementer"] })),
    artifact.id
  );

  await setLiveSessions([plannerSession]);
  const claimHolder = {
    actor: { id: plannerSession.session_id, kind: "session" as const },
    as: "agent" as const,
    agentHeaders: await fakeBrokerSessionHeaders(
      plannerSession.session_id,
      "alice",
      claimed.project
    ),
  };
  await putIssueClaim(claimed.key, claimHolder);
  const completed = ["prepare", "build", "check"];
  const claimPlanId = crypto.randomUUID();
  await putClaimPlan(
    claimed.key,
    {
      id: claimPlanId,
      previous_version: 0,
      tasks: [...completed, "deliver", "deferred"].map((id) => ({ id })),
      version: 1,
    },
    { ...claimHolder, idempotencyKey: crypto.randomUUID() }
  );
  for (const task of completed) {
    await putClaimStepState(claimed.key, task, { action: "start" }, claimHolder);
    const done = await putClaimStepState(claimed.key, task, { action: "done" }, claimHolder);
    expect(done.step.started_at).not.toBeNull();
    expect(done.step.ended_at).not.toBeNull();
  }
  const dayMS = 24 * 60 * 60 * 1_000;
  const now = new Date().setUTCHours(12, 0, 0, 0);
  const due = new Date(now - dayMS).toISOString().slice(0, 10);
  const finish = new Date(now);
  const dateStyle: Intl.DateTimeFormatOptions = {
    day: "numeric",
    month: "short",
    timeZone: "UTC",
  };
  const milestones = {
    ...Object.fromEntries(
      members.map(({ key }, index) => [
        `piece-${index + 1}`,
        {
          name: `Piece ${index + 1}`,
          issues: [key],
          ...(key === claimed.key ? { due_date: due } : {}),
        },
      ])
    ),
    empty: { name: "Piece without work" },
  };
  const alice = await asUser(browser, "alice", { locale: "en-US", timezoneId: "UTC" });
  try {
    await withIssuePage(alice, "alice");
    const seeded = await alice.request.patch(`${baseUrl}/api/v2/issues/${owner.key}`, {
      headers: { Origin: dashboardOrigin },
      data: { milestones },
    });
    expect(seeded.status(), await seeded.text()).toBe(200);
    const page = await alice.newPage();
    await page.clock.setFixedTime(now);
    await page.goto(presetPath(owner.key, "plan"));
    const timeline = page.locator("[data-timeline]");
    await expect(timeline.locator("[data-timeline-milestone]")).toHaveCount(11);
    for (const id of Object.keys(milestones)) {
      await expect(timeline.locator(`[data-timeline-milestone="${id}"]`)).toBeVisible();
    }
    const emptyPlan = page.getByText("This issue has no plan tasks yet.", { exact: true });
    await expect(emptyPlan).toHaveCount(0);
    const noSpeed = "No forecast: 0 of 3 steps finished so far.";
    const plannedOnTimeline = timeline.locator('[data-timeline-milestone="piece-1"]');
    await expect(plannedOnTimeline).toContainText(noSpeed);
    await expect(plannedOnTimeline.getByText(/^At the speed so far:/u)).toHaveCount(0);
    const claimedOnTimeline = timeline.locator('[data-timeline-milestone="piece-3"]');
    await expect(claimedOnTimeline.getByText(/^Late: due /u)).toBeVisible();
    const date = claimedOnTimeline.getByText(/^At the speed so far:/u);
    await expect(date).toHaveClass(/\btext-page-failed\b/u);
    await expect(date).toHaveText(
      `At the speed so far: ${finish.toLocaleDateString("en-US", dateStyle)}.`
    );
    const missingWords = `No forecast: ${unmeasured.key} has no steps yet`;
    await expect(timeline.locator('[data-timeline-milestone="piece-2"]')).toContainText(
      `${missingWords}.`
    );
    const emptyWords = `No forecast: ${owner.key}’s milestone ${milestones.empty.name} has no work listed`;
    await expect(timeline.locator('[data-timeline-milestone="empty"]')).toContainText(
      `${emptyWords}.`
    );

    await page.goto("/priority-issues");
    const table = page.getByRole("region", { name: "Priority issues", exact: true });
    const priorityRow = table.getByRole("row").filter({ hasText: owner.key });
    await priorityRow.getByRole("button", { name: /^Show the milestones of /u }).click();
    await expect(table.getByText("1 late", { exact: true })).toBeVisible();
    const plannedInTable = table.locator(
      '[data-priority-issue-milestone="piece-1"] [data-priority-issue-forecast] > span'
    );
    await expect(plannedInTable).toHaveText(noSpeed);
    await expect(plannedInTable).toHaveClass(/\btext-ink-muted\b/u);
    const datedForecast = table.locator(
      '[data-priority-issue-milestone="piece-3"] [data-priority-issue-forecast] > span'
    );
    const priorityDay = finish
      .toLocaleDateString("en-GB", { ...dateStyle, weekday: "short" })
      .replace(",", "");
    await expect(datedForecast).toHaveText(`At the speed so far: ${priorityDay}.`);
    await expect(datedForecast).toHaveClass(/\btext-danger\b/u);
    const missingForecast = table.locator(
      '[data-priority-issue-milestone="piece-2"] [data-priority-issue-forecast] > span'
    );
    await expect(missingForecast).toHaveText(`${missingWords}.`);
    await expect(missingForecast).toHaveClass(/\btext-ink-muted\b/u);
    await expect(
      table.locator('[data-priority-issue-milestone="empty"] [data-priority-issue-forecast] > span')
    ).toHaveText(`${emptyWords}.`);

    await patchIssue(claimed.key, { labels: ["priority"] });
    const partial = await alice.request.patch(`${baseUrl}/api/v2/issues/${claimed.key}`, {
      headers: { Origin: dashboardOrigin },
      data: {
        milestones: {
          "partial-delivery": {
            name: "Partial delivery",
            due_date: finish.toISOString().slice(0, 10),
            tasks: ["deliver", "deferred"],
          },
        },
      },
    });
    expect(partial.status(), await partial.text()).toBe(200);
    await putClaimPlan(
      claimed.key,
      {
        id: claimPlanId,
        previous_version: 1,
        tasks: [...completed, "deliver"].map((id) => ({ id })),
        version: 2,
      },
      { ...claimHolder, idempotencyKey: crypto.randomUUID() }
    );

    await page.goto(presetPath(claimed.key, "plan"));
    const earliest = timeline.locator(
      '[data-timeline-milestone="partial-delivery"] [data-timeline-milestone-facts]'
    );
    await expect(earliest).toContainText(
      `Not before ${finish.toLocaleDateString("en-US", dateStyle)}. 1 task has no forecast.`
    );
    await expect(earliest.locator(".text-page-failed")).toHaveCount(0);

    await page.goto("/priority-issues");
    const claimRow = table.getByRole("row").filter({ hasText: claimed.key });
    await claimRow.getByRole("button", { name: /^Show the milestones of /u }).click();
    const earliestInTable = table.locator(
      '[data-priority-issue-milestone="partial-delivery"] [data-priority-issue-forecast] > span'
    );
    await expect(earliestInTable).toHaveText(`Not before ${priorityDay}. 1 task has no forecast.`);
    await expect(earliestInTable).not.toHaveClass(/\btext-danger\b/u);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): twelve live member reads and a write through the event feed.
test("milestone forecast: twelve member timelines load four at a time and only the changed timeline rereads", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "MFC", name: "Milestone forecast budget" });
  const owner = await createIssue({ project: "MFC", title: "Deliver twelve pieces" });
  const plan = planFixture("plan-tasks-two-sized-apart", owner.key);
  const { artifact: planDocument } = await createIssueArtifact(owner.key, {
    name: "plan.md",
    content: plan.markdown,
  });
  const members = await createIssues(12, (index) => ({
    project: "MFC",
    title: `Forecast member ${index + 1}`,
  }));
  const closed = await createIssue({ project: "MFC", title: "Work in a finished milestone" });
  const alice = await asUser(browser, "alice");
  const release = Promise.withResolvers<void>();
  try {
    await withIssuePage(alice, "alice");
    const seeded = await alice.request.patch(`${baseUrl}/api/v2/issues/${owner.key}`, {
      headers: { Origin: dashboardOrigin },
      data: {
        milestones: {
          deliver: {
            name: "Deliver",
            issues: members.map(({ key }) => key),
            due_date: new Date().toISOString().slice(0, 10),
          },
          finished: { name: "Finished", done: true, issues: [closed.key] },
        },
      },
    });
    expect(seeded.status(), await seeded.text()).toBe(200);
    await putPlan(
      owner.key,
      plan.tasks.map(({ id, needs }) => ({ id, needs: [...needs], steps: ["implementer"] })),
      planDocument.id
    );
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    const keys = new Set([...members, closed].map(({ key }) => key));
    function timelineKey(url: URL): string | undefined {
      if (
        url.searchParams.get("include") !== "timeline" ||
        url.searchParams.get("exclude") !== "artifacts"
      )
        return undefined;
      const key = /^\/api\/v2\/issues\/([^/]+)$/u.exec(url.pathname)?.[1];
      return key !== undefined && keys.has(key) ? key : undefined;
    }
    const starts: string[] = [];
    const inFlight = new Set<Request>();
    let peak = 0;
    page.on("request", (request) => {
      const key = timelineKey(new URL(request.url()));
      if (request.method() !== "GET" || key === undefined) return;
      starts.push(key);
      inFlight.add(request);
      peak = Math.max(peak, inFlight.size);
    });
    page.on("requestfinished", (request) => inFlight.delete(request));
    page.on("requestfailed", (request) => inFlight.delete(request));
    await page.route("**/api/v2/issues/**", async (route) => {
      if (timelineKey(new URL(route.request().url())) !== undefined) await release.promise;
      await route.continue();
    });
    await page.goto(presetPath(owner.key, "plan"));
    const deliver = page.locator('[data-timeline-milestone="deliver"]');
    await expect(deliver).toBeVisible();
    await expect.poll(() => [...inFlight].length).toBe(4);
    release.resolve();
    await expect(deliver.locator("[data-timeline-milestone-facts]")).toContainText(
      `No forecast: ${members[0]?.key} has no steps yet.`
    );
    await settled(traffic);
    expect(starts.toSorted()).toEqual(members.map(({ key }) => key).sort());
    expect(peak).toBe(4);
    const changed = members[5];
    if (changed === undefined) throw new Error("The forecast fixture has no sixth member");
    await patchIssue(changed.key, { title: "Changed forecast member" });
    await expect.poll(() => starts.length).toBe(13);
    await settled(traffic);
    expect(starts.slice(12)).toEqual([changed.key]);
    await testInfo.attach("forecast reads", {
      body: JSON.stringify({ initial: starts.slice(0, 12), afterEvent: starts.slice(12), peak }),
      contentType: "application/json",
    });
  } finally {
    release.resolve();
    await alice.close();
  }
});

function readPastMark(key: string, seq: number): string {
  return `/api/v1/issues/${key}/events?after=${seq}&limit=1`;
}

async function ownReadMarked(traffic: Traffic, key: string): Promise<void> {
  const read = readPastMark(key, (await getIssue(key)).last_seq);
  await expect
    .poll(() => traffic.gets.includes(read), {
      message: `the page never read ${key} past the reader's own read mark`,
      timeout: 15_000,
    })
    .toBe(true);
}

// SLOW(>=2s): seeding 72 issues, rendering 50 references that each read their target, and 20
// If this test fails because it is brittle, delete it.
test("budget: 20 title writes to issues the page does not show send at most 5 reads, and a change the page shows lands within 2 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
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
  const citing = await createComment(source.key, { body: [links, extras].join("\n") }, bob);
  await expect
    .poll(
      async () => {
        const attempts = (await getComment(citing.id)).comment.deliveries ?? [];
        return {
          neverHeld: attempts.find(({ target }) => target === `session:${neverHeld}`)?.state,
          owed: attempts.filter(({ state }) => state === "pending").length,
        };
      },
      { message: "the citing comment's mentions did not settle", timeout: 30_000 }
    )
    .toEqual({ neverHeld: "failed", owed: 0 });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    await page.clock.install();
    await page.goto(`/issues/${source.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(
      turns.getByRole("link", { name: /^CORE-\d+, Triage, Budget reference \d\d$/ })
    ).toHaveCount(50, { timeout: 60_000 });
    await expect(turns.locator('a[data-dispatch-ref] svg[data-status-glyph="triage"]')).toHaveCount(
      50
    );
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
    await ownReadMarked(traffic, source.key);
    await drainRefreshWindow(page, traffic);
    expect(
      traffic.gets.filter((get) => get.startsWith("/api/v2/known-sessions")),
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
      const key = issueKeyOf(get);
      return key !== undefined && !written.has(decodeURIComponent(key));
    });
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ in the window: ${window.length}; reads of an issue no write touched: ${untouched.length}`
    );
    expect(window.length, `GETs in the window, by path:\n${byPath(window)}`).toBeLessThanOrEqual(5);
    expect(untouched, "reads of an issue no write touched").toEqual([]);

    const renamed = `${targets[0]?.title ?? ""} renamed`;
    await patchIssue(targets[0]?.key ?? "", { title: renamed }, bob);
    await expect(
      turns.getByRole("link", { exact: true, name: `${targets[0]?.key ?? ""}, Triage, ${renamed}` })
    ).toBeVisible({ timeout: 2_000 });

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

function summaryReads(gets: readonly string[], issues: readonly { key: string }[]): string[] {
  const paths = new Set(issues.map(({ key }) => `/api/v1/issues/${key}/summary`));
  return gets.filter((get) => paths.has(get)).sort();
}

const FIRST_LOAD_GETS_BEFORE_CHECK_INS = 67;

// SLOW(>=2s): seeding 51 issues, then a page drawing 50 references that each read their target,
// If this test fails because it is brittle, delete it.
test("first load: a page citing 50 issues reads one summary per citation and one check-in for the open issue", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const { source, targets } = await seedCitations();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    await page.clock.install();
    await tagTimedPolls(page);
    await page.goto(`/issues/${source.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(
      turns.getByRole("link", { name: /^CORE-\d+(, Triage,)? Cited issue \d\d$/ })
    ).toHaveCount(50, { timeout: 60_000 });
    await settled(traffic);
    expect(
      await page.evaluate(
        (count) =>
          (window as unknown as Record<string, { started: number } | undefined>)[count]?.started,
        TIMED_POLL_COUNT
      ),
      "poll intervals the timed-poll tag wrapped"
    ).toBeGreaterThan(0);
    const ownMark = readPastMark(source.key, (await getIssue(source.key)).last_seq);
    const firstLoad = traffic.gets.filter((get) => get !== ownMark);
    await writeFile(testInfo.outputPath("first-load-gets.txt"), `${firstLoad.join("\n")}\n`);
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ at the first load: ${firstLoad.length}`
    );
    expect(summaryReads(firstLoad, targets), "summary reads of the cited issues").toEqual(
      targets.map(({ key }) => `/api/v1/issues/${key}/summary`).sort()
    );
    const checkInRead = `/api/v2/issues/${source.key}?include=check_in&exclude=artifacts`;
    const issueDetailReads = firstLoad.filter((get) =>
      /^\/api\/v2\/issues\/[^/?]+(?:\?|$)/.test(get)
    );
    expect(issueDetailReads, "v2 issue-detail reads at the first load").toEqual([checkInRead]);
    expect(
      firstLoad.length - issueDetailReads.length,
      `GETs at the first load, by path:\n${byPath(firstLoad)}`
    ).toBe(FIRST_LOAD_GETS_BEFORE_CHECK_INS);
  } finally {
    await alice.close();
  }
});

async function statusWrites(browser: Browser, testInfo: TestInfo, setOff?: string): Promise<void> {
  const { source, targets } = await seedCitations();
  const cited = targets[0];
  if (cited === undefined) throw new Error("setup: no cited issue");
  const uncited = await createIssue({ project: "CORE", title: "Uncited issue" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    await page.clock.install();
    await tagTimedPolls(page);
    await page.goto(`/issues/${source.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(
      turns.getByRole("link", { name: /^CORE-\d+, Triage, Cited issue \d\d$/ })
    ).toHaveCount(50, { timeout: 60_000 });
    await eventBarrier(page, traffic, source.key, source.title);
    await ownReadMarked(traffic, source.key);
    await drainRefreshWindow(page, traffic);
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
    const windowOf = async (write: () => Promise<void>): Promise<string[]> => {
      traffic.reset();
      await write();
      await drainRefreshWindow(page, traffic);
      return [...traffic.gets];
    };
    const issueReads = (gets: readonly string[]) =>
      gets.filter((get) => apiPath(get)?.startsWith("issues/"));

    const renaming = await windowOf(async () => {
      await patchIssue(cited.key, { title: `${cited.title} renamed` }, bob);
      await expect(named("Triage", `${cited.title} renamed`)).toHaveCount(1);
    });
    console.log(
      `REFETCH-BUDGET [${testInfo.project.name}] GETs under /api/ after a rename: ${renaming.length}`
    );
    // The windows below are compared with this one, and two empty lists compare equal, so a
    // rename that read nothing would make each later comparison pass on nothing.
    expect(issueReads(renaming), "issue reads after a rename").not.toEqual([]);

    for (const { before, status, words } of [
      { before: "Triage", status: "in_progress", words: "In progress" },
      { before: "In progress", status: "done", words: "Done" },
    ] as const) {
      const title = `${cited.title} renamed before ${status}`;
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
          status
        );
        if (setOff !== undefined) {
          await page.evaluate((path) => {
            void fetch(path).then((answer) => answer.text());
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
// If this test fails because it is brittle, delete it.
test("status writes: moving and closing a cited issue each send no more reads than renaming it, and a newly cited issue's summary is read once", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await statusWrites(browser, testInfo);
});

for (const path of TIMED_POLLS) {
  // SLOW(>=2s): the status writes row up to its first move: seeding 52 issues, an event barrier
  // If this test fails because it is brittle, delete it.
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
    const [moved = ""] = message.split("\nafter a rename");
    expect(moved).toContain("GETs after the move to in_progress, by path:");
    expect(moved).toMatch(new RegExp(`^1 × ${path}$`, "m"));
  });
}

// If this test fails because it is brittle, delete it.
test("sidebar: an issue event while the sidebar's first reads are in flight discards none of them", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const subject = await createIssue({ project: "OTHER", title: "Sidebar subject" });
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
      waitingCount: isCountRead,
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
    const release = Promise.withResolvers<void>();
    const arrived = (Object.keys(reads) as Read[]).map((name) => {
      const reached = Promise.withResolvers<void>();
      let routed = 0;
      return {
        reached: reached.promise,
        route: page.route(reads[name], async (route) => {
          routed += 1;
          if (route.request().method() !== "GET" || routed > 1) {
            await route.fallback();
            return;
          }
          const response = await route.fetch();
          reached.resolve();
          await release.promise;
          await route.fulfill({ response }).catch(() => undefined);
        }),
      };
    });
    await Promise.all(arrived.map(({ route }) => route));

    await page.clock.install();
    await page.goto(`/issues/${subject.key}`);
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await Promise.all(arrived.map(({ reached }) => reached));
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
// If this test fails because it is brittle, delete it.
test("pin: a pin from another tab shows in this tab's sidebar within 2 s with one pinned-list read", async ({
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
      const { pathname } = new URL(request.url());
      if (
        request.method() === "GET" &&
        (pathname === "/api/v1/me/replies" || pathname === "/api/v2/me/inbox")
      ) {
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
      if (request.method() === "GET" && isCountRead(new URL(request.url()))) {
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
      const key = issueKeyOf(get);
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
      if (request.method() === "GET" && isCountRead(new URL(request.url()))) {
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
        const key = issueKeyOf(get);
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

// The Board draws each column from `GET /api/v2/projects/{key}/issues`, one read for a cell's
// page and one for its count (`web/src/api/board-reads.ts`). The project page's table reads
// `GET /api/v1/issues?project=`, which no Board column sends, so a counter on that path counts
// none of the Board's reads whatever the Board does. The floor below, not the ceiling, is what
// keeps this row able to fail: the two controls under it move the counter off the Board's path
// and take the Board off the page, and each must break that floor.
const BOARD_CELL_READS = 7;

type CountedRead = (url: URL) => boolean;

const boardCellRead: CountedRead = (url) => url.pathname === "/api/v2/projects/CORE/issues";

const projectTableRead: CountedRead = (url) =>
  /^\/api\/v[12]\/issues$/.test(url.pathname) && url.searchParams.get("project") === "CORE";

async function projectBoard(
  browser: Browser,
  testInfo: TestInfo,
  {
    counted = boardCellRead,
    drawsBoard = true,
    saw,
  }: { counted?: CountedRead; drawsBoard?: boolean; saw?: (reads: number) => void } = {}
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issues = await createIssues(20, (index) => ({
    project: "CORE",
    title: `Board card ${String(index + 1).padStart(2, "0")}`,
  }));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 3_200, width: 1280 });
    const traffic = watchTraffic(page);
    let cellReads = 0;
    page.on("request", (request) => {
      if (request.method() === "GET" && counted(new URL(request.url()))) cellReads += 1;
    });
    await page.clock.install();
    await page.goto("/projects/CORE");
    const board = page.getByRole("region", { name: "Project board", exact: true });
    const table = page.getByRole("table", { name: "Project issues table" });
    if (drawsBoard) await page.getByRole("button", { name: "Board", exact: true }).click();
    const shown = (key: string, title: string) =>
      drawsBoard
        ? board.getByRole("article", { name: `${key} ${title}`, exact: true })
        : table.getByRole("row", { name: `${key} ${title}` });
    const first = issues[0];
    const last = issues[issues.length - 1];
    if (first === undefined || last === undefined) throw new Error("no issues seeded");
    await expect(shown(last.key, last.title)).toBeVisible();
    await expect(drawsBoard ? table : board).toHaveCount(0);
    let barrier = 0;
    await expect
      .poll(
        async () => {
          barrier += 1;
          const title = `${first.title} (barrier ${barrier})`;
          await patchIssue(first.key, { title }, bob);
          try {
            await expect(shown(first.key, title)).toBeVisible({ timeout: 2_000 });
            return true;
          } catch {
            return false;
          }
        },
        { intervals: [0], timeout: 30_000 }
      )
      .toBe(true);
    await drainRefreshWindow(page, traffic);
    cellReads = 0;

    const startedAt = Date.now();
    for (const [index, issue] of issues.entries()) {
      await until(startedAt + index * 250);
      await patchIssue(issue.key, { title: `${issue.title} renamed` }, bob);
    }
    await expect(shown(last.key, `${last.title} renamed`)).toBeVisible({ timeout: 2_000 });
    await drainRefreshWindow(page, traffic);
    console.log(`REFETCH-BOARD [${testInfo.project.name}] counted reads: ${cellReads}`);
    saw?.(cellReads);
    expect(cellReads, "reads of the counted path in the window").toBeGreaterThan(0);
    expect(cellReads, "the counted path's reads against the budget").toBeLessThanOrEqual(
      BOARD_CELL_READS
    );
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): the 20 writes 250 ms apart the title names: their span is the measurement.
// If this test fails because it is brittle, delete it.
test(`project board: 20 title writes 250 ms apart send 1 to ${BOARD_CELL_READS} cell reads and the last title shows within 2 s`, async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await projectBoard(browser, testInfo);
});

for (const { counted, drawsBoard, what } of [
  {
    counted: projectTableRead,
    drawsBoard: true,
    what: "a counter on the list the Board never reads",
  },
  { counted: boardCellRead, drawsBoard: false, what: "a page that draws no Board" },
]) {
  // SLOW(>=2s): the board row's own 20 writes, which this control runs to that row's count.
  // If this test fails because it is brittle, delete it.
  test(`project board's control: ${what} counts no read, and the row fails`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(60_000);
    let observed: number | undefined;
    const failure = await projectBoard(browser, testInfo, {
      counted,
      drawsBoard,
      saw: (reads) => {
        observed = reads;
      },
    }).then(
      () => undefined,
      (error: unknown) => error
    );
    const message = failure instanceof Error ? failure.message : String(failure);
    console.log(
      `REFETCH-BOARD-CONTROL [${testInfo.project.name}] ${what}: counted ${String(observed)}: ${message.replaceAll("\n", " | ")}`
    );
    // The count the row read, which the body hands out before it asserts anything: an error
    // from the seed or the writes leaves it unset, so no such error can stand in for the floor.
    expect(observed, "the reads the row counted").toBe(0);
    expect(failure, "the project board row fails").toBeInstanceOf(Error);
    // Each assertion of the row carries its own label, and Playwright colours the values it
    // prints but not these, so the labels say which one failed where `> 0` would not.
    expect(message, "the row fails at its floor").toContain(
      "reads of the counted path in the window"
    );
    expect(message, "the row fails at its floor").not.toContain(
      "the counted path's reads against the budget"
    );
  });
}

// SLOW(>=2s): the 20 writes 250 ms apart the title names: their span is the measurement. The
// If this test fails because it is brittle, delete it.
test("project issues table: 20 title writes 250 ms apart send at most 7 project reads and the last title shows within 2 s", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issues = await createIssues(20, (index) => ({
    project: "CORE",
    title: `Table row ${String(index + 1).padStart(2, "0")}`,
  }));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const traffic = watchTraffic(page);
    let listReads = 0;
    page.on("request", (request) => {
      if (request.method() === "GET" && projectTableRead(new URL(request.url()))) listReads += 1;
    });
    await page.clock.install();
    await page.goto("/projects/CORE");
    const table = page.getByRole("table", { name: "Project issues table" });
    await expect(table).toBeVisible();
    const first = issues[0];
    if (first === undefined) throw new Error("no issues seeded");
    await expect(
      page.getByRole("tab", { name: `Open ${issues.length}`, exact: true })
    ).toBeVisible();
    await expect(table.getByRole("row", { name: `${first.key} ${first.title}` })).toBeVisible();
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
    listReads = 0;

    const startedAt = Date.now();
    for (const [index, issue] of [...issues].reverse().entries()) {
      await until(startedAt + index * 250);
      await patchIssue(issue.key, { title: `${issue.title} renamed` }, bob);
    }
    await expect(
      table.getByRole("row", { name: `${first.key} ${first.title} renamed` })
    ).toBeVisible({ timeout: 2_000 });
    await drainRefreshWindow(page, traffic);
    console.log(`REFETCH-TABLE [${testInfo.project.name}] project reads: ${listReads}`);
    expect(listReads, "reads of the counted path in the window").toBeGreaterThan(0);
    expect(listReads, "the counted path's reads against the budget").toBeLessThanOrEqual(7);
  } finally {
    await alice.close();
  }
});

function emptyBackgroundBudget(): Promise<void> {
  const { promise, reject, resolve } = Promise.withResolvers<void>();
  const open = indexedDB.open("dispatch-background-reads", 1);
  open.onerror = () => reject(open.error);
  open.onsuccess = () => {
    const transaction = open.result.transaction("starts", "readwrite");
    transaction.objectStore("starts").put({ at: Date.now(), left: 0 }, "left");
    transaction.onabort = () => reject(transaction.error);
    transaction.oncomplete = () => {
      open.result.close();
      resolve();
    };
  };
  return promise;
}

test("two tabs of one browser take the starts of their background reads from one budget", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Shared budget" });
  await createComment(issue.key, { body: "A comment from before the load." }, bob);
  const alice = await asUser(browser, "alice");
  try {
    const starts: { readonly at: number; readonly tab: number }[] = [];
    const tabs: { readonly page: Page; readonly traffic: Traffic }[] = [];
    let title = "Shared budget";
    for (const tab of [0, 1]) {
      const page = await alice.newPage();
      const traffic = watchTraffic(page);
      page.on("request", (request) => {
        if (request.headers()[DISPATCH_WEB_READ_HEADER.toLowerCase()] === "background") {
          starts.push({ at: Date.now(), tab });
        }
      });
      tabs.push({ page, traffic });
      await page.goto(`/issues/${issue.key}/conversation`);
      await expect(
        page.getByText("A comment from before the load.", { exact: true }).first()
      ).toBeVisible();
      title = await eventBarrier(page, traffic, issue.key, title);
    }
    for (const { page, traffic } of tabs) {
      const header = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
      await expect(header).toHaveText(title);
      await settled(traffic);
    }

    await tabs[0]?.page.evaluate(emptyBackgroundBudget);
    const emptied = Date.now();
    starts.length = 0;
    await createComment(issue.key, { body: "A comment both tabs read." }, bob);
    await patchIssue(issue.key, { title: "Read in both tabs" }, bob);
    for (const { page } of tabs) {
      const header = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
      await expect(header).toHaveText("Read in both tabs", { timeout: 30_000 });
      await expect(
        page.getByText("A comment both tabs read.", { exact: true }).first()
      ).toBeVisible({ timeout: 30_000 });
    }
    await expect.poll(() => starts.length, { timeout: 30_000 }).toBeGreaterThanOrEqual(4);

    const waits = starts.map(({ at }) => at - emptied).sort((left, right) => left - right);
    const counted = `background starts after the budget was empty, in ms: ${waits.join(", ")}`;
    expect(new Set(starts.map(({ tab }) => tab)).size, counted).toBe(2);
    expect(
      waits.filter((wait, index) => wait < (index - 1) * BACKGROUND_REFILL_MS),
      counted
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});
