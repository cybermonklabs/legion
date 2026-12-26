/** @stack real: Markdown uploads use the file viewer and its bounded fallback. */
import { setTimeout as sleep } from "node:timers/promises";

import type { ArtifactUploadResponse } from "../web/src/api/types";

import { setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  dashboardOrigin,
  uploadAgentFile,
  uploadIssueFile,
} from "./api";
import { filePage, fixtureText, uploadFixture } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { withAlice } from "./users";

// SLOW(>=2s): opens the file page and observes the raw-HTML control.
test("a Markdown file formats and keeps raw HTML inert", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown upload" });
  const file = await uploadFixture(issue.key, "notes.md");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    await page.evaluate(() => {
      const scratch = document.createElement("div");
      scratch.id = "markdown-control";
      scratch.append(
        document
          .createRange()
          .createContextualFragment(
            "<script>window.mdProbe = 1</script><img src=x onerror='window.mdProbe = 2'>"
          )
      );
      document.body.append(scratch);
    });
    await expect.poll(() => page.evaluate(() => Reflect.get(window, "mdProbe"))).toBe(2);
    await page.evaluate(() => {
      document.getElementById("markdown-control")?.remove();
      Reflect.deleteProperty(window, "mdProbe");
    });
    const view = page.getByRole("region", { name: "notes.md version 1" });
    await expect(view.getByRole("heading", { name: "Notes fixture" })).toBeVisible();
    await expect(view.getByRole("listitem")).toHaveText(["one", "two"]);
    await expect(view.getByRole("cell", { name: "0.25" })).toBeVisible();
    await expect(view.getByRole("link", { name: "synthetic link" })).toHaveAttribute(
      "href",
      "https://example.invalid/"
    );
    await expect(view.getByText("CORE-123 remains text.", { exact: true })).toBeVisible();
    await expect(view.getByRole("link", { name: "CORE-123" })).toHaveCount(0);
    await expect(
      view.getByText("<script>window.mdProbe = 1</script>", { exact: false })
    ).toBeVisible();
    await expect(
      view.getByText("<img src=x onerror='window.mdProbe = 2'>", { exact: false })
    ).toBeVisible();
    await sleep(1_000);
    expect(await page.evaluate(() => Reflect.get(window, "mdProbe"))).toBeUndefined();
  });
});

// SLOW(>=2s): uploads and renders both sides of the one-MiB boundary.
test("Markdown formatting stops just above one MiB", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown bounds" });
  const make = (size: number) => {
    const prefix = "# Bound marker\n\n";
    return new TextEncoder().encode(prefix + "x".repeat(size - prefix.length));
  };
  const at = await uploadIssueFile(issue.key, {
    name: "at.md",
    contentType: "text/plain",
    bytes: make(1_048_576),
  });
  const over = await uploadIssueFile(issue.key, {
    name: "over.md",
    contentType: "text/plain",
    bytes: make(1_048_577),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, at.artifact.slug));
    const atView = page.getByRole("region", { name: "at.md version 1" });
    await expect(atView.getByRole("heading", { name: "Bound marker" })).toBeVisible();
    await expect(atView.locator("pre")).toHaveCount(0);
    await page.goto(filePage(issue.key, over.artifact.slug));
    const overView = page.getByRole("region", { name: "over.md version 1" });
    await expect(
      overView.getByText(
        "This Markdown file is 1,048,577 bytes. Dispatch formats Markdown files up to 1,048,576 bytes, so it shows the text.",
        { exact: true }
      )
    ).toBeVisible();
    await expect(overView.locator("pre")).toContainText("# Bound marker");
  });
});

// SLOW(>=2s): opens synthetic project and conversation uploads.
test("project and conversation Markdown files are formatted", async ({ browser }) => {
  const session = sessionIds.planner;
  await setLiveSessions([{ session_id: session, title: "Planner" }]);
  await createProject({ key: "CORE", name: "Core" });
  const uploaded = await uploadAgentFile(session, {
    name: "notes.md",
    contentType: "text/plain",
    bytes: new TextEncoder().encode(fixtureText("notes.md")),
  });
  await withAlice(browser, async (page) => {
    await page.goto(`/agents/${session}/artifacts/${uploaded.artifact.slug}`);
    const view = page.getByRole("region", { name: "notes.md version 1" });
    await expect(view.getByRole("heading", { name: "Notes fixture" })).toBeVisible();
    const projectUpload = await page.request.post("/api/v1/projects/CORE/artifacts", {
      headers: { Origin: dashboardOrigin },
      multipart: {
        name: "notes.md",
        file: {
          name: "notes.md",
          mimeType: "text/plain",
          buffer: Buffer.from(fixtureText("notes.md")),
        },
      },
    });
    expect(projectUpload.status()).toBe(201);
    const projectFile = ((await projectUpload.json()) as ArtifactUploadResponse).artifact;
    await page.goto(`/projects/CORE/documents/${projectFile.slug}`);
    await expect(
      page
        .getByRole("region", { name: "notes.md version 1" })
        .getByRole("heading", { name: "Notes fixture" })
    ).toBeVisible();
  });
});
