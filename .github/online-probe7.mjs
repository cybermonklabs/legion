// Whether a page's fetch that Playwright answers from a route (page.route + route.fulfill) still
// answers while the page holds the fixture's DevTools online conditions, from one session and from
// two. Each line: namespace, scenario, then each step's time (ms) or error, and its result.
import { createServer } from "node:http";
import { chromium } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const server = createServer((req, res) => {
  res.writeHead(200, { "content-type": "text/html" });
  res.end('<title>page</title><script type="module">window.__loaded = true</script>');
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const A = `http://127.0.0.1:${server.address().port}`;
const online = { offline: false, latency: 1, downloadThroughput: -1, uploadThroughput: -1 };
const bounded = (p) =>
  Promise.race([p, new Promise((_, r) => setTimeout(() => r(new Error("bound 15s")), 15_000))]);
const timed = async (body) => {
  const t0 = Date.now();
  try {
    const value = await bounded(body());
    return `${Date.now() - t0}(${value})`;
  } catch (error) {
    return `ERR@${Date.now() - t0}:${JSON.stringify(String(error).split("\n")[0].slice(0, 100))}`;
  }
};
const routedFetch = (page) =>
  page.evaluate(async () => {
    const response = await fetch("/api/v1/dashboard/builds", {
      cache: "no-store",
      headers: { "Dispatch-Web-Build": "/assets/index-abc.js" },
      signal: AbortSignal.timeout(10_000),
    });
    return `${response.status}:${await response.text()}`;
  });

const browser = await chromium.launch();
try {
  for (const sessionsCount of [0, 1, 2]) {
    const context = await browser.newContext();
    const steps = [];
    try {
      const page = await context.newPage();
      for (let index = 0; index < sessionsCount; index += 1) {
        const session = await context.newCDPSession(page);
        await session.send("Network.emulateNetworkConditions", online);
      }
      await page.route("**/api/v1/dashboard/builds", (route) =>
        route.fulfill({ json: { live: ["/assets/index-next.js"], serving: "/assets/index-next.js" } })
      );
      steps.push(["goto", await timed(async () => { await page.goto(`${A}/`); return page.evaluate(() => `${navigator.onLine}`); })]);
      steps.push(["routed-fetch", await timed(() => routedFetch(page))]);
      steps.push(["routed-fetch-2", await timed(() => routedFetch(page))]);
    } finally {
      console.log(`${where} sessions=${sessionsCount}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);
      await bounded(context.close()).catch(() => {});
    }
  }
} finally {
  await bounded(browser.close()).catch(() => {});
  server.close();
  process.exit(0);
}
