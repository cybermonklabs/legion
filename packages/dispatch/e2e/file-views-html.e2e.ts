/** @stack real: a synthetic HTML upload, the sandboxed view and fullscreen */
import { execFile } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

import type { ArtifactUploadResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  dashboardOrigin,
  e2eAgentToken,
  uploadAgentFile,
  uploadIssueFile,
} from "./api";
import { filePage, fixtureText, uploadFixture, versionPath } from "./file-kinds";
import { stackValue } from "./harness-ports";
import { databaseAddress } from "./pg-url";
import { sql } from "./psql";
import { startRecordingServer } from "./recording-server";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

const runFile = promisify(execFile);

interface SyntheticCanaries {
  cookieName: string;
  cookieValue: string;
  storageKey: string;
  storageValue: string;
  parentMarkerId: string;
  parentMarkerText: string;
  applicationMarkerText: string;
  formMarkerValue: string;
}

function syntheticCanaries(): SyntheticCanaries {
  return JSON.parse(fixtureText("sandbox-canaries.json"));
}

// Each engine has its own sandbox and fullscreen behavior.
// SLOW(>=2s): starts a browser and enters and leaves fullscreen.
test("an HTML file runs its script without reading its parent and can enter fullscreen @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic HTML viewer" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  const canaries = syntheticCanaries();
  await withAlice(browser, async (page) => {
    await page.addInitScript((values) => {
      document.addEventListener("DOMContentLoaded", () => {
        const marker = document.createElement("div");
        marker.id = values.parentMarkerId;
        marker.textContent = values.parentMarkerText;
        document.body.append(marker);
      });
    }, canaries);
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
    await expect(control.locator("#parent-access")).toHaveText(canaries.parentMarkerText);
  });
});

