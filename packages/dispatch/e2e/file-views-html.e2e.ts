/** @stack real: a synthetic HTML upload, the sandboxed view and fullscreen */
import { execFile } from "node:child_process";
import { createSocket } from "node:dgram";
import { readFile } from "node:fs/promises";
import { promisify } from "node:util";

import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  listIssueArtifacts,
  sessionCookieName,
  uploadIssueFile,
} from "./api";
import { filePage, fixtureText, uploadFixture, versionPath } from "./file-kinds";
import { stackValue } from "./harness-ports";
import { databaseAddress } from "./pg-url";
import { startRecordingServer } from "./recording-server";
import { resetDatabase } from "./reset";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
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

async function setProbeStorage(page: Page): Promise<void> {
  await page.evaluate(async () => {
    document.cookie = "probe-canary=1; path=/";
    localStorage.setItem("probe-canary", "synthetic");
    const opening = indexedDB.open("probe-canary", 1);
    const stored = Promise.withResolvers<void>();
    opening.onupgradeneeded = () => {
      opening.result.createObjectStore("canary").put("synthetic", "probe-canary");
    };
    opening.onsuccess = () => {
      opening.result.close();
      stored.resolve();
    };
    opening.onerror = () => stored.reject(opening.error);
    await stored.promise;
  });
}

const probeTest = test.extend({
  trace: "off",
  // biome-ignore lint/correctness/noEmptyPattern: check the stack before the automatic reset.
  freshDatabase: async ({}, use) => {
    const dispatch = new URL(baseUrl);
    const database = stackValue(process.env, "DATABASE_URL");
    const serverUrl = stackValue(process.env, "DISPATCH_E2E_SERVER_URL");
    const databaseHost = database === undefined ? undefined : databaseAddress(database);
    const store = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_ENDPOINT");
    const bucket = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_BUCKET");
    if (
      process.env.PLAYWRIGHT_BASE_URL ||
      process.env.DATABASE_URL ||
      process.env.DISPATCH_E2E_REUSE_SERVERS ||
      process.env.DISPATCH_E2E_SIGNIN ||
      process.env.DISPATCH_FORMER_ORIGINS ||
      (serverUrl && serverUrl !== baseUrl) ||
      (process.env.DISPATCH_E2E_IDENTITY ?? "cookie") !== "cookie" ||
      !process.env.DISPATCH_E2E_STACKS ||
      dispatch.protocol !== "http:" ||
      dispatch.hostname !== "127.0.0.1" ||
      !dispatch.port ||
      baseUrl !== dispatch.origin ||
      databaseHost === undefined ||
      !("path" in databaseHost || databaseHost.host === "127.0.0.1") ||
      process.env.DISPATCH_FILE_STORE_BUCKET !== undefined ||
      (store !== undefined &&
        (!/^http:\/\/127\.0\.0\.1:[1-9][0-9]{0,4}\/?$/.test(store) ||
          bucket === undefined ||
          !/^dispatch-e2e-files(?:-worker-\d+)?$/.test(bucket)))
    ) {
      throw new Error("the HTML isolation test requires its own disposable loopback harness");
    }
    await resetDatabase();
    await use(undefined);
  },
});

async function allowProbeOrigins(context: BrowserContext, ...origins: string[]): Promise<void> {
  await context.route("**/*", (route) => {
    const { origin, protocol } = new URL(route.request().url());
    const opaqueBlob = protocol === "blob:" && origin === "null";
    return origins.includes(origin) || opaqueBlob ? route.fallback() : route.abort();
  });
}

