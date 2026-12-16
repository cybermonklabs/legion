// Which navigations keep Chromium's DevTools online state, and whether it flips both ways with real
// page loads. Each line: namespace, variant, scenario, then start/after navigator.onLine of each
// document (start = read by an init script as the document began, after = read once loaded).
import { createServer } from "node:http";
import { chromium } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const server = createServer((req, res) => {
  if (req.url?.startsWith("/data")) {
    res.writeHead(200, { "content-type": "application/json" });
    res.end('{"ok":true}');
    return;
  }
  res.writeHead(200, { "content-type": "text/html" });
  res.end(`<title>probe ${req.url}</title><p>${req.url}</p>`);
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const port = server.address().port;
const A = `http://127.0.0.1:${port}`;
const other = `http://localhost:${port}`;

const online = { offline: false, latency: 1, downloadThroughput: -1, uploadThroughput: -1 };
const bounded = (p) =>
  Promise.race([p, new Promise((_, r) => setTimeout(() => r(new Error("bound 15s")), 15_000))]);
const state = async (page) => {
  try {
    return await bounded(page.evaluate(() => `${window.__start}/${navigator.onLine}`));
  } catch (error) {
    return `ERR:${String(error).split("\n")[0].slice(0, 60)}`;
  }
};
const fetchOk = async (page) => {
  try {
    return await bounded(page.evaluate(async () => (await fetch("/data")).ok));
  } catch (error) {
    return `ERR:${String(error).split("\n")[0].slice(0, 60)}`;
  }
};

async function adopt(context, page, variant) {
  const session = await context.newCDPSession(page);
  if (variant === "network-enabled") await session.send("Network.enable");
  const apply = () => session.send("Network.emulateNetworkConditions", online).catch(() => {});
  await apply();
  return apply;
}

async function scenario(browser, variant, name, body, contextOptions = {}) {
  const context = await browser.newContext(contextOptions);
  await context.addInitScript(() => {
    window.__start = navigator.onLine;
  });
  const steps = [];
  try {
    const page = await context.newPage();
    const apply = await adopt(context, page, variant);
    if (variant === "reapply-on-commit") page.on("framenavigated", (f) => f === page.mainFrame() && apply());
    await bounded(body(page, steps, context, apply));
  } catch (error) {
    steps.push(["error", String(error).split("\n")[0].slice(0, 100)]);
  } finally {
    console.log(`${where} ${variant} ${name}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);
    await bounded(context.close()).catch(() => {});
  }
}

const go = async (page, steps, label, url) => {
  await page.goto(url);
  steps.push([label, await state(page)]);
};

const browser = await chromium.launch();
try {
  for (const variant of ["fixture", "network-enabled", "reapply-on-commit"]) {
    await scenario(browser, variant, "same-site", async (page, steps) => {
      await go(page, steps, "A1", `${A}/one`);
      await go(page, steps, "A2", `${A}/two`);
      await go(page, steps, "A2-again", `${A}/two`);
    });
    await scenario(browser, variant, "cross-site", async (page, steps) => {
      await go(page, steps, "A", `${A}/one`);
      await go(page, steps, "localhost", `${other}/one`);
      await go(page, steps, "data", "data:text/html,<title>d</title>");
      await go(page, steps, "A-back", `${A}/one`);
    });
    await scenario(browser, variant, "routed-fake-host", async (page, steps) => {
      await page.route("http://fake.test/**", (route) =>
        route.fulfill({ contentType: "text/html", body: "<title>fake</title>" })
      );
      await go(page, steps, "fake", "http://fake.test/");
      await go(page, steps, "fake2", "http://fake.test/two");
    });
    await scenario(
      browser,
      variant,
      "locale-clock-route-all",
      async (page, steps) => {
        await page.clock.setFixedTime(new Date("2026-10-02T12:00:00Z"));
        await page.route("**/*", (route) => route.continue());
        await go(page, steps, "A1", `${A}/one`);
        await go(page, steps, "A2", `${A}/two`);
      },
      { locale: "en-US", timezoneId: "UTC" }
    );
    await scenario(browser, variant, "both-ways", async (page, steps, context, apply) => {
      await go(page, steps, "A", `${A}/one`);
      steps.push(["fetch", await fetchOk(page)]);
      await context.setOffline(true);
      steps.push(["setOffline(true)", await state(page), ]);
      steps.push(["fetch-offline", await fetchOk(page)]);
      await context.setOffline(false);
      steps.push(["setOffline(false)", await state(page)]);
      await apply();
      steps.push(["reapplied", await state(page)]);
      steps.push(["fetch", await fetchOk(page)]);
      await page.reload();
      steps.push(["reload", await state(page)]);
    });
  }
} finally {
  await bounded(browser.close()).catch(() => {});
  server.close();
  process.exit(0);
}