// Each engine enforces its own frame, popup, download and fullscreen behavior.
// SLOW(>=2s): observes blocked actions for 2 s and the attachment control for 5 s.
test("an HTML dashboard runs its scripts but cannot open a tab or export @firefox @webkit", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const canaries = syntheticCanaries();
  const recorder = await startRecordingServer();
  try {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Dashboard interactions" });
    const file = await uploadFixture(
      issue.key,
      "dashboard-interactions.html",
      { __RECORDER__: recorder.origin },
      "dashboard.html"
    );
    await withAlice(browser, async (page) => {
      const browserErrors: string[] = [];
      page.on("pageerror", (error) => browserErrors.push(`pageerror: ${error.message}`));
      page.on("console", (message) => {
        if (message.type() === "error") browserErrors.push(`console: ${message.text()}`);
      });
      page.on("requestfailed", (request) => {
        if (request.url().startsWith(recorder.origin)) {
          browserErrors.push(
            `requestfailed: ${request.url()} ${request.failure()?.errorText ?? ""}`
          );
        }
      });
      await page.goto(filePage(issue.key, file.slug));
      const frame = page.frameLocator('iframe[title="dashboard.html"]');
      await expect(frame.locator("#ready")).toHaveText("Dashboard ready");
      await expect(frame.locator("#library")).toHaveText("Library loaded");
      await expect(frame.locator("tbody tr")).toHaveCount(3);
      expect(recorder.paths()).toContain("/lib.js");
      const primaryNonce = await frame.locator("#ready").getAttribute("data-nonce");
      if (primaryNonce === null || primaryNonce === "") {
        throw new Error("the rendered dashboard supplied no readiness nonce");
      }
      const signalCount = (nonce: string) =>
        recorder.requests().filter((request) => {
          const signal = new URL(request.path, recorder.origin);
          return (
            request.method === "GET" &&
            signal.pathname === "/frame-ready" &&
            signal.searchParams.get("nonce") === nonce
          );
        }).length;
      await expect.poll(() => signalCount(primaryNonce)).toBe(1);
      await frame.getByRole("button", { name: "Tab two" }).click();
      await expect(frame.locator("#ready")).toHaveText("Tab two shown");
      await expect
        .poll(
          () =>
            page
              .frames()
              .find((entry) => entry.url().includes(file.id))
              ?.url() ?? ""
        )
        .toContain("#tab=two");

      await page.getByRole("button", { name: "Full screen" }).click();
      await expect.poll(() => page.evaluate(() => document.fullscreenElement !== null)).toBe(true);
      await page.keyboard.press("Escape");
      await expect.poll(() => page.evaluate(() => document.fullscreenElement === null)).toBe(true);

      const opened: Page[] = [];
      const downloads: string[] = [];
      page.context().on("page", (created) => opened.push(created));
      page.on("download", (download) => downloads.push(download.suggestedFilename()));
      await frame.getByRole("button", { name: "Submit form" }).click();
      await frame.getByRole("link", { name: "Open link" }).click({ noWaitAfter: true });
      await frame.getByRole("button", { name: "Export CSV" }).click();
      await sleep(2_000);
      expect(opened).toEqual([]);
      expect(downloads).toEqual([]);
      expect(recorder.requests().filter((request) => request.path === "/form")).toEqual([]);
      expect(recorder.markerWasWritten()).toBe(false);
      expect(recorder.requests().filter((request) => request.path === "/link")).toEqual([]);

      // An identical synthetic POST from a parent-page form reaches the recorder.
      await page.evaluate(
        ({ origin, marker }) => {
          const target = document.createElement("iframe");
          target.name = "synthetic-form-control";
          target.hidden = true;
          document.body.append(target);
          const form = document.createElement("form");
          form.action = `${origin}/form`;
          form.method = "post";
          form.target = target.name;
          const input = document.createElement("input");
          input.name = "marker";
          input.value = marker;
          form.append(input);
          const submit = document.createElement("button");
          submit.type = "submit";
          submit.textContent = "Submit form control";
          form.append(submit);
          document.body.append(form);
        },
        { origin: recorder.origin, marker: canaries.formMarkerValue }
      );
      await page.getByRole("button", { name: "Submit form control" }).click();
      await expect
        .poll(() => recorder.requests().filter((request) => request.path === "/form").length)
        .toBe(1);
      expect(recorder.requests()).toEqual(
        expect.arrayContaining([expect.objectContaining({ method: "POST", path: "/form" })])
      );
      await expect.poll(() => recorder.markerWasWritten()).toBe(true);

      // A user click on the same kind of link in the parent must emit the event.
      await page.evaluate((href) => {
        const control = document.createElement("a");
        control.href = href;
        control.target = "_blank";
        control.rel = "noopener";
        control.textContent = "Open control";
        document.body.append(control);
      }, `${recorder.origin}/link`);
      const newPage = page.context().waitForEvent("page");
      await page.getByRole("link", { name: "Open control" }).click();
      const pageControl = await newPage;
      expect(opened).toEqual([pageControl]);
      await expect(pageControl.getByText("Link opened", { exact: true })).toBeVisible();
      await expect
        .poll(() => recorder.requests().filter((request) => request.path === "/link").length)
        .toBe(1);
      expect(recorder.requests()).toEqual(
        expect.arrayContaining([expect.objectContaining({ method: "GET", path: "/link" })])
      );
      await pageControl.close();

      // The ordinary Download link must save this same uploaded fixture.
      const ordinary = page.waitForEvent("download");
      await page.getByRole("link", { name: "Download version 1" }).click();
      const saved = await ordinary;
      expect(saved.suggestedFilename()).toBe("dashboard.html");
      const savedPath = await saved.path();
      if (savedPath === null) throw new Error("ordinary dashboard download has no local file");
      expect(await readFile(savedPath, "utf8")).toBe(
        fixtureText("dashboard-interactions.html").replaceAll("__RECORDER__", recorder.origin)
      );
      expect(downloads).toEqual(["dashboard.html"]);

      // The same Blob-and-anchor action under a parent-page user click must save a file.
      const csvText = fixtureText("dashboard-control.csv");
      await page.evaluate((content) => {
        const control = document.createElement("button");
        control.type = "button";
        control.textContent = "Export CSV control";
        control.addEventListener("click", () => {
          const url = URL.createObjectURL(new Blob([content], { type: "text/csv" }));
          const link = document.createElement("a");
          link.href = url;
          link.download = "rows.csv";
          link.click();
          setTimeout(() => URL.revokeObjectURL(url), 1_000);
        });
        document.body.append(control);
      }, csvText);
      const csvControl = page.waitForEvent("download");
      await page.getByRole("button", { name: "Export CSV control" }).click();
      const csv = await csvControl;
      expect(csv.suggestedFilename()).toBe("rows.csv");
      const csvPath = await csv.path();
      if (csvPath === null) throw new Error("parent CSV control has no local file");
      expect(await readFile(csvPath, "utf8")).toBe(csvText);
      expect(downloads).toEqual(["dashboard.html", "rows.csv"]);

      // Both controls use one real loopback responder and one URL. Its port differs from the
      // Dispatch version endpoint, whose original answer is checked separately below.
      const versionAddress = versionPath(file);
      const fixtureBytes = Buffer.from(
        fixtureText("dashboard-interactions.html").replaceAll("__RECORDER__", recorder.origin),
        "utf8"
      );
      const attachment = await page.request.get(versionAddress);
      expect(attachment.status()).toBe(200);
      expect(attachment.headers()["content-disposition"]).toMatch(/^attachment;/);
      expect((await attachment.body()).equals(fixtureBytes)).toBe(true);

      const responseHeaders: Record<string, string> = {
        ...attachment.headers(),
        "cache-control": "no-store",
      };
      delete responseHeaders["content-encoding"];
      delete responseHeaders["content-length"];
      recorder.setVersion(versionAddress, fixtureBytes, responseHeaders);
      const controlAddress = `${recorder.origin}${versionAddress}`;
      const attachmentAnswer = await page.request.get(controlAddress);
      expect(attachmentAnswer.status()).toBe(200);
      expect(attachmentAnswer.headers()["content-disposition"]).toMatch(/^attachment;/);
      expect(attachmentAnswer.headers()["cache-control"]).toBe("no-store");
      expect((await attachmentAnswer.body()).equals(fixtureBytes)).toBe(true);
      const versionRequestCount = () =>
        recorder
          .requests()
          .filter((request) => request.method === "GET" && request.path === versionAddress).length;

      const originalNonce = randomUUID();
      const attachmentNonce = randomUUID();
      const inlineNonce = randomUUID();
      expect(new Set([primaryNonce, originalNonce, attachmentNonce, inlineNonce]).size).toBe(4);
      expect(signalCount(originalNonce)).toBe(0);
      expect(signalCount(attachmentNonce)).toBe(0);
      expect(signalCount(inlineNonce)).toBe(0);
      const appendControl = (title: string, nonce: string, address = controlAddress) =>
        page.evaluate(
          ({ title: frameTitle, src }) => {
            const control = document.createElement("iframe");
            control.title = frameTitle;
            control.referrerPolicy = "no-referrer";
            control.sandbox.add("allow-scripts");
            control.src = src;
            document.body.append(control);
          },
          { title, src: `${address}#nonce=${encodeURIComponent(nonce)}` }
        );

      // This iframe makes a real browser request to Dispatch's own version address.
      const originalURL = new URL(versionAddress, baseUrl).href;
      const actualRequest = page.waitForRequest((request) => request.url() === originalURL);
      const actualResponse = page
        .waitForResponse((response) => response.url() === originalURL, { timeout: 5_000 })
        .catch(() => undefined);
      await appendControl("actual version attachment", originalNonce, versionAddress);
      const request = await actualRequest;
      expect(request.resourceType()).toBe("document");
      const originalAnswer = await actualResponse;
      if (originalAnswer === undefined) {
        testInfo.annotations.push({ type: "actual-version-response", description: "not observed" });
      } else {
        expect(originalAnswer.status()).toBe(200);
        expect(originalAnswer.headers()["content-disposition"]).toMatch(/^attachment;/);
      }
      await sleep(5_000);
      expect(signalCount(originalNonce)).toBe(0);
      const originalHandle = await page
        .locator('iframe[title="actual version attachment"]')
        .elementHandle();
      if (originalHandle === null) throw new Error("the actual version frame is missing");
      const originalFrame = await Promise.race([
        originalHandle.contentFrame(),
        sleep(2_000).then(() => undefined),
      ]);
      let originalObservation = "frame is not observable";
      if (originalFrame !== undefined && originalFrame !== null) {
        const count = await Promise.race([
          originalFrame.locator("#ready").count(),
          sleep(2_000).then(() => undefined),
        ]);
        if (count === undefined) originalObservation = "frame contents were not readable";
        else {
          expect(count).toBe(0);
          originalObservation = "directly read zero ready elements";
        }
      }
      testInfo.annotations.push({ type: "actual-version-dom", description: originalObservation });
      console.log(
        `actual-version[${testInfo.project.name}] response=${originalAnswer === undefined ? "not observed" : originalAnswer.status()} dom=${originalObservation}`
      );

      const beforeAttachment = versionRequestCount();
      await appendControl("attachment control", attachmentNonce);
      await expect.poll(versionRequestCount).toBe(beforeAttachment + 1);
      await sleep(5_000);
      expect(signalCount(attachmentNonce)).toBe(0);

      // Where the browser exposes the attachment frame, inspect it directly. WebKit can leave its
      // frame protocol pending; the independent nonce witness still checks the whole five seconds.
      const visibleHandle = await page.locator('iframe[title="dashboard.html"]').elementHandle();
      if (visibleHandle === null) throw new Error("the rendered dashboard iframe is missing");
      const visibleFrame = await visibleHandle.contentFrame();
      if (visibleFrame === null) throw new Error("the rendered dashboard frame is not observable");
      await expect(visibleFrame.locator("#ready")).toHaveText("Tab two shown");
      const controlHandle = await page
        .locator('iframe[title="attachment control"]')
        .elementHandle();
      if (controlHandle === null) throw new Error("the attachment control iframe is missing");
      const attachmentFrame = await Promise.race([
        controlHandle.contentFrame(),
        sleep(2_000).then(() => undefined),
      ]);
      let domObservation = "frame is not observable";
      if (attachmentFrame === undefined) {
        domObservation = "frame inspection timed out";
      } else if (attachmentFrame !== null) {
        const count = await Promise.race([
          attachmentFrame.locator("#ready").count(),
          sleep(2_000).then(() => undefined),
        ]);
        if (count === undefined) domObservation = "frame contents were not readable";
        else {
          expect(count).toBe(0);
          domObservation = "directly read zero ready elements";
        }
      }
      testInfo.annotations.push({ type: "attachment-control-dom", description: domObservation });

      recorder.setVersionDisposition("inline");
      const inlineAnswer = await page.request.get(controlAddress);
      expect(inlineAnswer.status()).toBe(200);
      expect((await inlineAnswer.body()).equals(fixtureBytes)).toBe(true);
      expect(inlineAnswer.headers()).toEqual({
        ...attachmentAnswer.headers(),
        "content-disposition": "inline",
      });
      const beforeInline = versionRequestCount();
      await appendControl("inline control", inlineNonce);
      await expect.poll(versionRequestCount).toBe(beforeInline + 1);
      try {
        await expect.poll(() => signalCount(inlineNonce)).toBe(1);
      } catch (error) {
        const element = page.locator('iframe[title="inline control"]');
        const attributes = await element.evaluate((frame) => ({
          sandbox: frame.getAttribute("sandbox"),
          src: frame.getAttribute("src"),
        }));
        const handle = await element.elementHandle();
        const observedFrame = await handle?.contentFrame();
        const documentState =
          observedFrame === null || observedFrame === undefined
            ? "no frame"
            : await Promise.race([
                observedFrame
                  .evaluate(() => ({
                    origin: window.origin,
                    url: location.href,
                    contentType: document.contentType,
                    readyState: document.readyState,
                    nonce: document.querySelector("#ready")?.getAttribute("data-nonce") ?? null,
                    scripts: document.scripts.length,
                    body: document.body?.textContent?.slice(0, 200) ?? null,
                  }))
                  .catch((reason: unknown) => `evaluation failed: ${String(reason)}`),
                sleep(2_000).then(() => "evaluation timed out"),
              ]);
        const signals = recorder
          .requests()
          .filter((request) => new URL(request.path, recorder.origin).pathname === "/frame-ready");
        throw new Error(
          `inline control emitted no matching signal; attributes=${JSON.stringify(attributes)}; document=${JSON.stringify(documentState)}; headers=${JSON.stringify(inlineAnswer.headers())}; errors=${JSON.stringify(browserErrors)}; frames=${JSON.stringify(page.frames().map((entry) => entry.url()))}; signals=${JSON.stringify(signals)}`,
          { cause: error }
        );
      }
      await expect(
        page.frameLocator('iframe[title="inline control"]').locator("#ready")
      ).toHaveText("Dashboard ready");
      await sleep(2_000);
      expect(signalCount(originalNonce)).toBe(0);
      expect(signalCount(attachmentNonce)).toBe(0);
      expect(signalCount(primaryNonce)).toBe(1);
      expect(signalCount(inlineNonce)).toBe(1);
      const observedNonces = recorder
        .requests()
        .filter((entry) => new URL(entry.path, recorder.origin).pathname === "/frame-ready")
        .map((entry) => new URL(entry.path, recorder.origin).searchParams.get("nonce"));
      expect(observedNonces.sort()).toEqual([primaryNonce, inlineNonce].sort());
      expect(downloads).toEqual(["dashboard.html", "rows.csv"]);
      await page
        .locator('iframe[title="attachment control"]')
        .evaluate((element) => element.remove());
      await page
        .locator('iframe[title="actual version attachment"]')
        .evaluate((element) => element.remove());
    });
  } finally {
    await recorder.stop();
  }
});

