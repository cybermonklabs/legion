import { launch, median, signedIn } from "./lib.ts";
const [before, after, path, runsText = "5"] = process.argv.slice(2);
const browser = await launch();
const bases: [string, string, (url: URL) => boolean][] = [
  ["before", before!, () => false],
  ["after", after!, () => false],
  ["after, parts held", after!, (url) => url.pathname === "/api/v2/issues" && url.searchParams.has("status")],
  ["after, whole held", after!, (url) => url.pathname === "/api/v2/issues" && url.searchParams.get("limit") === "250" && !url.searchParams.has("pinned")],
];
const first: Record<string, number[]> = {};
for (let run = 0; run < Number(runsText); run += 1)
  for (const [name, base, holds] of bases) {
    const context = await signedIn(browser, base);
    const page = await context.newPage();
    const go = Promise.withResolvers<void>();
    await page.route((url) => url.pathname.startsWith("/api/") && holds(url), async (route) => { await go.promise; await route.continue().catch(() => undefined); });
    await page.addInitScript(() => { const look = () => { if (document.querySelector("[data-issue-row]")) (window as any).firstAt = performance.now(); else requestAnimationFrame(look); }; requestAnimationFrame(look); });
    await page.goto(base + path, { waitUntil: "commit" });
    await page.waitForFunction(() => (window as any).firstAt !== undefined, undefined, { timeout: 30_000 });
    (first[name] ??= []).push(Math.round(await page.evaluate(() => (window as any).firstAt)));
    go.resolve();
    await page.waitForTimeout(700);
    await context.close();
  }
for (const [name, times] of Object.entries(first)) console.log(name, median(times), JSON.stringify(times));
await browser.close();
