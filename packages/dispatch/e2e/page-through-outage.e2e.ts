/**
 * @stack real each row restarts the live connection, lets the later reads of a page, or of the text
 * a comparison shows, get no answer, and reads what the page still draws, where the focus is and
 * what Approve does until a read answers again
 */
import type { WebSocketRoute } from "@playwright/test";

import {
  baseUrl,
  createComment,
  createIssue,
  createNamedVersion,
  createProject,
  createProjectDocument,
  getArtifact,
  latestVersion,
  patchIssue,
  renameArtifact,
  requestApproval,
  userHeaders,
} from "./api";
import { listOf } from "./filters";
import { expectFocus } from "./held-press";
import { inboxPane } from "./inbox-pane";
import { inboxAt, seedOpenPage } from "./inbox-reading-pane";
import { withIssuePage } from "./issue-page-option";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { pagePicker, revealPagePicker } from "./pick-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WINDOW_WIDTH = 1280;

test.use({ viewport: { height: 900, width: WINDOW_WIDTH } });

const session = {
  actor: { id: "e2e-session", kind: "session", origin: { session_title: "architect" } },
  as: "agent",
} as const;
const MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

async function restartOn(page: Page): Promise<() => Promise<void>> {
  const open = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    open.add(route);
    connect(route);
  });
  return async () => {
    const lost = [...open];
    open.clear();
    for (const route of lost) await route.close({ code: 1012 });
  };
}

async function outageOn(page: Page, reads: (pathname: string) => boolean) {
  let out = false;
  const restart = await restartOn(page);
  await page.route(
    ({ pathname }) => reads(pathname),
    (route) =>
      out && route.request().method() === "GET"
        ? route.fulfill({
            json: { code: "UNAVAILABLE", error: "Dispatch is starting" },
            status: 503,
          })
        : route.fallback()
  );
  return {
    begin: async () => {
      out = true;
      await restart();
    },
    end: () => {
      out = false;
    },
  };
}

const lineOf = (page: Page, what: string): Locator =>
  page
    .getByRole("alert")
    .filter({ hasText: `Could not refresh ${what}. Showing what was last loaded.` });

async function pressFreeRetry(line: Locator, around: Locator, endOutage: () => void) {
  const retry = around.getByRole("button", { exact: true, name: "Retry" });
  await expect(retry).toBeEnabled();
  endOutage();
  await retry.click();
  await expect(line).toHaveCount(0);
}

async function approveRefusedThenTaken(
  page: Page,
  artifactId: string,
  line: Locator,
  end: () => void
) {
  const reviews: string[] = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (request.method() !== "GET" && pathname.startsWith(`/api/v1/artifacts/${artifactId}/`)) {
      reviews.push(`${request.method()} ${pathname}`);
    }
  });
  const approve = page.getByRole("button", { exact: true, name: "Approve" });
  await approve.focus();
  await page.keyboard.press("Enter");
  await expect(approve).toHaveAccessibleDescription(MAY_BE_OLD);
  const why = page.getByText(MAY_BE_OLD).first();
  await expect(why).toBeInViewport({ ratio: 1 });
  expect((await why.boundingBox())?.height, "the reason is drawn").toBeGreaterThan(8);
  expect(reviews, "Approve of a document that may be old sends nothing").toEqual([]);
  expect((await getArtifact(artifactId, { login: "alice" })).approval?.state).not.toBe("approved");

  end();
  await line.getByRole("button", { exact: true, name: "Retry" }).focus();
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(0);
  await approve.focus();
  await page.keyboard.press("Enter");
  await expect
    .poll(async () => (await getArtifact(artifactId, { login: "alice" })).approval?.state)
    .toBe("approved");
}

// SLOW(>=2s): wait for the read after a real write to fail with its retries, then for the next one.
test("the issue page stays drawn, with the focus on the Priority picked, while the reads after the pick get no answer, and Approve waits for one that does", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan.",
    title: "Hang the lanterns",
  });
  await requestApproval(issue.primary_artifact_id, {}, session);
  await withIssuePage(page.context(), "alice");
  const own = `/api/v1/issues/${issue.key}`;
  const reads = await outageOn(page, (pathname) => pathname === own);
  await page.goto(`/issues/${issue.key}`);
  const name = `Priority of ${issue.key}`;
  await revealPagePicker(page, name);
  const picker = pagePicker(page, name);
  await picker.focus();
  await page.keyboard.press("Enter");
  await expect(listOf(picker).getByRole("option", { exact: true, name: "P1" })).toBeVisible();
  await reads.begin();
  await page.keyboard.press("1");

  const line = lineOf(page, "this issue");
  await expect(line).toBeVisible();
  await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1, name: "Hang the lanterns" })).toBeVisible();
  await expectFocus(picker, { message: "the focus stays on the Priority picked", timeout: 1000 });
  await approveRefusedThenTaken(page, issue.primary_artifact_id, line, reads.end);
});

