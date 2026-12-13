/** @stack real inventories the routed app, its shell and real server answers. Deferred reads and
 * replies are consequences of real seeded writes, not mocked query answers. */
import type { Preset } from "../web/src/features/issue-page/page-words";
import { setLiveSessions } from "./agents";
import { getIssue, listComments } from "./api";
import { FIRST_LOAD_ACTS, runFirstLoadAct } from "./first-load-acts";
import {
  expectCanonicalView,
  namesPath,
  seedFirstLoad,
  treeNamesPath,
  VIEWS,
  viewPath,
} from "./first-load-fixture";
import { nextFrames } from "./frames";
import { seedReviewList, seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { blockNode, nodeRow } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { reviewFlag } from "./issue-page-q";
import { modKey } from "./keyboard-palette";
import { refPicker } from "./ref-picker";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

test.beforeEach(async ({ page }, info) => {
  await page.setViewportSize(
    info.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 }
  );
});

/** These are test literals, not VIEW_READS or production query factories. A new mounted producer
 * must change this inventory, even when another consumer already asks for the same route.
 * Read-mark PUTs are recorded alongside the inventory but are writes, not first-load reads. */
async function expectedInventory(seed: WholeIssueSeed, view: Preset): Promise<string[]> {
  const issue = await getIssue(seed.key);
  const slugOf = (id: string) => {
    const artifact = issue.artifacts?.find((artifact) => artifact.id === id);
    if (artifact === undefined) throw new Error(`The issue holds no artifact ${id}`);
    return artifact.slug;
  };
  const specSlug = slugOf(seed.specArtifactId);
  const planSlug = slugOf(seed.planArtifactId);
  const verificationSlug = slugOf(seed.verificationArtifactId);
  const key = seed.key;
  const root = `dispatch://${key}`;
  const statement = (id: string) => `${root}/spec#b-${id}`;
  // addDocumentBlocks keeps the summary callout's artifact address; only requirements use /spec.
  const summary = `${root}/artifact/${specSlug}#b-summary`;
  const task = (id: string) => `${root}/artifact/${planSlug}#b-${id}`;
  const check = (id: string) => `${root}/artifact/${verificationSlug}#b-${id}`;
  // A decision is a `decision` block of the spec, named by the spec's address the decisions read
  // answers for it (`DecisionEntry.ref`).
  const decision = statement;
  const requirements = [
    "r1",
    "r2",
    "r3",
    "r4",
    "r5",
    "r6",
    "r7",
    "r8",
    "r9",
    "r10",
    "r11",
    "r12",
    "r-cites",
  ].map(statement);
  const allTasks = ["t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"].map(task);
  const allDecisions = seed.decisions.map(decision);
  const asks = [`${root}/ask/${seed.answeredAskId}`, `${root}/ask/${seed.openQuestion.askId}`];
  const cited = `${root}/artifact/${seed.documents.cited}`;
  const names: Record<Preset, readonly string[]> = {
    conversation: [
      root,
      summary,
      ...requirements,
      cited,
      ...["c2", "c3", "c4", "c5"].map(check),
      // Task 2 is drawn under requirement 2's open branch; its needs chip names task 1 as well.
      ...["t1", "t2", "t3", "t4", "t5", "t9"].map(task),
      ...allDecisions,
      ...asks,
      ...seed.comments.threads.map((id) => `${root}/comment/${id}`),
      `${root}/comment/${seed.comments.anchored}`,
      `${root}/message/${seed.messages.root}`,
    ],
    spec: [root, summary, ...requirements, `${root}/ask/${seed.answeredAskId}`],
    verification: [root, ...requirements],
    plan: [root, ...allTasks, ...["r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"].map(statement)],
    decisions: [
      root,
      ...allDecisions,
      ...asks,
      ...["r1", "r2", "r3", "r4", "r5", "r6"].map(statement),
    ],
    dashboard: [],
    threads: [],
  };
  // IssueMarginPanel mounts GitHubLink only with Details and Development open, never here.
  const common = [
    "GET /api/v1/credential-requests?approver=me",
    "GET /api/v1/inbox",
    "GET /api/v1/me/agents/state",
    "GET /api/v1/me/replies?kind=reply%2Cagent&limit=1",
    "GET /api/v1/me/state",
    "GET /api/v1/projects",
    `GET /api/v1/projects/LAY/architecture-sources`,
    `GET /api/v1/projects/LAY/architecture`,
    `GET /api/v1/issues/${key}?artifacts=brief`,
    `GET /api/v1/issues/${key}/asks?state=open`,
    `GET /api/v1/issues/${key}/decisions?outline=true`,
    `GET /api/v1/issues/${key}/comments?artifact=${seed.specArtifactId}`,
    `GET /api/v1/issues/${key}/subscribers`,
    `GET /api/v1/me/replies?issue=${key}&state=unread`,
    `GET /api/v1/artifacts/${seed.specArtifactId}/blocks`,
    `GET /api/v1/artifacts/${seed.planArtifactId}/blocks`,
    `GET /api/v1/artifacts/${seed.verificationArtifactId}/blocks`,
    "GET /api/v1/agents/states?id=issue-layout-planner",
  ];
  const byView: Record<Preset, readonly string[]> = {
    conversation: [
      `GET /api/v1/issues/${key}/results?results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage`,
      `GET /api/v1/issues/${key}/comments`,
      `GET /api/v1/issues/${key}/messages?outline=true`,
      `GET /api/v1/issues/${key}/events?limit=1&order=desc&fields=marks`,
      // Opening on the waiting question mounts its thread's read mark.
      `GET /api/v1/me/replies?issue=${key}&limit=200`,
    ],
    spec: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
    ],
    verification: [
      `GET /api/v1/issues/${key}/results?results=drawn`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      // Verification's Author uses useAgentText's cached titles, not AgentName's registry read.
    ],
    plan: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
    ],
    decisions: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/me/replies?issue=${key}&limit=200`,
    ],
    dashboard: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/issues/${key}/handoffs`,
      `GET /api/v1/artifacts/${seed.specArtifactId}/text?blocks=true`,
      // Dashboard's legionIssueQuery subscribes /ws/live; it sends no /legion GET.
      `GET ${namesPath([
        statement("r1"),
        statement("r2"),
        statement("r3"),
        statement("r4"),
        statement("r5"),
        `${root}/ask/${seed.answeredAskId}`,
      ])}`,
    ],
    threads: [
      `GET /api/v1/issues/${key}/results?check_words=none&results=standing`,
      `GET /api/v1/issues/${key}/asks?state=all&words=none`,
      `GET /api/v1/issues/${key}/coverage?words=none`,
      `GET /api/v1/issues/${key}/comments?limit=20&person=in&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/messages?limit=20&person=in&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/asks?limit=20&thread=1&order=activity&replies=heads`,
      `GET /api/v1/issues/${key}/events?limit=200&order=desc&fields=marks`,
    ],
  };
  // The tree's one names read, under cited=include, names what its blocks' words cite as well:
  // the requirements' citations of the cited document on Spec and Verification among them, which
  // wordless coverage leaves to that read.
  return [
    ...common,
    ...byView[view],
    ...(names[view].length === 0 ? [] : [`GET ${treeNamesPath(names[view])}`]),
  ].sort();
}

