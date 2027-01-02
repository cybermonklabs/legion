// From INFRA to a project the page has not read yet, with slow answers: which numbers do the tabs show meanwhile? LABEL, DIST, ENGINE, OTHER.
import { end, open, origin, ROW } from "./rig2.mjs";
const OTHER = process.env.OTHER;
for (const back of [false, true]) for (const view of ["", "?view=done"]) {
  const { context, errors, page } = await open(1440); const tabs = () => page.evaluate(() => `${location.pathname.split("/")[2]}: ${[...document.querySelectorAll("[role=tab]")].map((n) => n.innerText.replace(/\s+/g, " ").trim()).filter((s) => /^(Open|Done)/.test(s)).join(" | ")} (rows ${[...new Set([...document.querySelectorAll("tr[data-issue-row]")].map((n) => n.dataset.issueRow.split("-")[0]))].join("+") || "none"})`);
  const go = (key, v) => page.evaluate((to) => { history.pushState({}, "", to); dispatchEvent(new PopStateEvent("popstate", { state: {} })); }, `/projects/${key}/issues${v}`);
  if (back) { await page.goto(`${origin}/projects/${OTHER}/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3000); await go("INFRA", ""); } else await page.goto(`${origin}/projects/INFRA/issues`);
  await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(5000);
  console.log(`@@ ${process.env.LABEL} ${back ? "Done of the other project seen before, then" : "never seen, then"} ${view || "open"}: ${await tabs()}`);
  await page.route(/\/api\/v[12]\/(issues\?|projects\/[A-Z]+\/issues)/, async (route) => { await new Promise((d) => setTimeout(d, 2500)); return route.fallback(); });
  await go(OTHER, view); let was = ""; const t = Date.now(); while (Date.now() - t < 7000) { const now = await tabs(); if (now !== was) console.log(`   ${((Date.now() - t) / 1000).toFixed(2)} s ${now}`); was = now; await page.waitForTimeout(25); }
  console.log(`   errors ${errors.length}`); await context.close();
}
await end();