// Each engine isolates a sandboxed document's origin and browser storage.
// SLOW(>=2s): uploads a synthetic page and reads its checks.
test("a sandboxed page cannot see the parent's synthetic canaries @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Sandbox canaries" });
  const canaries = syntheticCanaries();
  const canaryHTML = fixtureText("sandbox-canary.html")
    .replaceAll("__PARENT_MARKER_ID__", canaries.parentMarkerId)
    .replaceAll("__COOKIE_NAME__", canaries.cookieName)
    .replaceAll("__COOKIE_VALUE__", canaries.cookieValue)
    .replaceAll("__STORAGE_KEY__", canaries.storageKey)
    .replaceAll("__STORAGE_VALUE__", canaries.storageValue);
  const uploaded = await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode(canaryHTML),
    contentType: "text/html",
    name: "sandbox-canary.html",
  });
  await withAlice(browser, async (page) => {
    await page.context().addCookies([
      {
        name: canaries.cookieName,
        value: canaries.cookieValue,
        url: baseUrl,
        sameSite: "Strict",
      },
    ]);
    await page.addInitScript((values) => {
      if (window.self !== window.top) return;
      localStorage.setItem(values.storageKey, values.storageValue);
      document.addEventListener("DOMContentLoaded", () => {
        const marker = document.createElement("div");
        marker.id = values.parentMarkerId;
        document.body.append(marker);
      });
    }, canaries);
    await page.goto(filePage(issue.key, uploaded.artifact.slug));
    const parentControl = await page.evaluate(
      (values) => ({
        cookie: document.cookie.split("; ").includes(`${values.cookieName}=${values.cookieValue}`),
        storage: localStorage.getItem(values.storageKey),
        marker: document.getElementById(values.parentMarkerId) !== null,
      }),
      canaries
    );
    expect(parentControl).toEqual({ cookie: true, storage: canaries.storageValue, marker: true });
    await expect(page.locator('iframe[title="sandbox-canary.html"]')).toHaveAttribute(
      "sandbox",
      "allow-scripts"
    );
    const frame = page.frameLocator('iframe[title="sandbox-canary.html"]');
    await expect(frame.locator("#done")).toHaveText("checked");
    await expect(frame.locator("#parent")).toHaveText("blocked");
    await expect(frame.locator("#cookie")).toHaveText(/^(blocked|absent)$/);
    await expect(frame.locator("#storage")).toHaveText(/^(blocked|absent)$/);
  });
});

