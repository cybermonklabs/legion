import { writeFileSync } from "node:fs";
import { launch, marksOf, median, signedIn, tableKeys, watchRows, whenAll } from "./lib.ts";
type Page = any;

const [before, after, out, runsText = "5", latencyText = "0", only] = process.argv.slice(2);
const runs = Number(runsText);
const latency = Number(latencyText);
const servers = { before: before!, after: after! };
const doc = process.env.PROOF_DOC ?? "";

interface Surface { name: string; path: string; keys?: (page: Page) => Promise<string[]>; row?: string; rows?: number; board?: boolean; keysPaths?: string[] }
const pinned = (page: Page) => page.evaluate(() => [...document.querySelectorAll("#rail-pinned-issues li a")].map((link) => link.getAttribute("href")!.replace(/^.*\/issues\//, "")));
const boardKeys = async (page: Page) => {
  const column = page.locator('[data-board-column="backlog"]');
  const total = Number((await column.locator("header").innerText()).match(/(\d+)\s*$/)?.[1]);
  const keys: string[] = [];
  const seen = new Set<string>();
  for (let idle = 0; idle < 40 && seen.size < total; ) {
    const cards = await column.evaluate((node) => [...node.querySelectorAll<HTMLElement>("[data-board-card]")].map((card) => ({ key: card.dataset.boardCard!, top: card.getBoundingClientRect().top })).sort((a, b) => a.top - b.top).map(({ key }) => key));
    const fresh = cards.filter((key) => !seen.has(key));
    for (const key of fresh) { seen.add(key); keys.push(key); }
    idle = fresh.length ? 0 : idle + 1;
    const more = column.getByRole("button", { name: /^Load more/ });
    if (fresh.length === 0 && (await more.count())) await more.click({ timeout: 1_000 }).catch(() => undefined);
    await column.locator("[data-board-card]").last().scrollIntoViewIfNeeded({ timeout: 2_000 }).catch(() => undefined);
    await page.waitForTimeout(fresh.length ? 30 : 150);
  }
  return keys;
};
const all = "9007199254740991";
const surfaces: Surface[] = [
  { name: "project, open", path: "/projects/CORE/issues", keysPaths: [`/projects/CORE/issues?size=${all}&sort=`, `/projects/CORE/issues?size=${all}`] },
  { name: "project, with done", path: "/projects/CORE/issues?nofilter=1", keysPaths: [`/projects/CORE/issues?nofilter=1&size=${all}&sort=`] },
  { name: "done view, filtered", path: "/projects/CORE/issues?view=done&label=docs" },
  { name: "done view, tenth page", path: "/projects/CORE/issues?view=done&page=10" },
  { name: "priority", path: "/priorities/verify", keysPaths: [`/priorities/verify?w.size=${all}`] },
  { name: "repairs, no priority", path: "/priorities?tab=none", keysPaths: [`/priorities?tab=none&n.size=${all}`] },
  { name: "repairs, backlog", path: "/priorities?tab=backlog", keysPaths: [`/priorities?tab=backlog&k.size=${all}`] },
  { name: "pinned issues", path: "/settings", row: "#rail-pinned-issues li", rows: 60, keys: pinned },
  { name: "board", path: "/projects/CORE/issues", row: "[data-board-card]", board: true, keys: boardKeys },
  ...(doc ? [{ name: "document table", path: doc }] : []),
].filter(({ name }) => only === undefined || name.includes(only));

const browser = await launch();
const result: Record<string, any> = {};
for (const surface of surfaces) {
  const entry: any = (result[surface.name] = { first: { before: [], after: [] }, all: { before: [], after: [] } });
  const contexts: any = {};
  for (const [name, base] of Object.entries(servers)) {
    const context = await signedIn(browser, base);
    await watchRows(context, surface.row, surface.rows, surface.board);
    contexts[name] = context;
    const warm = await context.newPage();
    await warm.goto(surface.path);
    await whenAll(warm).catch(() => undefined);
    await warm.close();
  }
  for (let run = 0; run < runs; run += 1) {
    for (const name of run % 2 ? ["after", "before"] : ["before", "after"]) {
      const page = await contexts[name].newPage();
      if (latency > 0) {
        const cdp = await contexts[name].newCDPSession(page);
        await cdp.send("Network.enable");
        await cdp.send("Network.emulateNetworkConditions", { offline: false, latency, downloadThroughput: -1, uploadThroughput: -1 });
      }
      await page.goto(surface.path, { waitUntil: "commit" });
      const marks = await whenAll(page).catch(async () => marksOf(page));
      entry.first[name].push(Math.round(marks.first ?? -1));
      entry.all[name].push(Math.round(marks.all ?? -1));
      await page.close();
    }
  }
  entry.median = Object.fromEntries(["first", "all"].map((mark) => [mark, { before: median(entry[mark].before), after: median(entry[mark].after) }]));
  if (process.env.NOKEYS) { console.log(surface.name, JSON.stringify({ median: entry.median, first: entry.first, all: entry.all })); for (const context of Object.values(contexts) as any[]) await context.close(); writeFileSync(out!, JSON.stringify(result)); continue; }
  const orders: any[] = [];
  for (const path of surface.keysPaths ?? [surface.path]) {
    const keys: any = {};
    const asked: any = {};
    for (const name of ["before", "after"]) {
      const page = await contexts[name].newPage();
      asked[name] = [];
      page.on("request", (request: any) => { const url = new URL(request.url()); if (/\/issues(\?|$)/.test(url.pathname + url.search) && url.pathname.startsWith("/api/")) asked[name].push(url.pathname + url.search.replace(/page_token=[^&]+/, "page_token=…")); });
      await page.goto(path);
      await whenAll(page);
      keys[name] = await (surface.keys ?? tableKeys)(page);
      await page.close();
    }
    const differs = keys.before.findIndex((key: string, place: number) => key !== keys.after[place]);
    orders.push({ path, keys, asked, same: keys.before.length === keys.after.length && differs === -1, differs });
  }
  const other = orders.find(({ same }) => !same);
  const [{ keys, asked }] = orders;
  entry.rows = { before: keys.before.length, after: keys.after.length, same: other === undefined, orders: orders.length, firstDifference: other && { path: other.path, place: other.differs, before: other.keys.before.length, after: other.keys.after.length } };
  const routes = (name: string) => [...new Set(asked[name].map((path: string) => path.split("?")[0]))];
  entry.requests = { before: asked.before.length, after: asked.after.length, routesAfter: routes("after"), routesBefore: routes("before") };
  entry.askedAfter = asked.after;
  entry.keys = keys;
  console.log(surface.name, JSON.stringify({ median: entry.median, rows: entry.rows, requests: entry.requests }));
  for (const context of Object.values(contexts) as any[]) await context.close();
  writeFileSync(out!, JSON.stringify(result));
}
await browser.close();