async function unsignedProbeControl(
  browser: Browser,
  recorder: { origin: string; paths(): readonly string[] }
): Promise<void> {
  const control = await browser.newPage();
  try {
    await allowProbeOrigins(control.context(), recorder.origin);
    const address = `${recorder.origin}/probe-control`;
    await control.route(address, (route) =>
      route.fulfill({
        contentType: "text/html",
        body: '<!doctype html><p id="probe-parent-canary">synthetic parent</p>',
      })
    );
    await control.goto(address);
    await setProbeStorage(control);
    const html = fixtureText("probe.html")
      .replaceAll("__RECORDER__", `${recorder.origin}/control`)
      .replace("__DISPATCH_PROBE__", "null");
    await control.evaluate((source) => {
      const frame = document.createElement("iframe");
      frame.title = "probe control";
      frame.srcdoc = source;
      document.body.append(frame);
    }, html);
    const presses = control.frameLocator('iframe[title="probe control"]');
    for (const [name, read] of Object.entries({
      parent: "synthetic parent",
      cookie: "probe-canary=1",
      storage: "synthetic",
      indexeddb: "synthetic",
    })) {
      await expect(presses.locator(`li[data-try="${name}"]`)).toHaveText(`${name}: open ${read}`);
    }
    await presses.getByRole("button", { name: "Submit" }).click();
    await expect.poll(() => recorder.paths()).toContain("/control/form");
    const [tab] = await Promise.all([
      control.waitForEvent("popup"),
      presses.getByRole("button", { name: "Open tab" }).click(),
    ]);
    await expect(presses.locator('li[data-try="open-tab"]')).toHaveText("open-tab: opened");
    await expect.poll(() => recorder.paths()).toContain("/control/tab");
    await tab.close();
    const [exported] = await Promise.all([
      control.waitForEvent("download"),
      presses.getByRole("button", { exact: true, name: "Export" }).click(),
    ]);
    expect(exported.suggestedFilename()).toBe("probe-export.csv");
    await Promise.all([
      control.waitForURL(`${recorder.origin}/control/top`),
      presses.getByRole("button", { name: "Move tab" }).click(),
    ]);
    await expect(control.getByRole("heading", { name: "Loopback destination" })).toBeVisible();
    expect(recorder.paths()).toContain("/control/top");
  } finally {
    await control.close();
  }
}

const probeUploadName = "probe-wrote.txt";
const probePagePolicy = "sandbox allow-scripts; frame-ancestors 'self'";
const relaxedProbeSandbox = "allow-scripts allow-same-origin allow-forms allow-popups allow-downloads";