for (const view of VIEWS) {
  // SLOW(>=2s): writes the whole real-stack issue, loads its shell and waits for 1,500 ms of quiet.
  test(`${view} first load has its literal request inventory with Details shut @phone`, async ({
    page,
  }, info) => {
    test.setTimeout(150_000);
    const seed = await seedWholeIssue();
    const expected = await expectedInventory(seed, view);
    const traffic = watchApiRequests(page);
    await gotoIssue(page, viewPath(seed.key, view));
    await expectCanonicalView(page, seed, view);
    await expectLoadSettled(traffic);
    await info.attach("first-load-requests", {
      body: JSON.stringify(traffic.requests, null, 2),
      contentType: "application/json",
    });
    expect(
      traffic.requests
        .filter(({ method }) => method === "GET")
        .map(({ method, path }) => `${method} ${path}`)
        .sort()
    ).toEqual(expected);
  });
}

for (const act of FIRST_LOAD_ACTS) {
  // SLOW(>=2s): real fixture writes, one cold load, the deferred act and the settled literal list.
  test(`${act.title}: literal act request inventory @phone`, async ({ page }, info) => {
    test.setTimeout(180_000);
    await runFirstLoadAct(page, act, info, false);
  });
}

/** Literal old requests that no first load may send, independently of production query options. */
const MOVED_READS = [
  { read: "whole results", views: VIEWS, old: (key: string) => `/api/v1/issues/${key}/results` },
  {
    read: "check words in counts-sized results",
    views: ["dashboard", "spec", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/results?results=standing`,
  },
  {
    read: "whole issue and artifact version histories",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}`,
  },
  {
    read: "whole comments outside Conversation",
    views: ["dashboard", "spec", "verification", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments`,
  },
  {
    read: "whole comments for the Changes count",
    views: ["dashboard", "spec", "verification", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments`,
  },
  {
    read: "whole messages, including Conversation",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/messages`,
  },
  { read: "whole agents list", views: VIEWS, old: () => "/api/v1/agents" },
  { read: "names of folded or unshown rows", views: VIEWS, old: undefined },
  {
    read: "own-issue summary for a cited document's name",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/summary`,
  },
  {
    read: "whole one-event head",
    views: ["conversation"] as const,
    old: (key: string) => `/api/v1/issues/${key}/events?limit=1&order=desc`,
  },
  {
    read: "whole 200-event Threads page",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/events?limit=200&order=desc`,
  },
  {
    read: "whole comment thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments?limit=20&person=in&order=activity`,
  },
  {
    read: "whole message thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/messages?limit=20&person=in&order=activity`,
  },
  {
    read: "whole ask thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/asks?limit=20&thread=1&order=activity`,
  },
  {
    read: "whole asks on count-only views",
    views: ["dashboard", "verification", "plan", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/asks?state=all`,
  },
  {
    read: "whole coverage on count-only views",
    views: ["dashboard", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/coverage`,
  },
  {
    read: "legacy decisions members and duplicate unlinked ask words",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/decisions`,
  },
] as const;

for (const view of VIEWS) {
  // SLOW(>=2s): one real fixture and one cold settled load checks every absence rule for the view.
  test(`${view}: every moved read is absent from one settled first load @phone`, async ({
    page,
  }) => {
    test.setTimeout(180_000);
    const seed = await seedWholeIssue();
    const plan = (await getIssue(seed.key)).artifacts?.find(({ id }) => id === seed.planArtifactId);
    if (plan === undefined) throw new Error("The issue holds no Plan artifact");
    const traffic = watchApiRequests(page);
    await gotoIssue(page, viewPath(seed.key, view));
    await expectCanonicalView(page, seed, view);
    await expectLoadSettled(traffic);
    const paths = traffic.requests.filter(({ method }) => method === "GET").map(({ path }) => path);
    for (const moved of MOVED_READS) {
      if (!(moved.views as readonly string[]).includes(view)) continue;
      if (moved.old !== undefined) expect(paths, moved.read).not.toContain(moved.old(seed.key));
      else {
        // Plan legitimately names its tasks, but no check; no other view first draws task t7.
        const forbidden =
          view === "plan"
            ? `dispatch://${seed.key}/artifact/verification-md#b-c6`
            : `dispatch://${seed.key}/artifact/${plan.slug}#b-t7`;
        const refs = paths
          .filter((path) => path.startsWith("/api/v1/reference-targets?"))
          .flatMap((path) => new URL(path, "http://test.invalid").searchParams.getAll("ref"));
        expect(refs, moved.read).not.toContain(forbidden);
      }
    }
  });
}

