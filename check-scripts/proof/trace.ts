import { launch, signedIn, watchRows, whenAll } from "./lib.ts";
const [base, path, runs = "3"] = process.argv.slice(2);
const browser = await launch();
const context = await signedIn(browser, base!);
await watchRows(context);
await context.addInitScript(() => { (window as any).__long = []; new PerformanceObserver((list) => { for (const e of list.getEntries()) (window as any).__long.push([Math.round(e.startTime), Math.round(e.startTime + e.duration)]); }).observe({ type: "longtask", buffered: true }); });
for (let run = 0; run <= Number(runs); run += 1) {
  const page = await context.newPage();
  await page.goto(path, { waitUntil: "commit" });
  const marks = await whenAll(page);
  await page.waitForTimeout(600);
  const entries = await page.evaluate(() => performance.getEntriesByType("resource").filter((e: any) => /\/api\//.test(e.name)).map((e: any) => ({ path: new URL(e.name).pathname.replace("/api/", "") + new URL(e.name).search.replace(/page_token=.*/, "page_token"), sent: Math.round(e.startTime), out: Math.round(e.requestStart), first: Math.round(e.responseStart), end: Math.round(e.responseEnd), size: e.decodedBodySize, server: e.serverTiming?.map((t: any) => `${t.name}=${Math.round(t.duration)}`).join() })));
  const paint = await page.evaluate(() => performance.getEntriesByType("resource").filter((e: any) => /\.js/.test(e.name)).reduce((last: number, e: any) => Math.max(last, e.responseEnd), 0));
  if (run === Number(runs)) for (const e of entries.sort((a: any, b: any) => a.sent - b.sent)) console.log(String(e.sent).padStart(5), String(e.out).padStart(5), String(e.first).padStart(5), String(e.end).padStart(5), String(e.size).padStart(8), e.server || "", e.path);
  if (run === Number(runs)) console.log("long tasks", JSON.stringify(await page.evaluate(() => (window as any).__long)));
  console.log("run", run, "first", Math.round(marks.first!), "all", Math.round(marks.all!), "last js", Math.round(paint));
  await page.close();
}
await browser.close();
