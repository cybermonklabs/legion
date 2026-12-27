/** @stack real: synthetic PDF pages render with a selectable text layer. */
import { readFile } from "node:fs/promises";
import type { ArtifactUploadResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dashboardOrigin, uploadAgentFile } from "./api";
import { filePage, uploadFixture } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { withAlice } from "./users";

// Each engine has its own canvas and text-selection behavior.
// SLOW(>=2s): draws two PDF pages and selects text.
test("a PDF draws both pages and allows text selection @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic PDF" });
  const file = await uploadFixture(issue.key, "report.pdf");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "report.pdf version 1" });
    const box = view.locator("[data-pdf-pages]");
    const pages = box.locator("[data-pdf-page]");
    await expect(pages).toHaveCount(2);
    await expect(box).toHaveAttribute("data-file-view-drawn", "");
    const outer = await box.boundingBox();
    const first = await pages.nth(0).boundingBox();
    const second = await pages.nth(1).boundingBox();
    if (outer === null || first === null || second === null)
      throw new Error("PDF page geometry is unavailable");
    expect(Math.abs(first.width - outer.width)).toBeLessThanOrEqual(2);
    expect(Math.abs(second.width - outer.width)).toBeLessThanOrEqual(2);
    expect(second.y).toBeGreaterThanOrEqual(first.y + first.height);
    const firstText = pages
      .nth(0)
      .locator(".textLayer")
      .getByText("first page marker", { exact: true });
    const secondText = pages
      .nth(1)
      .locator(".textLayer")
      .getByText("second page marker", { exact: true });
    await expect(firstText).toBeVisible();
    await expect(secondText).toBeVisible();
    await firstText.click({ clickCount: 3 });
    await expect
      .poll(() => page.evaluate(() => window.getSelection()?.toString() ?? ""))
      .toContain("first page marker");
  });
});

// Each engine detects an unreadable PDF independently.
// SLOW(>=2s): opens and rejects the truncated synthetic PDF.
test("a truncated PDF shows the read error without a page @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Truncated synthetic PDF" });
  const file = await uploadFixture(issue.key, "truncated.pdf");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "truncated.pdf version 1" });
    await expect(
      view.getByText("Dispatch could not read this PDF.", { exact: true })
    ).toBeVisible();
    await expect(view.locator("[data-pdf-page]")).toHaveCount(0);
  });
});

// A reader that cannot start must say so instead of waiting without end.
// SLOW(>=2s): blocks the reader's own script and opens a sound PDF.
test("a PDF whose reader cannot start shows the read error @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "PDF reader start" });
  const file = await uploadFixture(issue.key, "report.pdf");
  await withAlice(browser, async (page) => {
    await page.route(/pdf[.-]?worker|pdf-reader/u, (route) => route.abort());
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "report.pdf version 1" });
    await expect(
      view.getByText("Dispatch could not read this PDF.", { exact: true })
    ).toBeVisible();
    await expect(view.locator("[data-pdf-page]")).toHaveCount(0);
  });
});

// Each engine loads PDF versions on all three file-page surfaces.
// SLOW(>=2s): uploads and opens the file on issue, project and agent pages.
test("PDF pages follow the surface and selected version @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "PDF surfaces" });
  const file = await uploadFixture(issue.key, "report.pdf");
  await uploadFixture(issue.key, "truncated.pdf", {}, "report.pdf");
  const session = sessionIds.planner;
  await setLiveSessions([{ session_id: session, title: "Planner" }]);
  const bytes = await readFile(new URL("./fixtures/file-kinds/report.pdf", import.meta.url));
  const agent = await uploadAgentFile(session, {
    name: "report.pdf",
    contentType: "application/pdf",
    bytes: new Uint8Array(bytes),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    await expect(page.getByText("Dispatch could not read this PDF.", { exact: true })).toBeVisible();
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    await expect(page.locator(".textLayer").getByText("first page marker", { exact: true })).toBeVisible();
    const project = await page.request.post("/api/v1/projects/CORE/artifacts", {
      headers: { Origin: dashboardOrigin },
      multipart: {
        name: "report.pdf",
        file: { name: "report.pdf", mimeType: "application/pdf", buffer: bytes },
      },
    });
    expect(project.status()).toBe(201);
    const projectFile = ((await project.json()) as ArtifactUploadResponse).artifact;
    await page.goto(`/projects/CORE/documents/${projectFile.slug}`);
    await expect(page.locator(".textLayer").getByText("first page marker", { exact: true })).toBeVisible();
    await page.goto(`/agents/${session}/artifacts/${agent.artifact.slug}`);
    await expect(page.locator(".textLayer").getByText("first page marker", { exact: true })).toBeVisible();
  });
});