// SLOW(>=2s): a real brief issue read, then Details' opening and its Files row.
test("Files draws the brief answer's version count in the opening commit, with no whole issue read @phone", async ({
  page,
}, info) => {
  const act = FIRST_LOAD_ACTS.find(({ id }) => id === "details-spec");
  if (act === undefined) throw new Error("No Details act implements the version-count replacement");
  await runFirstLoadAct(page, act, info, false);
});

// SLOW(>=2s): submits a real Change, then cold-loads the narrowed count from the server.
test("Changes count uses the comments of the document a decision stands in (the spec's), without a whole comments read @phone", async ({
  page,
}) => {
  const seed = await seedReviewList();
  await gotoIssue(page, viewPath(seed.key, "decisions"));
  const desktop = (page.viewportSize()?.width ?? 1440) >= 1280;
  const row = nodeRow(page, blockNode(seed.specSlug, seed.tiedNewer)).first();
  if (desktop) await expect(reviewFlag(page)).toHaveText("2");
  await row.locator('[data-row-action="change"]').click();
  await row.getByLabel("Your change").fill("The first-load fixture requests a real change.");
  await row.getByRole("button", { exact: true, name: "Send change" }).click();
  if (desktop) await expect(reviewFlag(page)).toHaveText("1");
  await expect(row.locator('[data-row-action="change"]')).toHaveCount(0);
  const change = (await listComments(seed.key)).find(
    (comment) => comment.body === "The first-load fixture requests a real change."
  );
  expect(change).toBeDefined();
  const artifact = (await getIssue(seed.key)).artifacts?.find(({ slug }) => slug === seed.specSlug);
  expect(artifact).toBeDefined();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, viewPath(seed.key, "spec"));
  await expect(page.getByRole("tree", { exact: true, name: "Issue tree" })).toBeVisible();
  if (desktop) await expect(reviewFlag(page)).toHaveText("1");
  await expectLoadSettled(traffic);
  const paths = traffic.requests.map(({ path }) => path);
  expect(paths).toContain(`/api/v1/issues/${seed.key}/comments?artifact=${artifact?.id}`);
  expect(paths).not.toContain(`/api/v1/issues/${seed.key}/comments`);
});

