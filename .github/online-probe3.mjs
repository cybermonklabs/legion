// Whether Chromium still loads pages over HTTP under each DevTools network condition that holds
// it online. Probe v2 read navigator.onLine on data: URLs only, which the network throttle never
// sees. Each line names the namespace, the condition, and per step the time it took (ms) or its
// error, with navigator.onLine where the step reads it.
import { createServer } from "node:http";
import { chromium } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const big = Buffer.alloc(4 * 1024 * 1024, 97);
const server = createServer((req, res) => {
  if (req.url === "/app.js") {
    res.writeHead(200, { "content-type": "text/javascript" });
    res.end("window.__app = navigator.onLine;");
    return;
  }
  if (req.url === "/big") {
    res.writeHead(200, { "content-type": "application/octet-stream" });
    res.end(big);
    return;
  }
  if (req.url === "/post" && req.method === "POST") {
    let n = 0;
    req.on("data", (chunk) => {
      n += chunk.length;
    });
    req.on("end", () => {
      res.writeHead(200, { "content-type": "text/plain" });
      res.end(String(n));
    });
    return;
  }
  res.writeHead(200, { "content-type": "text/html" });
  res.end('<title>probe</title><script src="/app.js"></script>');
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
const conditions = {
  none: undefined,
  "latency=1": { offline: false, latency: 1, downloadThroughput: -1, uploadThroughput: -1 },
  "throughput=1e8": { offline: false, latency: 0, downloadThroughput: 1e8, uploadThroughput: 1e8 },
  "throughput=1e9": { offline: false, latency: 0, downloadThroughput: 1e9, uploadThroughput: 1e9 },
  "throughput=1e12": { offline: false, latency: 0, downloadThroughput: 1e12, uploadThroughput: 1e12 },
};

/** Every step ends within 20 s, so a request that never finishes is a line, not a hung probe. */
const bounded = (promise) =>
  Promise.race([
    promise,
    new Promise((_, reject) => setTimeout(() => reject(new Error("step bound 20s")), 20_000)),
  ]);

const timed = async (body) => {
  const t0 = Date.now();
  try {
    const value = await bounded(body());
    return `${Date.now() - t0}${value === undefined ? "" : `(${value})`}`;
  } catch (error) {
    return `ERR@${Date.now() - t0}:${JSON.stringify(String(error).split("\n")[0].slice(0, 120))}`;
  }
};
const browser = await chromium.launch();
try {
  for (const [name, sent] of Object.entries(conditions)) {
    const context = await browser.newContext();
    const steps = [];
    try {
      const page = await context.newPage();
      if (sent) await (await context.newCDPSession(page)).send("Network.emulateNetworkConditions", sent);
      steps.push([
        "goto",
        await timed(async () => {
          await page.goto(`${origin}/`, { timeout: 20_000 });
          return page.evaluate(() => `${navigator.onLine}/${window.__app}`);
        }),
      ]);
      steps.push([
        "fetch-4MB",
        await timed(() =>
          page.evaluate(async () => (await (await fetch("/big")).arrayBuffer()).byteLength)
        ),
      ]);
      steps.push([
        "post-1MB",
        await timed(() =>
          page.evaluate(async () => (await (await fetch("/post", { method: "POST", body: "x".repeat(1 << 20) })).text()))
        ),
      ]);
      steps.push([
        "reload",
        await timed(async () => {
          await page.reload({ timeout: 20_000 });
          return page.evaluate(() => String(navigator.onLine));
        }),
      ]);
      steps.push([
        "20-gotos",
        await timed(async () => {
          for (let i = 0; i < 20; i += 1) await page.goto(`${origin}/?${i}`, { timeout: 20_000 });
        }),
      ]);
    } finally {
      console.log(`${where} chromium ${name}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);
      await bounded(context.close()).catch((error) => console.log(`${where} chromium ${name}: close ${String(error)}`));
    }
  }
} finally {
  await bounded(browser.close()).catch(() => {});
  server.close();
  process.exit(0);
}
