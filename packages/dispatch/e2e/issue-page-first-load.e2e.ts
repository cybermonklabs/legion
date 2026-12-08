/** @stack real proves each moved read against the routed app and real server, and measures
 * trusted acts on the browser's one performance clock. Missing paint evidence fails. */

import { type Browser, devices, type Page } from "@playwright/test";
import { setLiveSessions } from "./agents";
import { getIssue, listComments } from "./api";
import { FIRST_LOAD_ACTS, runFirstLoadAct } from "./first-load-acts";
import { expectCanonicalView, seedFirstLoad, VIEWS, viewPath } from "./first-load-fixture";
import { nextFrames } from "./frames";
import { seedReviewList, seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { blockNode, nodeRow } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { reviewFlag } from "./issue-page-q";
import { openRail } from "./rail";
import { refPicker } from "./ref-picker";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const TIMING_VARIANTS = [
  {
    title: "Desktop Chrome 1440x900 CPU2",
    device: "Desktop Chrome",
    viewport: { width: 1440, height: 900 },
    rate: 2,
  },
  {
    title: "iPhone13 390x844 CPU4",
    device: "iPhone 13",
    viewport: { width: 390, height: 844 },
    rate: 4,
  },
] as const;

async function withVariant(
  browser: Browser,
  variant: (typeof TIMING_VARIANTS)[number],
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", {
    ...devices[variant.device],
    viewport: variant.viewport,
  });
  try {
    await body(await context.newPage());
  } finally {
    await context.close();
  }
}

/** Every moved read, not just the seven initial view shapes. An entry says where its old read
 * is absent and which real act or replacement supplies its content. Expected requests never
 * come from VIEW_READS, production query builders, or answers captured from a browser. */