// Each engine draws the HTML file on the project and conversation surfaces.
// SLOW(>=2s): uploads two files and opens both pages.
test("project and conversation file pages draw their own HTML @firefox @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const bytes = Buffer.from(fixtureText("dashboard.html"), "utf8");
  const answer = await page.request.post("/api/v1/projects/CORE/artifacts", {
    headers: { Origin: dashboardOrigin },
    multipart: {
      file: { buffer: bytes, mimeType: "text/html", name: "project.html" },
      name: "project.html",
    },
  });
  expect(answer.status(), await answer.text()).toBe(201);
  const uploaded: ArtifactUploadResponse = await answer.json();
  await page.goto(`/projects/CORE/documents/${uploaded.artifact.slug}`);
  const projectFrame = page.frameLocator('iframe[title="project.html"]');
  await expect(projectFrame.locator("#ready")).toHaveText("Dashboard ready");
  await expect(projectFrame.locator("#parent-access")).toHaveText("blocked");
  await expect(page.locator('iframe[title="project.html"]')).toHaveAttribute(
    "sandbox",
    "allow-scripts"
  );

  await setLiveSessions([{ session_id: sessionIds.planner, title: "Planner" }]);
  const conversation = await uploadAgentFile(sessionIds.planner, {
    bytes: new Uint8Array(bytes),
    contentType: "text/html",
    name: "conversation.html",
  });
  await page.goto(`/agents/${sessionIds.planner}/artifacts/${conversation.artifact.slug}`);
  const agentFrame = page.frameLocator('iframe[title="conversation.html"]');
  await expect(agentFrame.locator("#ready")).toHaveText("Dashboard ready");
  await expect(agentFrame.locator("#parent-access")).toHaveText("blocked");
  await expect(page.locator('iframe[title="conversation.html"]')).toHaveAttribute(
    "sandbox",
    "allow-scripts"
  );
});

