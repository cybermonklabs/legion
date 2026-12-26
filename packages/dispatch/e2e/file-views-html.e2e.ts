/** @stack real: a synthetic HTML upload, the sandboxed view and fullscreen */
import { execFile } from "node:child_process";
import { readFile } from "node:fs/promises";
import { promisify } from "node:util";

import { baseUrl, createIssue, createProject, e2eAgentToken } from "./api";
import { filePage, fixtureText, uploadFixture } from "./file-kinds";
import { startRecordingServer } from "./recording-server";
import { expect, type Page, test } from "./test";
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
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "HTML download" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    const address = `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`;
    const artifactPath = `/artifacts/${encodeURIComponent(file.id)}/versions/1`;
    const pageLabels = new WeakMap<Page, string>();
    const observations: string[] = [];
    const context = page.context();
    let nextPage = 0;
    const observePage = (target: Page, label: string) => {
      pageLabels.set(target, label);
      target.on("download", (download) => {
        observations.push(
          `download page=${label} path=${new URL(download.url()).pathname} name=${download.suggestedFilename()}`
        );
      });
      target.on("framenavigated", (frame) => {
        if (frame === target.mainFrame()) {
          observations.push(`navigation page=${label} path=${new URL(frame.url()).pathname}`);
        }
      });
      target.on("console", (message) => {
        if (/sandbox|download|content.security.policy/i.test(message.text())) {
          observations.push(`console page=${label} ${message.type()}: ${message.text()}`);
        }
      });
      target.on("pageerror", (error) => observations.push(`pageerror page=${label}: ${error.message}`));
      target.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (path.includes(artifactPath)) {
          observations.push(
            `request page=${label} path=${path} destination=${request.headers()["sec-fetch-dest"] ?? "absent"}`
          );
        }
      });
      target.on("response", (response) => {
        const path = new URL(response.url()).pathname;
        if (path.includes(artifactPath)) {
          const headers = response.headers();
          observations.push(
            `response page=${label} path=${path} status=${response.status()} disposition=${headers["content-disposition"] ?? "absent"} policy=${headers["content-security-policy"] ?? "absent"}`
          );
        }
      });
      target.on("requestfailed", (request) => {
        const path = new URL(request.url()).pathname;
        if (path.includes(artifactPath)) {
          observations.push(`request failed page=${label} path=${path}: ${request.failure()?.errorText ?? "unknown"}`);
        }
      });
    };
    observePage(page, "original");
    context.on("page", (created) => observePage(created, `new-${++nextPage}`));
    const snapshotPages = async () =>
      Promise.all(
        context.pages().map(async (candidate) => {
          const label = pageLabels.get(candidate) ?? "unobserved";
          try {
            const state = await candidate.evaluate(() => ({
              path: location.pathname,
              origin: window.origin,
              syntheticReady: document.querySelector("#ready")?.textContent ?? null,
              syntheticParent: document.querySelector("#synthetic-parent-canary")?.textContent ?? null,
            }));
            return { label, ...state };
          } catch (error) {
            return { label, path: candidate.url(), error: String(error) };
          }
        })
      );

    // Verify the real frame's element and response policies before testing the same address in a tab.
    const framedAnswer = page.waitForResponse((response) => {
      const request = response.request();
      return (
        new URL(response.url()).pathname === address && request.frame() !== page.mainFrame()
      );
    });
    await page.goto(filePage(issue.key, file.slug));
    await expect(page.locator('iframe[title="dashboard.html"]')).toHaveAttribute(
      "sandbox",
      "allow-scripts"
    );
    const framed = await framedAnswer;
    expect(framed.status()).toBe(200);
    expect(framed.headers()["content-disposition"]).toBe("inline");
    const policy = framed.headers()["content-security-policy"] ?? "";
    const directives = policy.split(";").map((part) => part.trim().split(/\s+/));
    expect(directives.filter((part) => part[0] === "sandbox")).toEqual([
      ["sandbox", "allow-scripts"],
    ]);
    expect(directives.filter((part) => part[0] === "frame-ancestors")).toEqual([
      ["frame-ancestors", "'self'"],
    ]);
    await expect(page.frameLocator('iframe[title="dashboard.html"]').locator("#ready")).toHaveText(
      "Dashboard ready"
    );
    await expect(
      page.frameLocator('iframe[title="dashboard.html"]').locator("#parent-access")
    ).toHaveText("blocked");
    expect(
      await page.frameLocator('iframe[title="dashboard.html"]').locator("body").evaluate(() => window.origin)
    ).toBe("null");
    const applicationControl = await page.evaluate(() => {
      const marker = document.createElement("div");
      marker.id = "synthetic-parent-canary";
      marker.textContent = "synthetic parent";
      document.body.append(marker);
      return { origin: window.origin, marker: marker.textContent };
    });
    expect(applicationControl.origin).toBe(new URL(page.url()).origin);
    expect(applicationControl.marker).toBe("synthetic parent");

    // This existing user-facing download is the control for browser download capture and bytes.
    const ordinaryDownload = page.waitForEvent("download");
    await page.getByRole("link", { name: "Download version 1" }).click();
    const ordinary = await ordinaryDownload;
    expect(ordinary.suggestedFilename()).toBe("dashboard.html");
    const ordinaryPath = await ordinary.path();
    if (ordinaryPath === null) throw new Error("ordinary download has no local file");
    expect(await readFile(ordinaryPath, "utf8")).toBe(fixtureText("dashboard.html"));

    // The verification document names page.goto: record that attempt separately from the link click.
    const direct = await context.newPage();
    const [directDownload, directNavigation] = await Promise.allSettled([
      direct.waitForEvent("download", { timeout: 8_000 }),
      direct.goto(new URL(address, baseUrl).href, { timeout: 8_000 }),
    ]);
    if (directDownload.status === "fulfilled") {
      const downloaded = directDownload.value;
      const path = await downloaded.path();
      if (path === null) throw new Error("direct navigation's download has no local file");
      expect(downloaded.suggestedFilename()).toBe("dashboard.html");
      expect(await readFile(path, "utf8")).toBe(fixtureText("dashboard.html"));
      observations.push("direct page.goto: downloaded the synthetic bytes");
    } else {
      observations.push(`direct page.goto download: ${String(directDownload.reason)}`);
    }
    observations.push(
      directNavigation.status === "fulfilled"
        ? `direct page.goto: response=${directNavigation.value?.status() ?? "none"}`
        : `direct page.goto navigation failed: ${String(directNavigation.reason)}`
    );
    const afterNewTab = await snapshotPages();
    observations.push(`after new-tab navigation pages=${JSON.stringify(afterNewTab)}`);
    await page.evaluate((href) => {
      const link = document.createElement("a");
      link.textContent = "Open file page address";
      link.href = href;
      document.body.append(link);
    }, address);
    const link = page.getByRole("link", { name: "Open file page address" });
    await expect(link).toHaveAttribute("href", address);
    const [clickedDownload, clickedAction] = await Promise.allSettled([
      page.waitForEvent("download", { timeout: 10_000 }),
      link.click({ timeout: 10_000, noWaitAfter: true }),
    ]);
    if (clickedDownload.status === "fulfilled") {
      const saved = clickedDownload.value;
      const path = await saved.path();
      if (path === null) throw new Error("page-address download has no local file");
      expect(saved.suggestedFilename()).toBe("dashboard.html");
      expect(await readFile(path, "utf8")).toBe(fixtureText("dashboard.html"));
      observations.push("link click: downloaded the synthetic bytes");
    } else {
      observations.push(`link download: ${String(clickedDownload.reason)}`);
    }
    observations.push(
      clickedAction.status === "fulfilled"
        ? "link click completed"
        : `link click failed: ${String(clickedAction.reason)}`
    );
    const afterClick = await snapshotPages();
    observations.push(`after link click pages=${JSON.stringify(afterClick)}`);

    // Also use page.goto on the already initialized application tab, as the verification names.
    const [sameTabDownload, sameTabNavigation] = await Promise.allSettled([
      page.waitForEvent("download", { timeout: 8_000 }),
      page.goto(new URL(address, baseUrl).href, { timeout: 8_000 }),
    ]);
    if (sameTabDownload.status === "fulfilled") {
      const saved = sameTabDownload.value;
      const path = await saved.path();
      if (path === null) throw new Error("same-tab navigation's download has no local file");
      expect(saved.suggestedFilename()).toBe("dashboard.html");
      expect(await readFile(path, "utf8")).toBe(fixtureText("dashboard.html"));
      observations.push("same-tab page.goto: downloaded the synthetic bytes");
    } else {
      observations.push(`same-tab page.goto download: ${String(sameTabDownload.reason)}`);
    }
    observations.push(
      sameTabNavigation.status === "fulfilled"
        ? `same-tab page.goto: response=${sameTabNavigation.value?.status() ?? "none"}`
        : `same-tab page.goto navigation failed: ${String(sameTabNavigation.reason)}`
    );
    const afterSameTab = await snapshotPages();
    observations.push(`after same-tab navigation pages=${JSON.stringify(afterSameTab)}`);
    console.log(`file-page download comparison: ${observations.join("; ")}`);
    if (
      directDownload.status !== "fulfilled" ||
      clickedDownload.status !== "fulfilled" ||
      clickedAction.status !== "fulfilled" ||
      sameTabDownload.status !== "fulfilled" ||
      [...afterNewTab, ...afterClick, ...afterSameTab].some(
        (state) => "error" in state || state.syntheticReady !== null
      )
    ) {
      throw new Error(`page-address download did not complete: ${observations.join("; ")}`);
    }
  });
});