// SLOW(>=2s): a real person-participating message thread, loaded through the outline option.
test("Conversation draws its person-participating thread from messages?outline=true @phone", async ({
  page,
}) => {
  const seed = await seedWholeIssue();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, viewPath(seed.key, "conversation"));
  await expect(nodeRow(page, seed.messages.root)).toContainText(
    "The tree is folded to the frontier."
  );
  await expectLoadSettled(traffic);
  expect(traffic.requests.map(({ path }) => path)).toContain(
    `/api/v1/issues/${seed.key}/messages?outline=true`
  );
  expect(traffic.requests.map(({ path }) => path)).not.toContain(
    `/api/v1/issues/${seed.key}/messages`
  );
});

// SLOW(>=2s): loads the real issue and unfolds the cited-document row.
test("Conversation draws the cited document's own name from the issue read without a summary request @phone", async ({
  page,
}) => {
  const seed = await seedWholeIssue();
  const spec = (await getIssue(seed.key)).artifacts?.find(({ id }) => id === seed.specArtifactId);
  if (spec === undefined) throw new Error("The issue holds no Spec artifact");
  const traffic = watchApiRequests(page);
  await gotoIssue(page, viewPath(seed.key, "conversation"));
  const row = nodeRow(page, blockNode(spec.slug, seed.documents.citingBlock)).first();
  await expect(row).toBeVisible();
  await expect(
    row.locator(`a[href="/issues/${seed.key}/artifacts/${seed.documents.cited}"]`).first()
  ).toBeVisible();
  await expectLoadSettled(traffic);
  expect(traffic.requests.map(({ path }) => path)).toContain(
    `/api/v1/issues/${seed.key}?artifacts=brief`
  );
  expect(traffic.requests.map(({ path }) => path)).not.toContain(
    `/api/v1/issues/${seed.key}/summary`
  );
});

for (const view of ["conversation", "threads"] as const) {
  // SLOW(>=2s): a real event log supplies the read mark or the thread activity marks.
  test(`${view === "conversation" ? "Conversation keeps the read mark with events?limit=1&order=desc&fields=marks" : "Threads keeps its seeded thread rows and activity marks from fields=marks"} @phone`, async ({
    page,
  }) => {
    const seed = await seedWholeIssue();
    const traffic = watchApiRequests(page);
    await gotoIssue(page, viewPath(seed.key, view));
    await expectCanonicalView(page, seed, view);
    await expectLoadSettled(traffic);
    expect(traffic.requests.map(({ path }) => path)).toContain(
      `/api/v1/issues/${seed.key}/events?limit=${view === "conversation" ? 1 : 200}&order=desc&fields=marks`
    );
    if (view === "conversation") await expect(page.locator("[data-outline-end]")).toHaveCount(1);
    else
      await expect(
        page.locator(`[data-thread-row="${seed.comments.threads[0]}"] [data-thread-activity] time`)
      ).toHaveAttribute("datetime", /\d{4}-/);
  });
}

// SLOW(>=2s): a cold addressed question is read through its own real route.
test("a cold link to a closed question on Verification draws its words with the focus on it @phone", async ({
  page,
}) => {
  const seed = await seedWholeIssue();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, `${viewPath(seed.key, "verification")}&ask=${seed.answeredAskId}`);
  const question = nodeRow(page, seed.answeredAskId).first();
  await expect(question).toContainText("Which addresses must the new page still answer?");
  await expect(question).toBeFocused();
  await expectLoadSettled(traffic);
  const paths = traffic.requests.map(({ path }) => path);
  expect(paths).toContain(`/api/v1/asks/${seed.answeredAskId}`);
  expect(paths).toContain(`/api/v1/issues/${seed.key}/asks?state=all&words=none`);
  expect(paths).not.toContain(`/api/v1/issues/${seed.key}/asks?state=all`);
});