export const MOVED_READS = [
  {
    id: "K1-results",
    read: "whole results",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/results`,
    acts: ["earlier-results", "conversation-results", "plan-to-verification"],
    replacement: undefined,
  },
  {
    id: "K1-check-words",
    read: "check words in counts-sized results",
    views: ["dashboard", "spec", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/results?results=standing`,
    acts: ["plan-to-verification"],
    replacement: undefined,
  },
  {
    id: "K2",
    read: "whole issue and artifact version histories",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}`,
    acts: ["details-spec", "details-plan"],
    replacement:
      "Files draws the brief answer's version count in the opening commit, with no whole issue read",
  },
  {
    id: "K3-comments",
    read: "whole comments outside Conversation",
    views: ["dashboard", "spec", "verification", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments`,
    acts: ["spec-to-conversation", "details-spec", "details-plan"],
    replacement: undefined,
  },
  {
    id: "K3-changes",
    read: "whole comments for the Changes count",
    views: ["dashboard", "spec", "verification", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments`,
    acts: [] as readonly string[],
    replacement:
      "Changes count uses submitted decisions-document comments without a whole comments read",
  },
  {
    id: "K3-messages",
    read: "whole messages, including Conversation",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/messages`,
    acts: ["details-spec", "details-plan"],
    replacement: "Conversation draws its person-participating thread from messages?outline=true",
  },
  {
    id: "K4",
    read: "whole agents list",
    views: VIEWS,
    old: () => "/api/v1/agents",
    acts: ["mention-picker", "new-thread"],
    replacement: undefined,
  },
  {
    id: "K5",
    read: "names of folded or unshown rows",
    views: VIEWS,
    old: undefined,
    acts: [
      "conversation-results",
      "tree-unfold-names",
      "tile",
      "next-twenty",
      "next-five",
      "plan-to-spec",
      "plan-to-verification",
      "plan-to-decisions",
      "plan-to-conversation",
    ],
    replacement: undefined,
  },
  {
    id: "K6",
    read: "own-issue summary for a cited document's name",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/summary`,
    acts: [] as readonly string[],
    replacement:
      "Conversation draws the cited document's own name from the issue read without a summary request",
  },
  {
    id: "K7a-head",
    read: "whole one-event head",
    views: ["conversation"] as const,
    old: (key: string) => `/api/v1/issues/${key}/events?limit=1&order=desc`,
    acts: [] as readonly string[],
    replacement: "Conversation keeps the read mark with events?limit=1&order=desc&fields=marks",
  },
  {
    id: "K7a-page",
    read: "whole 200-event Threads page",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/events?limit=200&order=desc`,
    acts: [] as readonly string[],
    replacement: "Threads keeps its seeded thread rows and activity marks from fields=marks",
  },
  {
    id: "K7b-comments",
    read: "whole comment thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/comments?limit=20&person=in&order=activity`,
    acts: ["partial-thread"],
    replacement: undefined,
  },
  {
    id: "K7b-messages",
    read: "whole message thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/messages?limit=20&person=in&order=activity`,
    acts: ["partial-message"],
    replacement: undefined,
  },
  {
    id: "K7b-asks",
    read: "whole ask thread pages",
    views: ["threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/asks?limit=20&thread=1&order=activity`,
    acts: ["partial-ask"],
    replacement: undefined,
  },
  {
    id: "K8-asks",
    read: "whole asks on count-only views",
    views: ["dashboard", "verification", "plan", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/asks?state=all`,
    acts: ["details-plan", "plan-to-spec", "plan-to-decisions", "plan-to-conversation"],
    replacement:
      "a cold link to a closed question on Verification draws its words with the focus on it",
  },
  {
    id: "K8-coverage",
    read: "whole coverage on count-only views",
    views: ["dashboard", "plan", "decisions", "threads"] as const,
    old: (key: string) => `/api/v1/issues/${key}/coverage`,
    acts: ["plan-to-spec", "plan-to-verification", "plan-to-conversation"],
    replacement: undefined,
  },
  {
    id: "K9-decisions",
    read: "legacy decisions members and duplicate unlinked ask words",
    views: VIEWS,
    old: (key: string) => `/api/v1/issues/${key}/decisions`,
    acts: [] as readonly string[],
    replacement: "The asks read supplies each question and answer; linked entries remain whole",
  },
] as const;

for (const moved of MOVED_READS) {
  // SLOW(>=2s): one real whole-issue fixture and a cold settled load of every listed view.
  test(`${moved.id}: ${moved.read} is absent from the first load of ${moved.views.join(", ")}`, async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await page.setViewportSize({ width: 1440, height: 900 });
    const seed = await seedWholeIssue();
    const plan =
      moved.old === undefined
        ? (await getIssue(seed.key)).artifacts?.find(({ id }) => id === seed.planArtifactId)
        : undefined;
    for (const view of moved.views) {
      const traffic = watchApiRequests(page);
      await gotoIssue(page, viewPath(seed.key, view));
      await expectCanonicalView(page, seed, view);
      await expectLoadSettled(traffic);
      const paths = traffic.requests
        .filter(({ method }) => method === "GET")
        .map(({ path }) => path);
      if (moved.old !== undefined) expect(paths).not.toContain(moved.old(seed.key));
      else {
        if (plan === undefined) throw new Error("The issue holds no Plan artifact");
        // Literal folded/unshown node for each view. Plan legitimately names its tasks, but no
        // check. The other views must not batch task t7 solely because it exists in the issue.
        const forbidden =
          view === "plan"
            ? `dispatch://${seed.key}/artifact/verification-md#b-c6`
            : `dispatch://${seed.key}/artifact/${plan.slug}#b-t7`;
        const refs = paths
          .filter((path) => path.startsWith("/api/v1/reference-targets?"))
          .flatMap((path) => new URL(path, "http://test.invalid").searchParams.getAll("ref"));
        expect(refs).not.toContain(forbidden);
      }
    }
  });
}

for (const variant of TIMING_VARIANTS) {
  for (const act of FIRST_LOAD_ACTS) {
    for (const pending of [false, true]) {
      // SLOW(>=2s): cold real stack, an explicit Chromium device context, and named timing evidence.
      test(`${variant.title}: ${act.title}: ${pending ? "timed while initial reads remain outstanding" : "timed after load settling"}`, async ({
        browser,
      }, info) => {
        test.setTimeout(180_000);
        await withVariant(browser, variant, (page) =>
          runFirstLoadAct(page, act, info, true, pending, variant)
        );
      });
    }
  }
}

// SLOW(>=2s): a real brief issue read, then Details' opening and its Files row.
test("K2: Files draws the brief answer's version count in the opening commit, with no whole issue read", async ({
  page,
}, info) => {
  const act = FIRST_LOAD_ACTS.find(({ id }) => id === "details-spec");
  if (act === undefined) throw new Error("No Details act implements the version-count replacement");
  await runFirstLoadAct(page, act, info, false);
});