// Each engine handles a download before the file's frame has been loaded.
// SLOW(>=2s): opens the issue and saves an attachment.
test("a cold tab can follow a page address and save the file @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cold HTML download" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    await page.goto(`/issues/${issue.key}`);
    await expect(page.locator('iframe[title="dashboard.html"]')).toHaveCount(0);
    const address = `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`;
    await page.evaluate((href) => {
      const link = document.createElement("a");
      link.textContent = "Open cold file page address";
      link.href = href;
      document.body.append(link);
    }, address);
    const link = page.getByRole("link", { name: "Open cold file page address" });
    await expect(link).toHaveAttribute("href", address);
    const [saved] = await Promise.all([
      page.waitForEvent("download", { timeout: 10_000 }),
      link.click({ timeout: 10_000, noWaitAfter: true }),
    ]);
    expect(saved.suggestedFilename()).toBe("dashboard.html");
    const path = await saved.path();
    if (path === null) throw new Error("cold page-address download has no local file");
    expect(await readFile(path, "utf8")).toBe(fixtureText("dashboard.html"));
    await expect(page.getByText("Dashboard ready", { exact: true })).toHaveCount(0);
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

// SLOW(>=2s): characterizes two synthetic attachment responses in the real browser.
test("diagnose a top-level attachment with an opaque sandbox @firefox @webkit", async ({
  browser,
}, testInfo) => {
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attachment MIME control" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  const address = `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`;
  type Observation = {
    bytesMatch: boolean;
    downloaded: boolean;
    navigation: string;
    origin: string;
    ready: string | null;
  };

  const probe = async (mode: "cold" | "cold-binary" | "original" | "binary"): Promise<Observation> => {
    const result = Promise.withResolvers<Observation>();
    await withAlice(browser, async (page) => {
      if (mode !== "cold" && mode !== "cold-binary") {
        await page.goto(filePage(issue.key, file.slug));
        await expect(page.locator('iframe[title="dashboard.html"]')).toHaveAttribute(
          "sandbox",
          "allow-scripts"
        );
        await expect(page.frameLocator('iframe[title="dashboard.html"]').locator("#ready")).toHaveText(
          "Dashboard ready"
        );
      }
      let checked = false;
      if (mode === "cold") {
        page.on("response", (answer) => {
          if (new URL(answer.url()).pathname !== address) return;
          const headers = answer.headers();
          expect(answer.status()).toBe(200);
          expect(headers["content-disposition"]).toMatch(/^attachment;/);
          expect(headers["content-type"]).toBe("text/html");
          expect(headers["content-security-policy"]).toBe("sandbox allow-scripts; frame-ancestors 'self'");
          checked = true;
        });
      } else {
        await page.route(`**${address}`, async (route) => {
          const answer = await route.fetch();
          const headers = answer.headers();
          expect(answer.status()).toBe(200);
          expect(headers["content-disposition"]).toMatch(/^attachment;/);
          expect(headers["content-type"]).toBe("text/html");
          expect(headers["content-security-policy"]).toBe("sandbox allow-scripts; frame-ancestors 'self'");
          if (mode === "binary" || mode === "cold-binary") {
            headers["content-type"] = "application/octet-stream";
          }
          checked = true;
          await route.fulfill({ response: answer, headers });
        });
      }
      const [saved, navigation] = await Promise.allSettled([
        page.waitForEvent("download", { timeout: 8_000 }),
        page.goto(new URL(address, baseUrl).href, { timeout: 8_000 }),
      ]);
      expect(checked, "the control must observe the actual page response").toBe(true);
      let bytesMatch = false;
      if (saved.status === "fulfilled") {
        const path = await saved.value.path();
        if (path === null) throw new Error("synthetic attachment has no local file");
        expect(saved.value.suggestedFilename()).toBe("dashboard.html");
        bytesMatch = (await readFile(path, "utf8")) === fixtureText("dashboard.html");
      }
      const state = await page.evaluate(() => ({
        origin: window.origin,
        ready: document.querySelector("#ready")?.textContent ?? null,
      }));
      if (state.ready !== null) expect(state.origin).toBe("null");
      result.resolve({
        bytesMatch,
        downloaded: saved.status === "fulfilled",
        navigation: navigation.status === "fulfilled"
          ? `response ${navigation.value?.status() ?? "none"}`
          : String(navigation.reason),
        origin: state.origin,
        ready: state.ready,
      });
    });
    return result.promise;
  };

  const cold = testInfo.project.name === "webkit" ? await probe("cold") : null;
  const coldBinary = testInfo.project.name === "webkit" ? await probe("cold-binary") : null;
  const original = await probe("original");
  const binary = await probe("binary");
  console.log(`synthetic attachment MIME control: ${JSON.stringify({ cold, coldBinary, original, binary })}`);
  if (testInfo.project.name === "webkit") {
    if (cold === null) throw new Error("the WebKit cold-context control did not run");
    expect(cold.downloaded, "the cold-context control must reproduce the WebKit failure").toBe(false);
    expect(cold.ready, "the cold-context control must render the synthetic page").toBe("Dashboard ready");
    expect(cold.origin, "the cold-context page must stay opaque").toBe("null");
    if (coldBinary === null) throw new Error("the WebKit cold binary control did not run");
    if (coldBinary.downloaded) expect(coldBinary.bytesMatch).toBe(true);
    expect(original.downloaded, "the unmodified control must reproduce the WebKit failure").toBe(false);
    expect(original.ready, "the unmodified control must render the synthetic page").toBe("Dashboard ready");
    expect(original.origin, "the rendered page must stay opaque").toBe("null");
  }
  expect(binary.downloaded).toBe(true);
  expect(binary.bytesMatch).toBe(true);
});

// SLOW(>=2s): uploads all fixtures and checks the page route against the running server.
test("the file-view acceptance script checks a frame, a tab and a document", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const { stdout } = await runFile("bash", ["e2e/acceptance/file-views.sh"], {
    env: {
      ...process.env,
      DISPATCH_TOKEN: e2eAgentToken,
      DISPATCH_URL: baseUrl,
      KEEP: "0",
      PROJECT: "CORE",
      RECORDER: "http://127.0.0.2:9",
    },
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
