// What each browser says navigator.onLine is in the network namespace this runs in, and what
// Playwright's offline emulation and Chromium's network-conditions override make of it.
import { chromium, firefox, webkit } from "@playwright/test";

const where = process.argv[2] ?? "unnamed";
const page = "data:text/html,<title>probe</title>";

async function online(p) {
  return p.evaluate(() => navigator.onLine);
}

for (const [name, type] of [["chromium", chromium], ["firefox", firefox], ["webkit", webkit]]) {
  let browser;
  try {
    browser = await type.launch();
  } catch (error) {
    console.log(`${where} ${name}: launch failed: ${String(error).split("\n")[0]}`);
    continue;
  }
  try {
    const context = await browser.newContext();
    const p = await context.newPage();
    await p.goto(page);
    const base = await online(p);
    await context.setOffline(true);
    const off = await online(p);
    await context.setOffline(false);
    const back = await online(p);
    let cdp = "-";
    let cdpReload = "-";
    let cdpNewPage = "-";
    if (name === "chromium") {
      const session = await context.newCDPSession(p);
      await session.send("Network.enable");
      await session.send("Network.emulateNetworkConditions", {
        offline: false,
        latency: 0,
        downloadThroughput: -1,
        uploadThroughput: -1,
        connectionType: "ethernet",
      });
      cdp = await online(p);
      await p.reload();
      cdpReload = await online(p);
      const other = await context.newPage();
      await other.goto(page);
      cdpNewPage = await online(other);
    }
    console.log(
      `${where} ${name}: plain=${base} setOffline(true)=${off} setOffline(false)=${back} ` +
        `cdp-ethernet=${cdp} cdp-after-reload=${cdpReload} cdp-new-page=${cdpNewPage}`
    );
  } catch (error) {
    console.log(`${where} ${name}: probe failed: ${String(error).split("\n")[0]}`);
  } finally {
    await browser.close();
  }
}