// SLOW(>=2s): a real addressed task cold-loads Plan and its narrowed results.
test("a link to a Plan task reads no whole results @phone", async ({ page }) => {
  const seed = await seedWholeIssue();
  const plan = (await getIssue(seed.key)).artifacts?.find(({ id }) => id === seed.planArtifactId);
  if (plan === undefined) throw new Error("The issue holds no Plan artifact");
  const traffic = watchApiRequests(page);
  await gotoIssue(page, `${viewPath(seed.key, "plan")}#b-${seed.planTasks[0]}`);
  const row = nodeRow(page, blockNode(plan.slug, seed.planTasks[0] ?? "")).first();
  await expect(row).toContainText("Task 1 of the redesign");
  await expect(row).toBeFocused();
  await expectLoadSettled(traffic);
  expect(
    traffic.requests.filter(({ path }) => path === `/api/v1/issues/${seed.key}/results`)
  ).toEqual([]);
  expect(traffic.requests.map(({ path }) => path)).toContain(
    `/api/v1/issues/${seed.key}/results?check_words=none&results=standing`
  );
});

// SLOW(>=2s): keeps one SPA/query cache while visiting Settings and returning through Recents.
test("after new-page narrowed answers, today's page sends its defaults and draws its unchanged rows @phone", async ({
  page,
}) => {
  const seed = await seedFirstLoad();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, viewPath(seed.key, "plan"));
  await expect(page.locator("[data-plan-chart]")).toContainText("Task 1 of the redesign");
  await expectLoadSettled(traffic);
  await page.evaluate(() => {
    (window as Window & { __firstLoadCacheMarker?: boolean }).__firstLoadCacheMarker = true;
  });
  await page.keyboard.press("g");
  await page.keyboard.press("s");
  await expect(page.getByRole("heading", { name: "Settings", exact: true })).toBeVisible();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const recent = page
    .getByRole("dialog", { name: "Search", exact: true })
    .locator(`[id="search-option-recent-/issues/${seed.key}"]`);
  await expect(recent).toHaveCount(1);
  await expect(recent).toBeVisible();
  traffic.reset();
  await recent.click();
  await expect(page).toHaveURL(`/issues/${seed.key}`);
  await expect(page.locator("[data-issue-page]")).toHaveCount(0);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toBeVisible();
  await expectLoadSettled(traffic);
  expect(
    await page.evaluate(
      () => (window as Window & { __firstLoadCacheMarker?: boolean }).__firstLoadCacheMarker
    )
  ).toBe(true);
  const paths = traffic.requests.filter(({ method }) => method === "GET").map(({ path }) => path);
  for (const path of [
    `/api/v1/issues/${seed.key}`,
    `/api/v1/issues/${seed.key}/coverage`,
    `/api/v1/issues/${seed.key}/asks?state=all`,
    `/api/v1/issues/${seed.key}/comments`,
    "/api/v1/agents",
  ])
    expect(paths).toContain(path);
  await expect(page.locator("body")).toContainText(
    "Requirement 2 of the redesign stands on a row of its own."
  );
  await page.getByRole("tab", { name: "Verification", exact: true }).click();
  await expectLoadSettled(traffic);
  expect(
    traffic.requests.filter(({ method }) => method === "GET").map(({ path }) => path)
  ).toContain(`/api/v1/issues/${seed.key}/results`);
  await expect(page.locator("body")).toContainText(
    "The newest result remains drawn before earlier results open."
  );
  await page.getByRole("tab", { name: "Conversation", exact: true }).click();
  await expectLoadSettled(traffic);
  expect(
    traffic.requests.filter(({ method }) => method === "GET").map(({ path }) => path)
  ).toContain(`/api/v1/issues/${seed.key}/messages`);
});

