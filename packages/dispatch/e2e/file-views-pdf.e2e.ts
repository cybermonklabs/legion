/** @stack real: synthetic PDF pages render with a selectable text layer. */
import { readFile } from "node:fs/promises";
import type { ArtifactUploadResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dashboardOrigin, uploadAgentFile } from "./api";
import { filePage, uploadFixture, versionPath } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { withAlice } from "./users";

interface PdfReaderActivity {
  started: number;
  stopped: number[];
  droppedTeardowns: number[];
}

async function watchPdfReaders(page: Page, stallFirstReader = false) {
  await page.addInitScript((stall) => {
    const BrowserWorker = window.Worker;
    const activity: PdfReaderActivity = { started: 0, stopped: [], droppedTeardowns: [] };
    Reflect.set(window, "testPdfReaders", activity);
    window.Worker = class extends BrowserWorker {
      readonly reader: number | undefined;

      constructor(url: string | URL, options?: WorkerOptions) {
        super(url, options);
        if (!String(url).includes("pdf-reader.worker-")) return;
        this.reader = ++activity.started;
        if (!stall || this.reader !== 1) return;

        this.postMessage = new Proxy(this.postMessage, {
          apply(send, worker, args) {
            const message = args[0] as
              | { action?: string; callbackId?: number; data?: unknown }
              | undefined;
            if (
              message?.action === "Terminate" &&
              typeof message.callbackId === "number" &&
              message.data === null
            ) {
              activity.droppedTeardowns.push(1);
              return;
            }
            return Reflect.apply(send, worker, args);
          },
        });
      }

      override terminate(): void {
        super.terminate();
        if (this.reader !== undefined) activity.stopped.push(this.reader);
      }
    };
  }, stallFirstReader);
  return () => page.evaluate(() => Reflect.get(window, "testPdfReaders") as PdfReaderActivity);
}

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
    const canvases = pages.locator("canvas");
    await expect(canvases).toHaveCount(2);
    for (const canvas of await canvases.all()) {
      await expect
        .poll(() =>
          canvas.evaluate((element) => {
            if (!(element instanceof HTMLCanvasElement)) return false;
            const pixels = element
              .getContext("2d")
              ?.getImageData(0, 0, element.width, element.height).data;
            if (pixels === undefined) return false;
            for (let color = 0; color < pixels.length; color += 4) {
              if (pixels[color + 3] !== 0 && (pixels[color] ?? 255) < 128) return true;
            }
            return false;
          })
        )
        .toBe(true);
    }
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
    let blockedReader = false;
    await page.route(/pdf-reader\.worker-/u, (route) => {
      blockedReader = true;
      return route.abort();
    });
    await page.goto(filePage(issue.key, file.slug));
    const view = page.getByRole("region", { name: "report.pdf version 1" });
    await expect(
      view.getByText("Dispatch could not read this PDF.", { exact: true })
    ).toBeVisible();
    await expect(view.locator("[data-pdf-page]")).toHaveCount(0);
    expect(blockedReader).toBe(true);
  });
});

// SLOW(>=2s): draws two PDF versions and waits for an unanswered teardown.
test("a PDF releases an unresponsive reader after switching versions @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "PDF reader teardown" });
  const file = await uploadFixture(issue.key, "report.pdf");
  await uploadFixture(issue.key, "report.pdf", { "first page marker": "newer page marker" });
  await withAlice(browser, async (page) => {
    const readers = await watchPdfReaders(page, true);
    await page.goto(filePage(issue.key, file.slug));
    const latest = page.getByRole("region", { name: "report.pdf version 2" });
    await expect(latest.locator("[data-pdf-pages]")).toHaveAttribute("data-file-view-drawn", "");
    await expect(
      latest.locator(".textLayer").getByText("newer page marker", { exact: true })
    ).toBeVisible();
    expect(await readers()).toEqual({ started: 1, stopped: [], droppedTeardowns: [] });

    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    const selected = page.getByRole("region", { name: "report.pdf version 1" });
    await expect(selected.locator("[data-pdf-pages]")).toHaveAttribute("data-file-view-drawn", "");
    await expect(
      selected.locator(".textLayer").getByText("first page marker", { exact: true })
    ).toBeVisible();
    await expect.poll(async () => (await readers()).droppedTeardowns).toEqual([1]);
    await expect
      .poll(async () => (await readers()).stopped, {
        message: "the retired PDF worker must terminate even without a teardown reply",
        timeout: 5_000,
      })
      .toEqual([1]);
    expect((await readers()).started).toBe(2);
    await expect(selected.locator("[data-pdf-page]")).toHaveCount(2);
  });
});

