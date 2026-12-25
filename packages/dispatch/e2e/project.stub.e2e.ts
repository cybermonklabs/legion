/** @stack stub Project search, status groups, and document references over recorded reads. */
import { expect } from "@playwright/test";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  patchIssue,
} from "./api";
import { chooseDisplay, pickFilterOption } from "./filters";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";
import { assertPageFits } from "./unclipped";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "an issue's Artifacts tab lists its reference closure and a document page lists its referrers",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "an issue's Artifacts tab lists its reference closure and a document page lists its referrers",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "an issue's Artifacts tab lists its reference closure and a document page lists its referrers",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "an issue's Artifacts tab lists its reference closure and a document page lists its referrers",
    request: "GET /api/v2/me/inbox?shape=counts",
  }
);

const session = { actor: { id: "e2e-project", kind: "session" as const }, as: "agent" as const };

const filterTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Core work" });
  return { project: "CORE", query: "x".repeat(1_000) };
});

filterTest.use({ abortsUnanswered });

const referencesTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reference source" });
  const related = await createIssue({ project: "CORE", title: "Referenced artifact" });
  await createIssueArtifact(issue.key, {
    content: "See dispatch://CORE/artifact/design-notes",
    name: "Source doc",
  });
  await createIssueArtifact(related.key, { content: "diagram", name: "Diagram" });
  await createProjectDocument("CORE", {
    content: `See dispatch://${related.key}/artifact/diagram`,
    name: "Design notes",
  });
  await createComment(issue.key, { body: "See dispatch://CORE/artifact/design-notes" }, session);
  return { issue: issue.key };
});

const bandsTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ project: "CORE", title: "Still open" });
  await patchIssue(open.key, { status: "in_progress" });
  const shipped = await createIssue({ project: "CORE", title: "Already shipped" });
  await patchIssue(shipped.key, { status: "done" });
  return { project: "CORE", shipped: shipped.key };
});

// If this test fails because it is brittle, delete it.
filterTest(
  "a 1,000-character table search stays inside the page @phone",
  async ({ page, scene }, testInfo) => {
    if (testInfo.project.name === "stub") {
      await page.setViewportSize({ height: 800, width: 1280 });
    }
    await page.goto(`/projects/${scene.project}/issues?q=${scene.query}`);
    const search = page.getByRole("searchbox", { name: "Search issues" });
    await expect(search).toHaveValue(scene.query);
    await expect(page.getByText("No issues match these filters.")).toBeVisible();
    await assertPageFits(page);
    await expect(search).toBeVisible();
    const box = await search.boundingBox();
    const viewport = page.viewportSize();
    if (!box || !viewport) throw new Error("The search box or viewport could not be measured");
    expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
  }
);

// If this test fails because it is brittle, delete it.
filterTest(
  "clearing the table search keeps the next keystroke in the search box",
  async ({ page, scene }) => {
    await page.goto(`/projects/${scene.project}/issues`);
    const search = page.getByRole("searchbox", { name: "Search issues" });
    await search.click();
    await page.keyboard.type("core");
    await expect(page).toHaveURL(/[?&]q=core(?:&|$)/);
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.press("Backspace");
    await expect(page).not.toHaveURL(/[?&]q=/);
    await expect(search).toHaveValue("");
    await expect(search).toBeFocused();
    await page.keyboard.type("w");
    await expect(search).toHaveValue("w");
    await expect(page).toHaveURL(/[?&]q=w(?:&|$)/);
  }
);

// If this test fails because it is brittle, delete it.
referencesTest(
  "an issue's Artifacts tab lists its reference closure and a document page lists its referrers",
  async ({ page, scene }) => {
    await page.goto(`/issues/${scene.issue}/artifacts`);
    await page.getByText("References (1)", { exact: true }).click();
    const references = page.getByRole("region", { name: "References" });
    await expect(references.getByRole("listitem")).toHaveCount(1);
    await expect(references.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
    await expect(references).toContainText("CORE · artifact · via artifact");
    await expect(references).not.toContainText("depth");
    await expect(page.getByText("more references beyond 8 hops")).toHaveCount(0);
    const tabs = page.getByRole("main").getByRole("tab");
    await expect(tabs).toHaveCount(11);
    for (const [index, name] of [
      "Dashboard",
      "Spec",
      "Verification",
      "Plan",
      "Steps",
      "Conversation",
      "Children",
      "Artifacts 2",
      "Activity",
      "Decisions",
      "Collaborators",
    ].entries()) {
      await expect(tabs.nth(index)).toHaveAccessibleName(name);
    }
    await expect(page.getByRole("button", { name: /make primary/i })).toHaveCount(0);
    await page.getByRole("link", { name: "Design notes" }).click();
    await expect(page).toHaveURL("/projects/CORE/documents/design-notes");
    await expect(page.getByRole("region", { name: "Referenced by" })).toContainText(
      `Comment · ${scene.issue}`
    );
    await expect(page.getByRole("link", { name: `Artifact · ${scene.issue}` })).toHaveAttribute(
      "href",
      new RegExp(`^/issues/${scene.issue}/artifacts/source-doc#b-`)
    );
  }
);

// If this test fails because it is brittle, delete it.
bandsTest(
  "status groups stay expandable and the project key sits beside its name",
  async ({ page, scene }) => {
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/projects/${scene.project}/issues`);

    const shippedLink = page.getByRole("link", {
      name: `${scene.shipped} Already shipped`,
      exact: true,
    });
    await expect(shippedLink).toHaveCount(0);
    await pickFilterOption(page, "Status", "Done");
    await expect(shippedLink).toBeVisible();
    await chooseDisplay(page, "Group by", "status");
    await page.keyboard.press("Escape");
    const done = page.getByRole("button", { name: /Done.*1 issue/ });
    await done.click();
    await expect(shippedLink).toHaveCount(0);
    await done.click();
    await expect(shippedLink).toBeVisible();
    await expect(page.getByRole("link", { exact: true, name: "CORE" })).toBeVisible();
  }
);
