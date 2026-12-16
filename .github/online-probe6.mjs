// Whether closing a tab a page opened (same renderer) hands the opener back to the namespace's
// interfaces when each page holds the fixture's DevTools online conditions, and whether sending the
// conditions again restores it. Each line: namespace, scenario, then navigator.onLine readings.
import { createServer } from "node:http";
import { chromium } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const server = createServer((req, res) => {
  res.writeHead(200, { "content-type": "text/html" });
  res.end(`<title>${req.url}</title><a id="open" href="/popup" target="_blank">open</a>`);
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const A = `http://127.0.0.1:${server.address().port}`;
const online = { offline: false, latency: 1, downloadThroughput: -1, uploadThroughput: -1 };
const bounded = (p) =>
  Promise.race([p, new Promise((_, r) => setTimeout(() => r(new Error("bound 15s")), 15_000))]);
const read = async (page) => {
  try {
    return String(await bounded(page.evaluate(() => navigator.onLine)));
  } catch (error) {
    return `ERR:${String(error).split("\n")[0].slice(0, 60)}`;
  }
};

async function scenario(browser, name, body) {
  const context = await browser.newContext();
  const sessions = new Map();
  const apply = async (page) => {
    let session = sessions.get(page);
    if (!session) {
      session = await context.newCDPSession(page);
      sessions.set(page, session);
    }
    await session.send("Network.emulateNetworkConditions", online).catch(() => {});
  };
  context.on("page", (page) => void apply(page));
  const steps = [];
  try {
    const page = await context.newPage();
    await apply(page);
    await page.goto(`${A}/opener`);
    steps.push(["opener", await read(page)]);
    await bounded(body({ page, steps, context, apply }));
  } catch (error) {
    steps.push(["error", String(error).split("\n")[0].slice(0, 100)]);
  } finally {
    console.log(`${where} ${name}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);
    await bounded(context.close()).catch(() => {});
  }
}

const browser = await chromium.launch();
try {
  for (const reapply of [false, true]) {
    await scenario(browser, `popup-close${reapply ? "-reapplied" : ""}`, async ({ page, steps, context, apply }) => {
      const opened = context.waitForEvent("page");
      await page.click("#open", { modifiers: ["ControlOrMeta"] });
      const popup = await opened;
      await popup.waitForLoadState();
      await apply(popup);
      steps.push(["popup", await read(popup)], ["opener-with-popup", await read(page)]);
      await popup.close();
      await new Promise((r) => setTimeout(r, 300));
      steps.push(["opener-after-close", await read(page)]);
      if (reapply) {
        await apply(page);
        steps.push(["opener-reapplied", await read(page)]);
      }
      await page.goto(`${A}/next`);
      steps.push(["opener-next-document", await read(page)]);
    });
  }
} finally {
  await bounded(browser.close()).catch(() => {});
  server.close();
  process.exit(0);
}