// SLOW(>=2s): holds real answers, drops them to exercise failure, then retries the real route.
test("a deferred read keeps one busy request, focuses Retry after failure, retries, and reopens from the cache @phone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const act = FIRST_LOAD_ACTS.find(({ id }) => id === "earlier-results");
  if (act === undefined) throw new Error("No earlier-results act implements the state table");
  const start = await act.prepare(page);
  const traffic = watchApiRequests(page);
  await gotoIssue(page, start.path);
  const ready = await start.ready();
  await expectLoadSettled(traffic);
  const read = ready.reads[0];
  if (read === undefined) throw new Error("The earlier-results act declares no required read");
  let failing = true;
  let count = 0;
  const gate = Promise.withResolvers<void>();
  await page.route(
    (url) => `${url.pathname}${url.search}` === read,
    async (route) => {
      count += 1;
      const response = await route.fetch();
      if (failing) {
        await gate.promise;
        await route.abort("failed");
      } else await route.fulfill({ response });
    }
  );
  try {
    await ready.press();
    const control = page.locator(ready.input).first();
    await expect(control).toHaveAttribute("aria-busy", "true");
    await expect.poll(() => count).toBe(1);
    await ready.press();
    await nextFrames(page);
    expect(count).toBe(1);
    await expect(control).toHaveAttribute("aria-busy", "true");
    gate.resolve();
    const retry = page.getByRole("button", { name: "Retry", exact: true }).first();
    await expect(retry).toBeVisible();
    await expect(retry).toBeFocused();
    const failedCount = count;
    failing = false;
    await retry.click();
    await ready.drawn();
    await expectLoadSettled(traffic);
    expect(count).toBe(failedCount + 1);
    await ready.press();
    await expect(control).toHaveAttribute("aria-expanded", "false");
    traffic.reset();
    await ready.press();
    await ready.drawn();
    await expectLoadSettled(traffic);
    expect(traffic.requests.filter(({ method }) => method === "GET")).toEqual([]);
  } finally {
    gate.resolve();
  }
});

// SLOW(>=2s): the shared picker's real list fails, refreshes on reopening, and retains held rows.
test("the shared picker says unreachable with no Retry, refreshes each opening once, and keeps held rows visible @phone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const act = FIRST_LOAD_ACTS.find(({ id }) => id === "mention-picker");
  if (act === undefined) throw new Error("No mention act implements the picker exception");
  const start = await act.prepare(page);
  const traffic = watchApiRequests(page);
  await gotoIssue(page, start.path);
  const ready = await start.ready();
  await expectLoadSettled(traffic);
  let mode: "fail" | "answer" | "hold" = "fail";
  let count = 0;
  const held = Promise.withResolvers<void>();
  await page.route(
    (url) => url.pathname === "/api/v1/agents" && url.search === "",
    async (route) => {
      count += 1;
      const response = await route.fetch();
      if (mode === "fail") await route.abort("failed");
      else {
        if (mode === "hold") await held.promise;
        await route.fulfill({ response });
      }
    }
  );
  try {
    await ready.press();
    await expect(page.getByTestId("agent-list-unreachable")).toBeVisible();
    await expect(refPicker(page).getByRole("button", { exact: true, name: "Retry" })).toHaveCount(
      0
    );
    const failedCount = count;
    await composerField(page).press("Escape");
    await composerField(page).fill("");
    mode = "answer";
    await ready.press();
    await ready.drawn();
    await expectLoadSettled(traffic);
    expect(count).toBe(failedCount + 1);
    await composerField(page).press("Escape");
    await composerField(page).fill("");
    await setLiveSessions([
      { session_id: "first-load-eligible", title: "The refreshed eligible agent" },
    ]);
    mode = "hold";
    await ready.press();
    await expect.poll(() => count).toBe(failedCount + 2);
    await ready.drawn();
    await nextFrames(page);
    expect(count).toBe(failedCount + 2);
    held.resolve();
    await expect(
      refPicker(page).getByRole("option", { name: /The refreshed eligible agent/ })
    ).toBeVisible();
    await expect(
      refPicker(page).getByRole("option", { name: /Eligible only in the whole list/ })
    ).toHaveCount(0);
    await expect(refPicker(page).getByRole("button", { exact: true, name: "Retry" })).toHaveCount(
      0
    );
  } finally {
    held.resolve();
  }
});

for (const id of ["partial-thread", "partial-message", "partial-ask"]) {
  // SLOW(>=2s): reads one real whole thread, closes it and opens the same held record again.
  test(`${id}: a record held whole opens with its words and no read @phone`, async ({ page }) => {
    test.setTimeout(180_000);
    const act = FIRST_LOAD_ACTS.find((act) => act.id === id);
    if (act === undefined) throw new Error(`No implemented act for ${id}`);
    const start = await act.prepare(page);
    const traffic = watchApiRequests(page);
    await gotoIssue(page, start.path);
    const ready = await start.ready();
    await expectLoadSettled(traffic);
    await ready.press();
    await ready.drawn();
    await expectLoadSettled(traffic);
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-thread-record]")).toHaveCount(0);
    traffic.reset();
    await ready.press();
    await ready.drawn();
    await expectLoadSettled(traffic);
    expect(traffic.requests.filter(({ method }) => method === "GET")).toEqual([]);
  });
}