// SLOW(>=2s): submits a real Change, then cold-loads the narrowed count from the server.
test("K3: Changes count uses submitted decisions-document comments without a whole comments read", async ({
  page,
}) => {
  const seed = await seedReviewList();
  await page.setViewportSize({ width: 1440, height: 900 });
  await gotoIssue(page, viewPath(seed.key, "decisions"));
  const row = nodeRow(page, blockNode(seed.specSlug, seed.tiedNewer)).first();
  await expect(reviewFlag(page)).toHaveText("2");
  await row.locator('[data-row-action="change"]').click();
  await row.getByLabel("Your change").fill("The first-load fixture requests a real change.");
  await row.getByRole("button", { exact: true, name: "Send change" }).click();
  await expect(reviewFlag(page)).toHaveText("1");
  const change = (await listComments(seed.key)).find(
    (comment) => comment.body === "The first-load fixture requests a real change."
  );
  expect(change).toBeDefined();
  const artifact = (await getIssue(seed.key)).artifacts?.find(({ slug }) => slug === seed.specSlug);
  expect(artifact).toBeDefined();
  const traffic = watchApiRequests(page);
  await gotoIssue(page, viewPath(seed.key, "spec"));
  await expect(page.getByRole("tree", { exact: true, name: "Issue tree" })).toBeVisible();
  await expect(reviewFlag(page)).toHaveText("1");
  await expectLoadSettled(traffic);
  const paths = traffic.requests.map(({ path }) => path);
  expect(paths).toContain(`/api/v1/issues/${seed.key}/comments?artifact=${artifact?.id}`);
  expect(paths).not.toContain(`/api/v1/issues/${seed.key}/comments`);
});

// SLOW(>=2s): a real person-participating message thread, loaded through the outline option.
test("K3: Conversation draws its person-participating thread from messages?outline=true", async ({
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
test("K6: Conversation draws the cited document's own name from the issue read without a summary request", async ({
  page,
}) => {
  const seed = await seedWholeIssue();
  const spec = (await getIssue(seed.key)).artifacts?.find(({ id }) => id === seed.specArtifactId);
  if (spec === undefined) throw new Error("The issue holds no Spec artifact");
  const traffic = watchApiRequests(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await gotoIssue(page, viewPath(seed.key, "conversation"));
  const row = nodeRow(page, blockNode(spec.slug, seed.documents.citingBlock)).first();
  await expect(row).toBeVisible();
  await row.locator("[data-node-bullet]").click();
  await expect(page.locator("[data-issue-page]")).toContainText("notes.md");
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
  test(`K7a: ${view === "conversation" ? "Conversation keeps the read mark with events?limit=1&order=desc&fields=marks" : "Threads keeps its seeded thread rows and activity marks from fields=marks"}`, async ({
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

for (const variant of TIMING_VARIANTS) {
  // SLOW(>=2s): a cold addressed question is read through its own real route.
  test(`${variant.title}: a cold link to a closed question on Verification draws its words with the focus on it`, async ({
    browser,
  }) => {
    await withVariant(browser, variant, async (page) => {
      const seed = await seedWholeIssue();
      await page.setViewportSize(variant.viewport);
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
  });

  // SLOW(>=2s): a real addressed task cold-loads Plan and its narrowed results.
  test(`${variant.title}: a link to a Plan task reads no whole results`, async ({ browser }) => {
    await withVariant(browser, variant, async (page) => {
      const seed = await seedWholeIssue();
      const plan = (await getIssue(seed.key)).artifacts?.find(
        ({ id }) => id === seed.planArtifactId
      );
      if (plan === undefined) throw new Error("The issue holds no Plan artifact");
      await page.setViewportSize(variant.viewport);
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
  });
}

// SLOW(>=2s): keeps one SPA/query cache while visiting Settings and returning through the project.
test("after new-page narrowed answers, today's page sends its defaults and draws its unchanged rows", async ({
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
  await openRail(page);
  await page.locator('a[href="/projects/LAY"]').first().click();
  traffic.reset();
  await page.locator(`a[data-issue-link][href="/issues/${seed.key}"]`).first().click();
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
    `/api/v1/issues/${seed.key}/results`,
    `/api/v1/issues/${seed.key}/coverage`,
    `/api/v1/issues/${seed.key}/asks?state=all`,
    `/api/v1/issues/${seed.key}/comments`,
    `/api/v1/issues/${seed.key}/messages`,
    "/api/v1/agents",
  ])
    expect(paths).toContain(path);
  await expect(page.locator("body")).toContainText(
    "Requirement 2 of the redesign stands on a row of its own."
  );
  await page.getByRole("tab", { name: "Verification", exact: true }).click();
  await expect(page.locator("body")).toContainText(
    "The newest result remains drawn before earlier results open."
  );
});

// SLOW(>=2s): holds real answers, drops them to exercise failure, then retries the real route.
test("a deferred read keeps one busy request, focuses Retry after failure, retries, and reopens from the cache", async ({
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
test("the shared picker says unreachable with no Retry, refreshes each opening once, and keeps held rows visible", async ({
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
  test(`${id}: a record held whole opens with its words and no read`, async ({ page }) => {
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
