/**
 * @stack real each row lets the later reads of a page get no answer, and reads what the page still
 * draws, where the focus is and what Approve does until a read answers again
 */
import {
  createIssue,
  createNamedVersion,
  createProject,
  createProjectDocument,
  getArtifact,
  requestApproval,
} from "./api";
import { listOf } from "./filters";
import { expectFocus } from "./held-press";
import { withIssuePage } from "./issue-page-option";
import { pagePicker, revealPagePicker } from "./pick-writes";
import { READING_PANE_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

const session = {
  actor: { id: "e2e-session", kind: "session", origin: { session_title: "architect" } },
  as: "agent",
} as const;
const MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

async function outageOn(page: Page, reads: (pathname: string) => boolean) {
  let out = false;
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
    begin: () => {
      out = true;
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
  await page.keyboard.type("P1");
  await expect(listOf(picker).getByRole("option", { exact: true, name: "P1" })).toBeVisible();
  reads.begin();
  await page.keyboard.press("Enter");

  const line = lineOf(page, "this issue");
  await expect(line).toBeVisible();
  await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1, name: "Hang the lanterns" })).toBeVisible();
  await expectFocus(picker, { message: "the focus stays on the Priority picked", timeout: 1000 });
  await approveRefusedThenTaken(page, issue.primary_artifact_id, line, reads.end);
});

for (const width of [READING_PANE_WIDTH, 390]) {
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
    reads.begin();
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
