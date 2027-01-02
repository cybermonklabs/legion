/** @stack stub A same-origin fake viewer exchanges gzipped project files and history messages with the real project page. */
import { gzipSync } from "node:zlib";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { expect } from "@playwright/test";
import { getEndpoint } from "./fake/endpoint";
import { shellEndpoints } from "./fake/endpoints/shell";
import { project } from "./fake/world";
import { fixtured } from "./stub/fixtures/fixtured";

const file: ArtifactV2 = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "view",
  issue_key: null,
  kind: "file",
  latest_version: 3,
  latest_version_at: "2026-09-10T00:00:00Z",
  latest_version_size: null,
  name: "stack-explorer.example.engine.json.gz",
  primary: false,
  project: "CORE",
  ref_key: "CORE/stack-explorer.example.engine.json.gz",
  session_id: null,
  slug: "stack-explorer.example.engine.json.gz",
  unsettled: null,
  version_count: 1,
};
const source: ArtifactV2 = {
  ...file,
  id: "source",
  name: "stack-explorer.example.engine.source.json.gz",
  latest_version: 4,
  ref_key: "CORE/stack-explorer.example.engine.source.json.gz",
  slug: "stack-explorer.example.engine.source.json.gz",
};
const test = fixtured(
  [
    getEndpoint(
      "/api/v2/projects/{key}/artifacts",
      () => ({ items: [file, source], limit: 200, offset: 0, total: 2 }),
      ["issue", "limit", "offset"]
    ),
    ...shellEndpoints,
    getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
  ],
  { projects: [project({ key: "CORE", name: "Core" })] }
);

const frameMarkup = `<!doctype html>
<title>Fake viewer</title>
<h1 id="stack"></h1>
<output id="view"></output>
<button id="room">Open room</button>
<button id="source">Show source</button>
<output id="code"></output>`;

const frameScript = `
const origin = location.origin;
let generation = 0;
const send = (type, fields = {}) => parent.postMessage({ v: 1, type, ...fields }, origin);
const text = (bytes) => new Response(
  new Blob([bytes]).stream().pipeThrough(new DecompressionStream("gzip"))
).text();
const showView = (hash) => { document.querySelector("#view").textContent = hash; };
addEventListener("message", async ({ origin: from, source, data }) => {
  if (from !== origin || source !== parent || data.v !== 1) return;
  if (data.type === "explorer-data") {
    generation = data.generation;
    document.querySelector("#stack").textContent = JSON.parse(await text(data.bytes)).stack;
    showView(data.hash);
  }
  if (data.type === "explorer-go") {
    generation = data.generation;
    showView(data.hash);
  }
  if (data.type === "explorer-source") {
    document.querySelector("#code").textContent = JSON.parse(await text(data.bytes)).code;
  }
});
document.querySelector("#room").onclick = () => {
  showView("#room=store");
  send("explorer-view", { generation, hash: "#room=store", push: true });
};
document.querySelector("#source").onclick = () => send("explorer-need-source");
send("explorer-ready");
`;
const framePage = `${frameMarkup}<script>${frameScript}</script>`;

test("the explorer fills the project panel and restores its view through the browser history @phone", async ({
  hasTouch,
  page,
}) => {
  const viewport = hasTouch ? { width: 390, height: 844 } : { width: 1280, height: 800 };
  await page.setViewportSize(viewport);
  await page.route("**/explorer.html", (route) =>
    route.fulfill({ body: framePage, contentType: "text/html" })
  );
  await page.route("**/api/v2/artifacts/view/versions/3", (route) =>
    route.fulfill({ body: gzipSync('{"stack":"Example stack"}'), contentType: "application/gzip" })
  );
  let sourceReads = 0;
  await page.route("**/api/v2/artifacts/source/versions/4", (route) => {
    sourceReads += 1;
    return route.fulfill({
      body: gzipSync('{"code":"package example"}'),
      contentType: "application/gzip",
    });
  });

  await page.goto("/projects/CORE/architecture#room=workers");
  const tab = page.getByRole("tab", { name: "Architecture", selected: true });
  await expect(tab).toBeVisible();
  const frame = page.locator('iframe[title="Stack explorer"]');
  const viewer = frame.contentFrame();
  await expect(viewer.getByRole("heading", { name: "Example stack" })).toBeVisible();
  await expect(viewer.getByText("#room=workers")).toBeVisible();
  expect(new URL(page.url()).searchParams.get("repo")).toBe(file.slug);
  await expect(page.getByRole("combobox", { name: "Repository" })).toHaveCount(0);
  expect(sourceReads).toBe(0);

  const box = await frame.boundingBox();
  const tabs = await tab.boundingBox();
  if (box === null || tabs === null) throw new Error("The frame and project tabs must be visible");
  expect(box.y).toBeGreaterThanOrEqual(tabs.y + tabs.height);
  expect(box.y - tabs.y - tabs.height).toBeLessThanOrEqual(12);
  expect(box.y + box.height).toBeCloseTo(viewport.height, 0);
  expect(await page.evaluate(() => document.documentElement.scrollHeight)).toBe(viewport.height);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(viewport.width);

  const openRoom = viewer.getByRole("button", { name: "Open room" });
  if (hasTouch) await openRoom.tap();
  else await openRoom.click();
  await expect(page).toHaveURL(/#room=store$/);
  await page.goBack();
  await expect(viewer.getByText("#room=workers")).toBeVisible();
  await page.goForward();
  await expect(viewer.getByText("#room=store")).toBeVisible();

  const showSource = viewer.getByRole("button", { name: "Show source" });
  if (hasTouch) await showSource.tap();
  else await showSource.click();
  await expect(viewer.getByText("package example")).toBeVisible();
  expect(sourceReads).toBe(1);
});

test("Retry replaces an explorer frame whose entry script never starts", async ({ page }) => {
  await page.clock.install();
  let frames = 0;
  let scriptRequests = 0;
  await page.route("**/explorer-test-entry.js", (route) => {
    scriptRequests++;
    return scriptRequests === 1
      ? route.abort()
      : route.fulfill({ body: frameScript, contentType: "text/javascript" });
  });
  await page.route("**/explorer.html", (route) => {
    frames++;
    return route.fulfill({
      body: `${frameMarkup}<script src="/explorer-test-entry.js"></script>`,
      contentType: "text/html",
    });
  });
  await page.route("**/api/v2/artifacts/view/versions/3", (route) =>
    route.fulfill({ body: gzipSync('{"stack":"Example stack"}'), contentType: "application/gzip" })
  );

  await Promise.all([
    page.waitForRequest("**/explorer-test-entry.js"),
    page.goto("/projects/CORE/architecture"),
  ]);
  const frame = page.locator('iframe[title="Stack explorer"]');
  await expect(frame).toBeVisible();
  await page.clock.fastForward(11_000);
  await expect(
    page.getByRole("alert").getByText("The stack explorer did not respond.", { exact: true })
  ).toBeVisible({ timeout: 2500 });
  await expect(frame).toHaveCount(1, { timeout: 2500 });
  expect(frames).toBe(1);
  expect(scriptRequests).toBe(1);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(frame.contentFrame().getByRole("heading", { name: "Example stack" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(0);
  expect(frames).toBe(2);
  expect(scriptRequests).toBe(2);
});