// SLOW(>=2s): draws a PDF, selects text and waits for an authenticated byte reread.
test("a successful PDF reread keeps the mounted reader @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "PDF reread" });
  const file = await uploadFixture(issue.key, "report.pdf");
  const bytes = await readFile(new URL("./fixtures/file-kinds/report.pdf", import.meta.url));
  await withAlice(browser, async (page) => {
    const path = versionPath(file);
    await page.route((url) => url.pathname === path, (route) => route.continue());
    const readers = await watchPdfReaders(page);
    const traffic = watchApiRequests(page);
    const readVersion = () =>
      page.waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === path
      );
    const initial = readVersion();
    await page.goto(filePage(issue.key, file.slug));
    const firstResponse = await initial;
    expect(firstResponse.status()).toBe(200);
    expect(await firstResponse.body()).toEqual(bytes);

    const view = page.getByRole("region", { name: "report.pdf version 1" });
    const box = view.locator("[data-pdf-pages]");
    const marker = box.locator(".textLayer").getByText("first page marker", { exact: true });
    const canvas = box.locator('[data-pdf-page="1"] canvas');
    await expectQueriesSettled(page, traffic, () =>
      expect(box).toHaveAttribute("data-file-view-drawn", "")
    );
    const originalCanvas = await canvas.evaluateHandle((element) => element);
    await marker.click({ clickCount: 3 });
    const selection = () => page.evaluate(() => window.getSelection()?.toString() ?? "");
    await expect.poll(selection).toContain("first page marker");
    const originalSelection = await selection();
    const originalReaders = { started: 1, stopped: [], droppedTeardowns: [] };
    expect(await readers()).toEqual(originalReaders);

    const refreshed = readVersion();
    await page.evaluate(() => {
      const previous = Date.now.bind(Date);
      Date.now = () => previous() + 31_000;
      window.dispatchEvent(new Event("visibilitychange"));
    });
    const secondResponse = await refreshed;
    expect(secondResponse.status()).toBe(200);
    expect(await secondResponse.body()).toEqual(bytes);
    await expectQueriesSettled(page, traffic, () => expect(marker).toBeVisible());
    expect(await readers()).toEqual(originalReaders);
    expect(
      await canvas.evaluate((element, original) => element === original, originalCanvas)
    ).toBe(true);
    expect(await selection()).toBe(originalSelection);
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
    const readerActivity = await watchPdfReaders(page);
    const readers = async () => {
      const { started, stopped } = await readerActivity();
      return { started, stopped: stopped.length };
    };
    await page.goto(filePage(issue.key, file.slug));
    await expect(page.getByText("Dispatch could not read this PDF.", { exact: true })).toBeVisible();
    await expect.poll(readers).toEqual({ started: 1, stopped: 1 });
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    await expect(page.locator(".textLayer").getByText("first page marker", { exact: true })).toBeVisible();
    await expect.poll(readers).toEqual({ started: 2, stopped: 1 });
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 2(?: — |$)/ }).click();
    await expect(page.getByText("Dispatch could not read this PDF.", { exact: true })).toBeVisible();
    await expect(page.locator("[data-pdf-page]")).toHaveCount(0);
    await expect.poll(readers).toEqual({ started: 3, stopped: 3 });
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
