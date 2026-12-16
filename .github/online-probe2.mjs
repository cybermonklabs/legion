// Which mechanism sets each browser's navigator.onLine both ways, in the network namespace this runs
// in. Each line names the namespace, the browser, the mechanism and what the page read after each
// step, with the online/offline events the page heard.
import { chromium, firefox, webkit } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const url = "data:text/html,<title>probe</title>";
const init = () => {
  window.__events = [];
  window.__startOnLine = navigator.onLine;
  addEventListener("online", () => window.__events.push("online"));
  addEventListener("offline", () => window.__events.push("offline"));
};
const read = async (page) =>
  page.evaluate(() => `${navigator.onLine}${window.__events.length ? `[${window.__events.join(",")}]` : ""}`);
const start = async (page) => page.evaluate(() => String(window.__startOnLine));
const say = (name, mechanism, steps) =>
  console.log(`${where} ${name} ${mechanism}: ${steps.map(([k, v]) => `${k}=${v}`).join(" ")}`);

async function withContext(browser, body) {
  const context = await browser.newContext();
  await context.addInitScript(init);
  try {
    await body(context);
  } finally {
    await context.close();
  }
}

async function cdpCase(browser, mechanism, send) {
  await withContext(browser, async (context) => {
    const page = await context.newPage();
    await page.goto(url);
    const steps = [["start", await start(page)]];
    const session = await context.newCDPSession(page);
    try {
      await send(session, false);
    } catch (error) {
      steps.push(["error", JSON.stringify(String(error).split("\n")[0])]);
      say("chromium", mechanism, steps);
      return;
    }
    steps.push(["online-override", await read(page)]);
    await page.reload();
    steps.push(["after-reload", `${await start(page)}/${await read(page)}`]);
    const other = await context.newPage();
    await other.goto(url);
    steps.push(["new-page-start", await start(other)]);
    await context.setOffline(true);
    steps.push(["setOffline(true)", await read(page)]);
    await context.setOffline(false);
    steps.push(["setOffline(false)", await read(page)]);
    await send(session, false);
    steps.push(["override-again", await read(page)]);
    try {
      await send(session, true);
      steps.push(["offline-override", await read(page)]);
      await send(session, false);
      steps.push(["online-override-2", await read(page)]);
    } catch (error) {
      steps.push(["offline-error", JSON.stringify(String(error).split("\n")[0])]);
    }
    say("chromium", mechanism, steps);
  });
}

async function plainCase(name, browser, mechanism) {
  await withContext(browser, async (context) => {
    const page = await context.newPage();
    await page.goto(url);
    const steps = [["start", await start(page)]];
    await context.setOffline(true);
    steps.push(["setOffline(true)", await read(page)]);
    await context.setOffline(false);
    steps.push(["setOffline(false)", await read(page)]);
    await page.reload();
    steps.push(["after-reload", await start(page)]);
    say(name, mechanism, steps);
  });
}

const base = { GIO_USE_NETWORK_MONITOR: "base" };
for (const [name, type] of [["chromium", chromium], ["firefox", firefox], ["webkit", webkit]]) {
  for (const [mechanism, env] of [["plain", undefined], ["GIO_USE_NETWORK_MONITOR=base", base]]) {
    let browser;
    try {
      browser = await type.launch(env ? { env: { ...process.env, ...env } } : {});
    } catch (error) {
      console.log(`${where} ${name} ${mechanism}: launch failed: ${String(error).split("\n")[0]}`);
      continue;
    }
    try {
      await plainCase(name, browser, mechanism);
      if (name === "chromium" && !env) {
        await cdpCase(browser, "Network.overrideNetworkState", (session, offline) =>
          session.send("Network.overrideNetworkState", {
            offline,
            latency: 0,
            downloadThroughput: -1,
            uploadThroughput: -1,
          })
        );
        await cdpCase(browser, "emulateNetworkConditions(throughput=1e12)", (session, offline) =>
          session.send("Network.emulateNetworkConditions", {
            offline,
            latency: 0,
            downloadThroughput: 1e12,
            uploadThroughput: 1e12,
          })
        );
        await cdpCase(browser, "emulateNetworkConditions(latency=1)", (session, offline) =>
          session.send("Network.emulateNetworkConditions", {
            offline,
            latency: 1,
            downloadThroughput: -1,
            uploadThroughput: -1,
          })
        );
      }
    } catch (error) {
      console.log(`${where} ${name} ${mechanism}: probe failed: ${String(error).split("\n")[0]}`);
    } finally {
      await browser.close();
    }
  }
}