// Each engine navigates the selected file version inside its own frame.
// SLOW(>=2s): uploads two versions and selects the older one.
test("the version picker draws the selected HTML version @firefox @webkit", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "HTML versions" });
  const first = await uploadFixture(issue.key, "dashboard.html");
  const second = await uploadFixture(issue.key, "dashboard-v2.html", {}, "dashboard.html");
  expect(second.id).toBe(first.id);
  expect(second.slug).toBe(first.slug);
  await page.goto(filePage(issue.key, first.slug));
  const frame = page.frameLocator('iframe[title="dashboard.html"]');
  await expect(frame.locator("#ready")).toHaveText("Version two script ran");
  await expect(frame.locator("#version-two-only")).toBeVisible();
  await expect(frame.getByText("Dashboard ready", { exact: true })).toHaveCount(0);

  await page.getByLabel("Version", { exact: true }).click();
  await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
  await expect(frame.locator("#ready")).toHaveText("Dashboard ready");
  await expect(frame.locator("#version-two-only")).toHaveCount(0);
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
  const canaries = syntheticCanaries();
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
      target.on("pageerror", (error) =>
        observations.push(`pageerror page=${label}: ${error.message}`)
      );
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
          observations.push(
            `request failed page=${label} path=${path}: ${request.failure()?.errorText ?? "unknown"}`
          );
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
              syntheticParent:
                document.querySelector("#synthetic-parent-canary")?.textContent ?? null,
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
      return new URL(response.url()).pathname === address && request.frame() !== page.mainFrame();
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
      await page
        .frameLocator('iframe[title="dashboard.html"]')
        .locator("body")
        .evaluate(() => window.origin)
    ).toBe("null");
    const applicationControl = await page.evaluate((values) => {
      const marker = document.createElement("div");
      marker.id = values.parentMarkerId;
      marker.textContent = values.applicationMarkerText;
      document.body.append(marker);
      return { origin: window.origin, marker: marker.textContent };
    }, canaries);
    expect(applicationControl.origin).toBe(new URL(page.url()).origin);
    expect(applicationControl.marker).toBe(canaries.applicationMarkerText);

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

