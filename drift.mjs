// Production's Open, read only: what the page reads after a search is typed, and when the number on the tab changes; then the same with those reads held. ENGINE, WORD.
import { end, open, origin } from "./rigp.mjs";
const ROW = "tr[data-issue-row]"; const word = process.env.WORD ?? "architect";
for (const held of [false, true]) {
  const { context, page } = await open(1440); let typed = 0; let list = [];
  await page.route(/\/api\//, async (route) => { const u = new URL(route.request().url()); if (typed) { list.push(`${((Date.now() - typed) / 1000).toFixed(1)} s ${u.pathname.replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, "<id>").replace(/[A-Z]+-\d+/g, "<key>")} (${u.search.length} letters asked)`); if (held) return; } return route.fallback(); });
  await page.goto(`${origin}/projects/INFRA/issues`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(4000);
  const tab = () => page.evaluate(() => [...document.querySelectorAll("[role=tab]")].map((n) => n.innerText.replace(/\s+/g, " ").trim()).find((t) => /^Open/.test(t)));
  typed = Date.now(); await page.getByPlaceholder("Search issues").fill(word); let was = ""; const seen = []; while (Date.now() - typed < 7000) { const now = await tab(); if (now !== was) { seen.push(`${((Date.now() - typed) / 1000).toFixed(1)} s ${now}`); was = now; } await page.waitForTimeout(60); }
  console.log(`@@ reads after the search ${held ? "held" : "answered"}: the tab ${seen.join("; ")}\n   ${list.length} reads: ${[...new Set(list)].slice(0, 12).join("\n      ")}`); await context.close();
}
await end();