// SLOW(>=2s): wait for a read of the tree to fail with its retries, twice, and for the ones after it.
test("the conversation tree stays drawn, under the issue's line, while its later read gets no answer, and gives its place to an error with Retry when Dispatch refuses it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  const posted = await fetch(new URL(`/api/v2/issues/${issue.key}/comments`, baseUrl), {
    body: JSON.stringify({ body: "Hang them by the gate.", under: `dispatch://${issue.key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `a post in the tree: ${await posted.clone().text()}`).toBe(true);
  let answer: 200 | 403 | 503 = 200;
  const restart = await restartOn(page);
  await page.route(
    ({ pathname }) => pathname === `/api/v2/issues/${issue.key}/tree`,
    (route) =>
      answer === 200
        ? route.fallback()
        : route.fulfill({ json: { code: "FAILED", error: "no tree" }, status: answer })
  );
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
  const row = page.locator("[data-tree-row]");
  await expect(row).toHaveText(/Hang them by the gate\./);
  await row.focus();
  answer = 503;
  await restart();
  await page.evaluate(() =>
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
  );

  const line = lineOf(page, "this issue");
  await expect(line).toBeVisible();
  await expect(row).toBeVisible();
  await expectFocus(row, { message: "the focus stays on the row", timeout: 1000 });

  answer = 403;
  await line.getByRole("button", { exact: true, name: "Retry" }).focus();
  await page.keyboard.press("Enter");
  const refused = page.getByRole("alert").filter({ hasText: "The tree could not be read." });
  await expect(refused).toBeVisible();
  await expect(row).toHaveCount(0);
  await expect(line).toHaveCount(0);
  const retry = refused.getByRole("button", { exact: true, name: "Retry" });
  await expectFocus(retry, { message: "the error's Retry takes the focus", timeout: 1000 });

  answer = 200;
  await page.keyboard.press("Enter");
  await expect(row).toBeVisible();
  await expect(refused).toHaveCount(0);
  await expect.poll(() => page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
});

// SLOW(>=2s): wait for a read of the thread to fail with its retries, twice, and for the one after.
test("the replies of a decision's thread stay, under a line with Retry, while their later read gets no answer, and give their place to an error with Retry when Dispatch refuses it", async ({
  browser,
}) => {
  const { answeredAskId, answeredThread, issueKey } = await seedOpenPage();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    let answer: 200 | 403 | 503 = 200;
    const restart = await restartOn(page);
    await page.route(
      ({ pathname }) => pathname === `/api/v1/asks/${answeredAskId}`,
      (route) =>
        answer === 200 || route.request().method() !== "GET"
          ? route.fallback()
          : route.fulfill({ json: { code: "FAILED", error: "no thread" }, status: answer })
    );
    await page.goto(inboxAt(answeredThread));
    const pane = inboxPane(page);
    const reply = pane.getByText("The host closes it, then.");
    const box = pane.getByRole("textbox", { name: "Reply" });
    await expect(reply).toBeVisible();
    await box.focus();
    answer = 503;
    await restart();
    await createComment(issueKey, { ask_id: answeredAskId, body: "And opens it." }, session);

    const line = lineOf(page, "the replies");
    await expect(line).toBeVisible();
    await expect(reply).toBeVisible();
    await expectFocus(box, { message: "the focus stays in the reply box", timeout: 1000 });

    answer = 403;
    await line.getByRole("button", { exact: true, name: "Retry" }).focus();
    await page.keyboard.press("Enter");
    const refused = pane.getByRole("alert").filter({ hasText: "Could not load this thread." });
    await expect(refused).toBeVisible();
    await expect(reply).toHaveCount(0);
    await expect(line).toHaveCount(0);
    await expect(pane.locator(`[data-inbox-dismiss="${answeredThread}"]`)).toBeVisible();
    await expectFocus(pane.getByRole("region", { name: "Question body" }), {
      message: "the focus stays in the pane",
      timeout: 1000,
    });

    await refused.getByRole("button", { exact: true, name: "Retry" }).focus();
    answer = 200;
    await page.keyboard.press("Enter");
    await expect(reply).toBeVisible();
    await expect(refused).toHaveCount(0);
    await expect.poll(() => page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): wait for the reads after a restart to fail with their retries, then for the next one.
test("a project's finished issues and an issue's history stay drawn while the reads after a restart get no answer", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ force: true, project: "CORE", title: "Hang the lanterns" });
  await patchIssue(issue.key, { status: "done" });
  await withIssuePage(page.context(), "alice");
  const reads = await outageOn(
    page,
    (pathname) =>
      pathname === "/api/v2/projects/CORE/plans" ||
      pathname === `/api/v1/issues/${issue.key}/events`
  );
  await page.goto("/projects/CORE/finished");
  const finished = page.getByRole("link", { name: /Hang the lanterns/u });
  await finished.focus();
  await reads.begin();
  const line = lineOf(page, "this project");
  await expect(line).toBeVisible();
  await expect(finished).toBeVisible();
  await expectFocus(finished, { message: "the focus stays on the finished issue", timeout: 1000 });
  await pressFreeRetry(line, line, reads.end);

  await page.goto(`/issues/${issue.key}/activity`);
  const history = page.getByTestId("issue-history");
  const moved = history.locator("[data-history-entry]");
  await expect(moved.first()).toBeVisible();
  const drawn = await moved.count();
  await reads.begin();
  const old = lineOf(page, "the activity");
  await expect(old).toBeVisible();
  await expect(moved).toHaveCount(drawn);
  await pressFreeRetry(old, history, reads.end);
  await expect(moved).toHaveCount(drawn);
});

for (const width of [WINDOW_WIDTH, 390]) {
  // SLOW(>=2s): wait for the read after a live event to fail with its retries, then for the next one.
  test(`at ${width} px a project document stays drawn while its later reads get no answer, and Approve waits for one that does`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    await createProject({ key: "CORE", name: "Core" });
    const { artifact } = await createProjectDocument("CORE", {
      content: "The runbook of the lanterns.",
      name: "lanterns.md",
    });
    await requestApproval(artifact.id, {}, session);
    const reads = await outageOn(
      page,
      (pathname) =>
        pathname === `/api/v1/artifacts/${artifact.id}` ||
        pathname === `/api/v1/projects/CORE/artifacts/${artifact.slug}`
    );
    await page.goto(`/projects/CORE/documents/${artifact.slug}`);
    await expect(page.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await reads.begin();
    await createNamedVersion(artifact.id, "checked", { login: "alice" });

    const line = lineOf(page, "this document");
    await expect(line).toBeVisible();
    await expect(page.getByText("The runbook of the lanterns.").first()).toBeVisible();
    await expect(page.getByText(MAY_BE_OLD).first()).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
      "the reason does not widen the page"
    ).toBeLessThanOrEqual(0);
    await approveRefusedThenTaken(page, artifact.id, line, reads.end);
  });
}

// SLOW(>=2s): wait for the read of the current text to fail with its retries, then for the next one.
test("while a version is compared with the current text and that text's later read gets no answer, Approve sends nothing until a read answers or the comparison is closed", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: "The runbook of the lanterns.",
    name: "lanterns.md",
  });
  await createNamedVersion(artifact.id, "checked", { login: "alice" });
  const version = await latestVersion(artifact.id);
  await requestApproval(artifact.id, {}, session);
  const reads = await outageOn(
    page,
    (pathname) => pathname === `/api/v1/artifacts/${artifact.id}/text`
  );
  await page.goto(`/projects/CORE/documents/${artifact.slug}?version=${version}`);
  const compare = page.getByRole("button", { exact: true, name: "Diff vs current" });
  await compare.click();
  await expect(page.getByTestId("change-view")).toContainText("The runbook of the lanterns.");
  await reads.begin();
  await renameArtifact(artifact.id, { name: "lamps.md" }, session);

  const line = lineOf(page, "this comparison");
  await expect(line).toBeVisible();
  const approve = page.getByRole("button", { exact: true, name: "Approve" });
  await expect(approve).toHaveAccessibleDescription(MAY_BE_OLD);
  await page.getByRole("button", { exact: true, name: "Show version" }).click();
  await expect(line).toHaveCount(0);
  await expect(approve).not.toHaveAttribute("aria-disabled", "true");
  await compare.click();
  await expect(line).toBeVisible();
  await approveRefusedThenTaken(page, artifact.id, line, reads.end);
});