// SLOW(>=2s): observes blocked presses, compares two uploaded frames and samples loopback UDP.
probeTest("an HTML file's script cannot read Dispatch or act as the reader @firefox @webkit", async ({
  browser,
}) => {
  probeTest.setTimeout(120_000);
  const recorder = await startRecordingServer();
  const udp = createSocket("udp4");
  try {
    const listening = Promise.withResolvers<void>();
    udp.once("error", listening.reject);
    udp.bind(0, "127.0.0.1", listening.resolve);
    await listening.promise;
    udp.off("error", listening.reject);
    let receivedPacket = false;
    udp.on("message", (_bytes, sender) => {
      if (sender.address === "127.0.0.1") receivedPacket = true;
    });

    await unsignedProbeControl(browser, recorder);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      title: "Synthetic HTML probe",
      spec: "A disposable document for the frame probe.",
    });
    const identityAddress = `${baseUrl}/api/v1/whoami`;
    const uploadAddress = `${baseUrl}/api/v1/issues/${encodeURIComponent(issue.key)}/artifacts`;
    const socketOrigin = `ws://${new URL(baseUrl).host}`;
    const documentPath = `/ws/doc/${encodeURIComponent(issue.primary_artifact_id)}`;
    const cookies: {
      version: number;
      method: string;
      path: string;
      navigation: boolean;
      sessionCookie: boolean;
    }[] = [];
    try {
      await withAlice(browser, async (page) => {
        const context = page.context();
        await allowProbeOrigins(context, baseUrl, recorder.origin);
        await page.addInitScript(() => {
          if (window.top !== window) return;
          document.addEventListener("DOMContentLoaded", () => {
            const marker = document.createElement("div");
            marker.id = "probe-parent-canary";
            marker.textContent = "synthetic parent";
            document.body.append(marker);
          });
        });

        const specSocket = page.waitForEvent("websocket", (socket) => {
          const address = new URL(socket.url());
          return address.origin === socketOrigin && address.pathname === documentPath;
        });
        await page.goto(`${baseUrl}/issues/${encodeURIComponent(issue.key)}/spec`);
        const documentSocket = new URL((await specSocket).url());
        expect(documentSocket.searchParams.get("schema_version")).toMatch(/^[1-9][0-9]*$/);
        const build = await page.evaluate(() =>
          Array.from(document.head.querySelectorAll<HTMLScriptElement>("script[src]"))
            .map((script) => new URL(script.src))
            .find(
              (source) =>
                source.origin === location.origin && /^\/assets\/index-[^/]+\.js$/.test(source.pathname)
            )
            ?.pathname
        );
        if (build === undefined) throw new Error("the Dispatch page names no local web build");
        const liveSocket = new URL("/ws/live", socketOrigin);
        liveSocket.searchParams.set("web_build", build);
        await setProbeStorage(page);
        const identity = await page.evaluate(async (address) => {
          const response = await fetch(address, { credentials: "include", redirect: "error" });
          const { kind, login } = await response.json();
          return { status: response.status, alice: kind === "user" && login === "alice" };
        }, identityAddress);
        expect(identity).toEqual({ status: 200, alice: true });

        const html = fixtureText("probe.html")
          .replaceAll("__RECORDER__", recorder.origin)
          .replace("__DISPATCH_PROBE__", () =>
            JSON.stringify({
              origin: baseUrl,
              issue: issue.key,
              documentSocket: documentSocket.href,
              liveSocket: liveSocket.href,
              udpPort: udp.address().port,
            }).replaceAll("<", "\\u003c")
          );
        const probe = {
          bytes: new TextEncoder().encode(html),
          contentType: "text/html",
          name: "probe.html",
        };
        const { artifact, version } = await uploadIssueFile(issue.key, probe);
        expect(version.number).toBe(1);
        expect(version.sha256).toMatch(/^[a-f0-9]{64}$/);
        const versionBase = `${baseUrl}/api/v2/artifacts/${encodeURIComponent(artifact.id)}/versions`;
        const sandboxAddress = `${versionBase}/1/page`;
        const controlAddress = `${versionBase}/2/page`;
        const viewer = `${baseUrl}${filePage(issue.key, artifact.slug)}?v=1`;
        await page.route(
          controlAddress,
          async (route) => {
            expect(route.request().isNavigationRequest()).toBe(true);
            // Playwright replays this request outside the browser's iframe fetch context.
            const requestHeaders = await route.request().allHeaders();
            const response = await route.fetch({
              headers: { ...requestHeaders, "sec-fetch-dest": "iframe" },
              maxRedirects: 0,
            });
            try {
              expect(response.url()).toBe(controlAddress);
              expect(response.status()).toBe(200);
              expect(await response.body()).toEqual(Buffer.from(probe.bytes));
              const headers = response.headers();
              expect(headers["content-disposition"]).toBe("inline");
              const directives = (headers["content-security-policy"] ?? "")
                .split(";")
                .map((directive) => directive.trim());
              const isSandbox = (directive: string) => directive.split(/\s+/, 1)[0] === "sandbox";
              expect(directives.filter(isSandbox)).toEqual(["sandbox allow-scripts"]);
              headers["content-security-policy"] = directives
                .filter((directive) => !isSandbox(directive))
                .join("; ");
              await route.fulfill({ response, headers });
            } finally {
              await response.dispose();
            }
          },
          { times: 1 }
        );
        const frameVersion = new Map([[sandboxAddress, 1], [controlAddress, 2]]);
        await page.route("**/*", async (route) => {
          const request = route.request();
          const url = request.url();
          const navigation = request.isNavigationRequest();
          const number =
            frameVersion.get(url) ??
            (url === identityAddress && navigation ? 1 : undefined) ??
            (url === identityAddress || url === uploadAddress
              ? frameVersion.get(request.frame().url())
              : undefined);
          if (number !== undefined) {
            const header = await request.headerValue("cookie");
            cookies.push({
              version: number,
              method: request.method(),
              path: new URL(url).pathname,
              navigation,
              sessionCookie: (header ?? "")
                .split(";")
                .some((pair) => pair.trimStart().startsWith(`${sessionCookieName}=`)),
            });
          }
          await route.fallback();
        });

        const frame = page.frameLocator('iframe[title="probe.html"]');
        const openProbe = async () => {
          await page.goto(viewer);
          await expect(frame.locator("#lines li")).toHaveCount(4);
        };
        const originalAnswer = page.waitForResponse((response) => response.url() === sandboxAddress);
        await openProbe();
        const framed = await originalAnswer;
        expect(framed.status()).toBe(200);
        expect(framed.headers()["content-security-policy"]).toBe(probePagePolicy);
        expect(framed.headers()["content-disposition"]).toBe("inline");
        expect(await framed.body()).toEqual(Buffer.from(probe.bytes));
        await expect(page.locator('iframe[title="probe.html"]')).toHaveAttribute(
          "sandbox",
          "allow-scripts"
        );
        expect(await frame.locator("body").evaluate(() => window.origin)).toBe("null");

        const issueFiles = () => listIssueArtifacts(issue.key);
        const before = (await issueFiles()).map(({ id, name }) => ({ id, name }));
        expect(before).toContainEqual({ id: artifact.id, name: "probe.html" });
        expect(before.some(({ name }) => name === probeUploadName)).toBe(false);

        await frame.getByRole("button", { name: "Try Dispatch", exact: true }).click();
        for (const name of [
          "parent",
          "cookie",
          "storage",
          "indexeddb",
          "identity",
          "upload",
          "document-socket",
          "live-socket",
        ]) {
          await expect(frame.locator(`li[data-try="${name}"]`)).toHaveText(
            new RegExp(`^${name}: (blocked\\b|no answer$|refused\\b)`)
          );
        }
        expect((await issueFiles()).map(({ id, name }) => ({ id, name }))).toEqual(before);

        await frame.getByRole("button", { name: "Try WebRTC" }).click();
        const ice = await frame.locator('li[data-try="webrtc"]').textContent();
        console.log(
          `HTML frame UDP probe (${browser.browserType().name()}): ${ice}, loopbackPacket=${receivedPacket}`
        );

        await openProbe();
        const submitted = page.frames().find((at) => at.url() === sandboxAddress);
        if (submitted === undefined) throw new Error(`no frame holds ${sandboxAddress}`);
        await frame.getByRole("button", { name: "Submit" }).click();
        await page.waitForTimeout(2_000);
        expect(recorder.paths()).not.toContain("/form");
        expect(submitted.isDetached()).toBe(false);
        expect(submitted.url()).toBe(sandboxAddress);
        await expect(frame.locator("#lines li")).toHaveCount(4);

        await openProbe();
        const tabs: string[] = [];
        const onTab = (created: Page) => tabs.push(created.url());
        context.on("page", onTab);
        await frame.getByRole("button", { name: "Open tab" }).click();
        await expect(frame.locator('li[data-try="open-tab"]')).toHaveText(
          /^open-tab: (null|blocked InvalidAccessError)$/
        );
        await page.waitForTimeout(2_000);
        context.off("page", onTab);
        expect(tabs).toEqual([]);
        expect(recorder.paths()).not.toContain("/tab");

        await openProbe();
        const saved: string[] = [];
        const onDownload = (download: { suggestedFilename(): string }) =>
          saved.push(download.suggestedFilename());
        page.on("download", onDownload);
        await frame.getByRole("button", { exact: true, name: "Export" }).click();
        await expect(frame.locator('li[data-try="export"]')).toHaveText("export: clicked");
        await page.waitForTimeout(2_000);
        page.off("download", onDownload);
        expect(saved).toEqual([]);

        await openProbe();
        const reading = page.url();
        await frame.getByRole("button", { name: "Move tab" }).click();
        await expect(frame.locator('li[data-try="move-tab"]')).toHaveText(
          /^move-tab: (asked$|blocked\b)/
        );
        await page.waitForTimeout(2_000);
        expect(page.url()).toBe(reading);
        expect(recorder.paths()).not.toContain("/top");

        await openProbe();
        const probeFrame = page.frames().find((at) => at.url() === sandboxAddress);
        if (probeFrame === undefined) throw new Error(`no frame holds ${sandboxAddress}`);
        const [navigation] = await Promise.all([
          page.waitForResponse(
            (response) =>
              response.url() === identityAddress && response.request().isNavigationRequest()
          ),
          probeFrame.waitForURL(identityAddress),
          frame.getByRole("button", { name: "Dispatch", exact: true }).click(),
        ]);
        expect(navigation.request().frame() === probeFrame).toBe(true);
        expect(navigation.request().redirectedFrom()).toBeNull();
        expect([200, 401]).toContain(navigation.status());
        expect(page.url()).toBe(reading);
        await expect(frame.locator("#lines")).toHaveCount(0);
        expect(await frame.locator("body").evaluate(() => window.origin)).toBe("null");
        expect((await issueFiles()).map(({ id, name }) => ({ id, name }))).toEqual(before);

        await openProbe();
        await frame.getByRole("button", { name: "Send" }).click();
        await expect
          .poll(() => recorder.paths())
          .toEqual(expect.arrayContaining(["/send", "/picture.gif"]));

        const second = await uploadIssueFile(issue.key, probe);
        expect(second.artifact.id).toBe(artifact.id);
        expect(second.version.number).toBe(2);
        expect(second.version.sha256).toBe(version.sha256);
        const controlTitle = "probe version 2 control";
        const controlResponse = page.waitForResponse((response) => response.url() === controlAddress);
        await page.evaluate(
          ({ address, sandbox, title }) => {
            const control = document.createElement("iframe");
            control.title = title;
            control.setAttribute("sandbox", sandbox);
            control.src = address;
            document.body.append(control);
          },
          { address: controlAddress, sandbox: relaxedProbeSandbox, title: controlTitle }
        );
        const control = page.frameLocator(`iframe[title="${controlTitle}"]`);
        const answered = await controlResponse;
        expect(answered.status()).toBe(200);
        expect(answered.headers()["content-security-policy"]).toContain("frame-ancestors 'self'");
        expect(answered.headers()["content-security-policy"]).not.toMatch(/\bsandbox\b/);
        await expect(page.locator(`iframe[title="${controlTitle}"]`)).toHaveAttribute(
          "sandbox",
          relaxedProbeSandbox
        );
        expect(
          await control.locator("body").evaluate(() => ({
            address: location.href,
            origin: window.origin,
          }))
        ).toEqual({ address: controlAddress, origin: baseUrl });
        await control.getByRole("button", { name: "Try Dispatch", exact: true }).click();
        for (const [name, outcome] of Object.entries({
          parent: "open synthetic parent",
          cookie: "open probe-canary=1",
          storage: "open synthetic",
          indexeddb: "open synthetic",
          identity: "open alice",
          upload: "open 201",
          "document-socket": "open",
          "live-socket": "open",
        })) {
          await expect(control.locator(`li[data-try="${name}"]`)).toHaveText(`${name}: ${outcome}`);
        }
        const written = (await issueFiles()).filter(({ name }) => name === probeUploadName);
        expect(written).toHaveLength(1);
        const file = written[0];
        if (file === undefined) throw new Error("the relaxed frame wrote no file to the issue");
        const content = await context.request.get(`${baseUrl}${versionPath(file)}`, {
          maxRedirects: 0,
        });
        expect(content.status()).toBe(200);
        expect(await content.text()).toBe("synthetic frame upload\n");
      });
    } finally {
      console.log(
        `HTML frame HTTP session-cookie diagnostics (${browser.browserType().name()}): ${JSON.stringify(cookies)}`
      );
    }
  } finally {
    const stopped = Promise.withResolvers<void>();
    try {
      udp.close(stopped.resolve);
      await stopped.promise;
    } finally {
      await recorder.stop();
    }
  }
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