// Each engine handles direct navigation before the file's frame has been loaded.
// SLOW(>=2s): navigates to a synthetic file and waits for the download.
test("a cold page.goto saves the file without drawing it @firefox @webkit", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cold direct HTML download" });
  const file = await uploadFixture(issue.key, "dashboard.html");
  await withAlice(browser, async (page) => {
    await expect(page.locator('iframe[title="dashboard.html"]')).toHaveCount(0);
    const address = `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`;
    const [download, navigation] = await Promise.allSettled([
      page.waitForEvent("download", { timeout: 10_000 }),
      page.goto(new URL(address, baseUrl).href, { timeout: 10_000 }),
    ]);
    if (download.status !== "fulfilled") {
      throw new Error(
        `cold page.goto emitted no download; navigation=${navigation.status === "fulfilled" ? navigation.value?.status() : String(navigation.reason)}`,
        { cause: download.reason }
      );
    }
    expect(download.value.suggestedFilename()).toBe("dashboard.html");
    const path = await download.value.path();
    if (path === null) throw new Error("cold direct download has no local file");
    expect(await readFile(path, "utf8")).toBe(fixtureText("dashboard.html"));
    await expect(page.getByText("Dashboard ready", { exact: true })).toHaveCount(0);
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

// SLOW(>=2s): uploads to the local object store, reads it through the server and opens the page.
test("an authorized reader opens a synthetic object-backed HTML file", async ({ page }) => {
  const endpoint = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_ENDPOINT");
  const bucket = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_BUCKET");
  const database = stackValue(process.env, "DATABASE_URL");
  const address = database === undefined ? undefined : databaseAddress(database);
  if (
    process.env.PLAYWRIGHT_BASE_URL ||
    new URL(baseUrl).hostname !== "127.0.0.1" ||
    endpoint === undefined ||
    new URL(endpoint).hostname !== "127.0.0.1" ||
    address === undefined ||
    !("path" in address || address.host === "127.0.0.1") ||
    bucket === undefined ||
    !/^dispatch-e2e-files(?:-worker-\d+)?$/.test(bucket)
  ) {
    throw new Error("this check needs the local synthetic Dispatch and object-store harness");
  }
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic object-backed HTML" });
  const file = await uploadFixture(issue.key, "object-store-page.html");
  const bytes = fixtureText("object-store-page.html");
  const digest = createHash("sha256").update(bytes, "utf8").digest("hex");
  const metadata = await sql(`
    select case when content is null then 'object' else 'inline' end
      || '|' || coalesce(sha256, '') || '|' || size::text
    from artifact_versions where artifact_id = ${sqlLiteral(file.id)} and number = 1
  `);
  expect(metadata).toBe(`object|${digest}|${Buffer.byteLength(bytes, "utf8")}`);

  const answer = await page.request.get(
    `/api/v2/artifacts/${encodeURIComponent(file.id)}/versions/1/page`,
    {
      headers: { "Sec-Fetch-Dest": "iframe" },
    }
  );
  expect(answer.status()).toBe(200);
  expect(answer.headers()["content-disposition"]).toBe("inline");
  expect(answer.headers()["content-type"]).toBe("text/html");
  expect(await answer.text()).toBe(bytes);

  const objectAddress = new URL(`/${bucket}/files/sha256/${digest}`, endpoint);
  const object = await fetch(objectAddress);
  expect(object.status).toBe(200);
  expect(await object.text()).toBe(bytes);

  await page.goto(filePage(issue.key, file.slug));
  await expect(
    page.frameLocator('iframe[title="object-store-page.html"]').locator("#ready")
  ).toHaveText("Object fixture ready");
});
