/** @stack real: synthetic file isolation with a deliberately permissive local control. */
import { createSocket } from "node:dgram";
import { readFile } from "node:fs/promises";
import { setTimeout as sleep } from "node:timers/promises";

import { baseUrl, createIssue, createProject, listIssueArtifacts, uploadIssueFile } from "./api";
import { filePage, fixtureText } from "./file-kinds";
import { stackValue } from "./harness-ports";
import { databaseAddress } from "./pg-url";
import { startProbeProxy } from "./probe-proxy";
import { startRecordingServer } from "./recording-server";
import { expect, test } from "./test";
import { withAlice } from "./users";

// Each engine has its own sandbox and socket behavior.
// SLOW(>=2s): reloads the synthetic page for each blocked action and waits for socket outcomes.
test("an HTML file cannot read Dispatch or act as the reader @firefox @webkit", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const dispatch = new URL(baseUrl);
  const database = stackValue(process.env, "DATABASE_URL");
  const databaseHost = database === undefined ? undefined : databaseAddress(database);
  const store = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_ENDPOINT");
  const bucket = stackValue(process.env, "DISPATCH_E2E_FILE_STORE_BUCKET");
  if (
    process.env.PLAYWRIGHT_BASE_URL ||
    !process.env.DISPATCH_E2E_STACKS ||
    dispatch.hostname !== "127.0.0.1" ||
    databaseHost === undefined ||
    !("path" in databaseHost || databaseHost.host === "127.0.0.1") ||
    store === undefined ||
    new URL(store).hostname !== "127.0.0.1" ||
    bucket === undefined ||
    !/^dispatch-e2e-files(?:-worker-\d+)?$/.test(bucket)
  ) {
    throw new Error("the probe requires a loopback-only disposable Dispatch");
  }
  const recorder = await startRecordingServer();
  const proxy = await startProbeProxy(dispatch.origin);
  const udp = createSocket("udp4");
  let packets = 0;
  udp.on("message", () => {
    packets += 1;
  });
  await new Promise<void>((resolve, reject) => {
    udp.once("error", reject);
    udp.bind(0, "127.0.0.1", () => resolve());
  });
  try {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      title: "Synthetic sandbox isolation",
      spec: "Synthetic specification.",
    });
    await withAlice(browser, async (page) => {
      const socketErrors: string[] = [];
      page.on("console", (message) => {
        if (message.type() === "error" && /websocket|security|connect/i.test(message.text())) {
          socketErrors.push(message.text());
        }
      });
      page.on("websocket", (socket) => {
        socket.on("socketerror", (error) =>
          socketErrors.push(`${new URL(socket.url()).pathname}: ${error}`)
        );
      });
      const caller = await page.context().request.get(new URL("/api/v1/whoami", baseUrl).href);
      expect(caller.status()).toBe(200);
      expect(await caller.json()).toMatchObject({ kind: "user", login: "alice" });
      await page
        .context()
        .addCookies([{ name: "probe-canary", value: "1", url: baseUrl, sameSite: "Strict" }]);
      await page.context().addInitScript(() => {
        if (window.self === window.top) localStorage.setItem("probe-canary", "synthetic");
      });
      await page.goto(`/issues/${issue.key}`);
      const build = await page.evaluate(() => {
        const scripts = [...document.head.querySelectorAll<HTMLScriptElement>("script[src]")];
        return (
          scripts
            .map((script) => new URL(script.src).pathname)
            .find((path) => /\/assets\/index-[^/]+\.js$/.test(path)) ?? ""
        );
      });
      if (build === "") throw new Error("the Dispatch page did not identify its web build");
      const config = {
        build,
        dispatch: dispatch.origin,
        issue: issue.key,
        recorder: recorder.origin,
        room: issue.primary_artifact_id,
        udpPort: udp.address().port,
      };
      const html = fixtureText("probe.html")
        .replaceAll("__RECORDER__", recorder.origin)
        .replace("/*__PROBE_CONFIG__*/ null", JSON.stringify(config));
      const first = await uploadIssueFile(issue.key, {
        name: "probe.html",
        contentType: "text/html",
        bytes: new TextEncoder().encode(html),
      });
      const controlHtml = fixtureText("probe.html")
        .replaceAll("__RECORDER__", recorder.origin)
        .replace(
          "/*__PROBE_CONFIG__*/ null",
          JSON.stringify({ ...config, dispatch: proxy.origin })
        );
      expect(controlHtml.replaceAll(proxy.origin, dispatch.origin)).toBe(html);
      const second = await uploadIssueFile(issue.key, {
        name: "probe.html",
        contentType: "text/html",
        bytes: new TextEncoder().encode(`${controlHtml}\n<!-- permissive control -->`),
      });
      expect(second.artifact.id).toBe(first.artifact.id);
      const frameCookies: { path: string; carriedSession: boolean }[] = [];
      const cookieChecks: Promise<void>[] = [];
      page.on("request", (request) => {
        if (!request.url().startsWith(dispatch.origin) || request.frame() === page.mainFrame())
          return;
        cookieChecks.push(
          request.headerValue("cookie").then((cookie) => {
            frameCookies.push({
              path: new URL(request.url()).pathname,
              carriedSession: cookie?.includes("dsession=") === true,
            });
          })
        );
      });
      await page.goto(filePage(issue.key, first.artifact.slug));
      await page.getByLabel("Version", { exact: true }).click();
      await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
      const iframe = page.locator('iframe[title="probe.html"]');
      await expect(iframe).toHaveAttribute("sandbox", "allow-scripts");
      const frame = page.frameLocator('iframe[title="probe.html"]');
      await expect(frame.locator("#done")).toHaveText("checked");
      expect(await frame.locator("body").evaluate(() => window.origin)).toBe("null");
      await expect(frame.locator("#parent")).toHaveText("blocked");
      await expect(frame.locator("#cookie")).toHaveText(/^(blocked|absent)$/);
      await expect(frame.locator("#storage")).toHaveText(/^(blocked|absent)$/);
      await expect(frame.locator("#indexeddb")).toHaveText("blocked");
      for (const id of ["whoami", "write", "doc-socket", "live-socket"]) {
        await expect(frame.locator(`#${id}`)).toHaveText(/^(blocked|refused|no answer)$/);
      }
      expect(
        (await listIssueArtifacts(issue.key)).some((item) => item.name === "probe-wrote.txt")
      ).toBe(false);
      const reopen = async () => {
        await page.reload();
        await page.getByLabel("Version", { exact: true }).click();
        await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
        await expect(frame.locator("#done")).toHaveText("checked");
      };
      await frame.getByRole("button", { name: "Submit" }).click();
      await sleep(2_000);
      expect(recorder.requests().filter((request) => request.path === "/form")).toHaveLength(0);
      await expect(frame.locator("#done")).toHaveText("checked");
      await reopen();
      const pagesBefore = page.context().pages().length;
      await frame.getByRole("button", { name: "Open tab" }).click();
      await expect(frame.locator("#popup")).toHaveText("blocked");
      expect(page.context().pages()).toHaveLength(pagesBefore);
      await reopen();
      const downloads: string[] = [];
      page.on("download", (download) => downloads.push(download.suggestedFilename()));
      await frame.getByRole("button", { name: "Export" }).click();
      await sleep(2_000);
      expect(downloads).toEqual([]);
      await reopen();
      await frame.getByRole("button", { name: "Dispatch" }).click();
      await expect(frame.locator("#done")).toHaveCount(0);
      expect(
        (await listIssueArtifacts(issue.key)).some((item) => item.name === "probe-wrote.txt")
      ).toBe(false);
      await reopen();
      await frame.getByRole("button", { name: "Send" }).click();
      await expect
        .poll(() => recorder.paths())
        .toEqual(expect.arrayContaining(["/seen", "/image"]));
      await Promise.all(cookieChecks);
      testInfo.annotations.push({
        type: "synthetic-frame-cookie-observation",
        description: JSON.stringify(frameCookies),
      });
      testInfo.annotations.push({
        type: "synthetic-webrtc-udp-packets",
        description: String(packets),
      });
      console.log(
        `sandbox-probe[${testInfo.project.name}] cookie=${JSON.stringify(frameCookies)} udpPackets=${packets}`
      );

      // Only the synthetic second version is relayed without its response sandbox.
      // The positive page and its frame share the real loopback relay origin.
      const pageAddress = `/api/v2/artifacts/${encodeURIComponent(first.artifact.id)}/versions/2/page`;
      proxy.permitVersion(pageAddress);
      const controlPage = await page.context().newPage();
      controlPage.on("console", (message) => {
        if (message.type() === "error" && /websocket|security|connect/i.test(message.text())) {
          socketErrors.push(message.text());
        }
      });
      controlPage.on("websocket", (socket) => {
        socket.on("socketerror", (error) =>
          socketErrors.push(`${new URL(socket.url()).pathname}: ${error}`)
        );
      });
      const selectedResponse = controlPage.waitForResponse(
        (response) => new URL(response.url()).pathname === pageAddress && response.status() === 200
      );
      await controlPage.goto(new URL(filePage(issue.key, first.artifact.slug), proxy.origin).href);
      const selected = await selectedResponse;
      expect(selected.request().resourceType()).toBe("document");
      expect(selected.request().frame().parentFrame()).toBe(controlPage.mainFrame());
      expect(selected.headers()["content-type"]).toMatch(/^text\/html(?:;|$)/);
      expect(selected.headers()["content-disposition"]).toMatch(/^inline(?:;|$)/);
      expect(selected.headers()["content-security-policy"]).toBeUndefined();
      const controlIframe = controlPage.locator('iframe[title="probe.html"]');
      const controlFrame = controlPage.frameLocator('iframe[title="probe.html"]');
      await expect(controlIframe).toHaveAttribute("src", pageAddress);
      const permissiveReload = controlPage.waitForResponse(
        (response) => new URL(response.url()).pathname === pageAddress && response.status() === 200
      );
      await controlIframe.evaluate((element: HTMLIFrameElement) => {
        element.setAttribute(
          "sandbox",
          "allow-scripts allow-same-origin allow-forms allow-popups allow-downloads"
        );
        element.setAttribute("src", element.src);
      });
      const reloaded = await permissiveReload;
      expect(reloaded.headers()["content-disposition"]).toMatch(/^inline(?:;|$)/);
      expect(reloaded.headers()["content-security-policy"]).toBeUndefined();
      await expect(controlFrame.locator("#done")).toHaveText("checked");
      expect(await controlFrame.locator("body").evaluate(() => window.origin)).toBe(proxy.origin);
      for (const id of ["parent", "cookie", "storage", "indexeddb", "write"]) {
        await expect(controlFrame.locator(`#${id}`)).toHaveText("readable");
      }
      await expect.soft(controlFrame.locator("#whoami")).toHaveText("user:alice");
      await expect.soft(controlFrame.locator("#doc-socket")).toHaveText("opened");
      await expect.soft(controlFrame.locator("#live-socket")).toHaveText("opened");
      console.log(
        `permissive-sockets[${testInfo.project.name}] errors=${JSON.stringify(socketErrors)}`
      );
      await expect
        .poll(async () =>
          (await listIssueArtifacts(issue.key)).some((item) => item.name === "probe-wrote.txt")
        )
        .toBe(true);
      const popup = controlPage.waitForEvent("popup");
      await controlFrame.getByRole("button", { name: "Open tab" }).click();
      const opened = await popup;
      await expect(controlFrame.locator("#popup")).toHaveText("opened");
      await opened.close();
      const download = controlPage.waitForEvent("download");
      await controlFrame.getByRole("button", { name: "Export" }).click();
      const saved = await download;
      expect(saved.suggestedFilename()).toBe("synthetic.txt");
      const savedPath = await saved.path();
      if (savedPath === null) throw new Error("the permissive synthetic download has no file");
      expect(await readFile(savedPath, "utf8")).toBe("synthetic");
      await controlFrame.getByRole("button", { name: "Submit" }).click();
      await expect
        .poll(
          () =>
            recorder
              .requests()
              .filter((request) => request.method === "POST" && request.path === "/form").length
        )
        .toBeGreaterThan(0);
    });
  } finally {
    await proxy.stop();
    await recorder.stop();
    await new Promise<void>((resolve) => udp.close(() => resolve()));
  }
});
