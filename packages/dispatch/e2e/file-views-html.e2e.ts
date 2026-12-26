/** @stack real: a synthetic HTML upload, the sandboxed view and fullscreen */
import { execFile } from "node:child_process";
import { promisify } from "node:util";

import { baseUrl, createIssue, createProject, e2eAgentToken } from "./api";
import { filePage, fixtureText, uploadFixture } from "./file-kinds";
import { startRecordingServer } from "./recording-server";
import { expect, test } from "./test";
import { withAlice } from "./users";

const runFile = promisify(execFile);

// Each engine has its own sandbox and fullscreen behavior.
// SLOW(>=2s): starts a browser and enters and leaves fullscreen.
test("an HTML file runs its script without reading its parent and can enter fullscreen @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic HTML viewer" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      document.addEventListener("DOMContentLoaded", () => {
        const marker = document.createElement("div");
        marker.id = "synthetic-parent-canary";
        marker.textContent = "synthetic marker";
        document.body.append(marker);
      });
    });
    await page.goto(filePage(issue.key, file.slug));
    const frame = page.frameLocator('iframe[title="dashboard.html"]');
    await expect(frame.locator("#ready")).toHaveText("Dashboard ready");
    await expect(frame.locator("#parent-access")).toHaveText("blocked");
    await frame.getByRole("button", { name: "Tab two" }).click();
    await expect(frame.locator("#ready")).toHaveText("Tab two shown");
    await page.getByRole("button", { name: "Full screen" }).click();
    await expect.poll(() => page.evaluate(() => document.fullscreenElement !== null)).toBe(true);
    await expect
      .poll(() =>
        page.locator('iframe[title="dashboard.html"]').evaluate((element) => {
          return element.getBoundingClientRect().height / window.innerHeight;
        })
      )
      .toBeGreaterThan(0.9);
    await page.keyboard.press("Escape");
    await expect.poll(() => page.evaluate(() => document.fullscreenElement === null)).toBe(true);

    // Control: the same harmless fixture can see a synthetic marker when the sandbox grants
    // same-origin access. It cannot make this assertion pass by failing to run its script.
    await page.evaluate((html) => {
      const control = document.createElement("iframe");
      control.title = "sandbox control";
      control.sandbox.add("allow-scripts", "allow-same-origin");
      control.srcdoc = html;
      document.body.append(control);
    }, fixtureText("dashboard.html"));
    const control = page.frameLocator('iframe[title="sandbox control"]');
    await expect(control.locator("#ready")).toHaveText("Dashboard ready");
    await expect(control.locator("#parent-access")).toHaveText("synthetic marker");
  });
});

// Each engine handles a failed frame navigation independently.
// SLOW(>=2s): opens the file twice and waits for the failed navigation.
test("a file page ends loading when its frame address fails, then opens on retry @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "HTML viewer error" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    const route = `**/api/v2/artifacts/${file.id}/versions/1/page`;
    await page.route(route, (request) =>
      request.fulfill({
        body: "Synthetic page read failed",
        contentType: "text/plain",
        headers: { "content-security-policy": "sandbox allow-scripts; frame-ancestors 'self'" },
        status: 503,
      })
    );
    const response = page.waitForResponse((answer) =>
      answer.url().endsWith(`/artifacts/${file.id}/versions/1/page`)
    );
    await page.goto(filePage(issue.key, file.slug));
    expect((await response).status()).toBe(503);
    const frame = page.frameLocator('iframe[title="dashboard.html"]');
    await expect(frame.locator("body")).toHaveText("Synthetic page read failed");
    await expect(page.getByText("Loading dashboard.html…")).toHaveCount(0);

    // Control: the same file and address open when the response is not replaced.
    await page.unroute(route);
    await page.reload();
    await expect(frame.locator("#ready")).toHaveText("Dashboard ready");
  });
});

// Each engine handles top-level download navigation separately.
// SLOW(>=2s): opens the file page, then navigates to its byte address.
test("a page address opened outside a frame downloads the file @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "HTML download" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    await expect(page.frameLocator('iframe[title="dashboard.html"]').locator("#ready")).toHaveText(
      "Dashboard ready"
    );
    const address = `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`;
    const ordinaryDownload = page.waitForEvent("download");
    await page.getByRole("link", { name: "Download version 1" }).click();
    expect((await ordinaryDownload).suggestedFilename()).toBe("dashboard.html");

    const observations: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === address) {
        observations.push(`request destination=${request.headers()["sec-fetch-dest"] ?? "absent"}`);
      }
    });
    page.on("response", (response) => {
      if (new URL(response.url()).pathname === address) {
        observations.push(
          `response status=${response.status()} disposition=${response.headers()["content-disposition"] ?? "absent"}`
        );
      }
    });
    page.on("requestfailed", (request) => {
      if (new URL(request.url()).pathname === address) {
        observations.push(`request failed: ${request.failure()?.errorText ?? "unknown"}`);
      }
    });
    await page.evaluate((href) => {
      const link = document.createElement("a");
      link.textContent = "Open file page address";
      link.href = href;
      document.body.append(link);
    }, address);
    const link = page.getByRole("link", { name: "Open file page address" });
    await expect(link).toHaveAttribute("href", address);
    try {
      const [saved] = await Promise.all([
        page.waitForEvent("download", { timeout: 10_000 }),
        link.click(),
      ]);
      expect(saved.suggestedFilename()).toBe("dashboard.html");
    } catch (error) {
      throw new Error(`page-address download did not complete: ${observations.join("; ")}`, {
        cause: error,
      });
    }
  });
});

// Each engine applies its own cross-origin resource rules in a sandboxed frame.
// SLOW(>=2s): starts a server and waits for its two requests.
test("a sandboxed HTML file can load and send synthetic data to another site @firefox @webkit", async ({
  browser,
}) => {
  const recorder = await startRecordingServer();
  try {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "HTML external resources" });
    const file = await uploadFixture(issue.key, "external.html", { __RECORDER__: recorder.origin });
    await withAlice(browser, async (page) => {
      await page.goto(filePage(issue.key, file.slug));
      await expect(
        page.frameLocator('iframe[title="external.html"]').locator("#library")
      ).toHaveText("Library loaded");
      await expect.poll(() => recorder.paths()).toContain("/lib.js");
      await expect.poll(() => recorder.paths()).toContain("/seen");
    });
  } finally {
    await recorder.stop();
  }
});

// SLOW(>=2s): uploads all fixtures and checks the page route against the running server.
test("the file-view acceptance script checks a frame, a tab and a document", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const { stdout } = await runFile("bash", ["e2e/acceptance/file-views.sh"], {
    env: { ...process.env, DISPATCH_TOKEN: e2eAgentToken, DISPATCH_URL: baseUrl, PROJECT: "CORE" },
    maxBuffer: 1024 * 1024,
  });
  expect(stdout).toContain("PASS: c-page-headers frame answer");
  expect(stdout).toContain("PASS: c-page-headers tab answer");
  expect(stdout).toContain("PASS: c-page-headers document refused");
  const address = /^PAGE dashboard\.html (\S+)$/m.exec(stdout)?.[1];
  if (address === undefined) throw new Error(`no dashboard page in script output: ${stdout}`);
  await page.goto(address);
  await expect(page.frameLocator('iframe[title="dashboard.html"]').locator("#ready")).toHaveText(
    "Dashboard ready"
  );
});
