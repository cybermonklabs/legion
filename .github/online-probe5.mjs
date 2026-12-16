// What the rows that failed the start check do to a page beside the fixture's own DevTools session,
// and whether Chromium keeps the online state through it. Each line: namespace, variant, scenario,
// then per step start/after navigator.onLine of the document then current.
import { createServer } from "node:http";
import { chromium } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const server = createServer((req, res) => {
  res.writeHead(200, { "content-type": "text/html" });
  res.end(`<title>probe ${req.url}</title><p>${req.url}</p>`);
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const A = `http://127.0.0.1:${server.address().port}`;

const online = { offline: false, latency: 1, downloadThroughput: -1, uploadThroughput: -1 };
const zero = { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: -1 };
const bounded = (p) =>
  Promise.race([p, new Promise((_, r) => setTimeout(() => r(new Error("bound 15s")), 15_000))]);
const state = async (page) => {
  try {
    return await bounded(page.evaluate(() => `${window.__start}/${navigator.onLine}`));
  } catch (error) {
    return `ERR:${String(error).split("\n")[0].slice(0, 60)}`;
  }
};

async function adopt(context, page, variant) {
  const session = await context.newCDPSession(page);
  if (variant === "network-enabled") await session.send("Network.enable");
  await session.send("Network.emulateNetworkConditions", online);
}

async function scenario(browser, variant, name, body) {
  const context = await browser.newContext();
  await context.addInitScript(() => {
    window.__start = navigator.onLine;
  });
  const steps = [];
  try {
    const page = await context.newPage();
    await adopt(context, page, variant);
    await page.goto(`${A}/one`);
    steps.push(["A", await state(page)]);
    await bounded(body({ page, steps, context, variant }));
  } catch (error) {
    steps.push(["error", String(error).split("\n")[0].slice(0, 100)]);
  } finally {
    console.log(`${where} ${variant} ${name}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);
    await bounded(context.close()).catch(() => {});
  }
}

const browser = await chromium.launch();
try {
  for (const variant of ["fixture", "network-enabled"]) {
    await scenario(browser, variant, "two-pages", async ({ page, steps, context, variant }) => {
      const peer = await context.newPage();
      await adopt(context, peer, variant);
      await peer.goto(`${A}/peer`);
      steps.push(["peer", await state(peer)], ["page", await state(page)]);
      await page.goto(`${A}/two`);
      steps.push(["page-two", await state(page)]);
      await peer.close();
      steps.push(["page-after-peer-closed", await state(page)]);
      await page.goto(`${A}/three`);
      steps.push(["page-three", await state(page)]);
    });
    await scenario(browser, variant, "other-session-detach", async ({ page, steps, context }) => {
      const cpu = await context.newCDPSession(page);
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 4 });
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
      steps.push(["after-detach", await state(page)]);
      await page.goto(`${A}/two`);
      steps.push(["goto", await state(page)]);
    });
    await scenario(browser, variant, "font-sizes", async ({ page, steps, context }) => {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: 20 } });
      steps.push(["fonts", await state(page)]);
      await page.goto(`${A}/two`);
      steps.push(["goto", await state(page)]);
    });
    await scenario(browser, variant, "clock-install", async ({ page, steps }) => {
      await page.clock.install();
      await page.goto(`${A}/two`);
      steps.push(["goto", await state(page)]);
    });
    await scenario(browser, variant, "other-session-network-enable", async ({ page, steps, context }) => {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Network.enable");
      await cdp.send("Page.enable");
      await page.goto(`${A}/two`);
      steps.push(["goto", await state(page)]);
    });
    await scenario(browser, variant, "other-session-zero-conditions", async ({ page, steps, context }) => {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Network.emulateNetworkConditions", { ...zero, uploadThroughput: 1000 });
      steps.push(["throttled", await state(page)]);
      await cdp.send("Network.emulateNetworkConditions", zero);
      steps.push(["zeroed", await state(page)]);
      await page.goto(`${A}/two`);
      steps.push(["goto", await state(page)]);
    });
  }
} finally {
  await bounded(browser.close()).catch(() => {});
  server.close();
  process.exit(0);
}
