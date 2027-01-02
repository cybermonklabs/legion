// Point 14: an agent that is already picked, while names are read: no "0" beside it. LABEL, DIST, ENGINE, SLOW.
import { end, open, origin, ROW } from "./rig2.mjs";
const look = (page) => page.evaluate(() => ({ reading: [...document.querySelectorAll("*")].some((n) => n.children.length === 0 && /Reading the agents/.test(n.textContent)), n: document.querySelectorAll("[role=option]").length, picked: [...document.querySelectorAll("[role=option]")].filter((o) => o.getAttribute("aria-selected") === "true" || o.getAttribute("aria-checked") === "true" || o.querySelector("input:checked,[data-state=checked]")).map((o) => `${o.getAttribute("aria-label")} | ${o.innerText.replace(/\s+/g, " ").trim().slice(0, 70)}`), zero: [...document.querySelectorAll("[role=option]")].filter((o) => /, 0 issues?$|\s0$/.test(`${o.getAttribute("aria-label")}`) || /\s0$/.test(o.innerText.trim())).length }));
for (const view of ["open", "done"]) for (const menu of view === "open" ? ["Created by", "Claimed by"] : ["Created by"]) {
  const { context, errors, page } = await open(1440, undefined); let slow = false; let n = 0;
  await page.route(/\/api\/v[12]\/agents\/states/, async (route) => { if (slow) await new Promise((d) => setTimeout(d, Number(process.env.SLOW ?? 1200) + ++n * 30)); return route.fallback(); });
  const press = async () => { await page.locator(ROW).first().waitFor({ timeout: 40_000 }); const b = page.getByRole("button", { name: new RegExp(`^Filter ${menu}`) }).first(); await b.scrollIntoViewIfNeeded(); await b.click(); };
  console.log(`@@ ${process.env.LABEL} ${view} ${menu}`);
  await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : ""}`); await press();
  const option = page.getByRole("option", { name: /^(?!Nobody|Legion controller).*\d+ issues?$/ }).nth(1); await option.waitFor({ timeout: 40_000 }); console.log(`   I pick: ${await option.getAttribute("aria-label")}`); await option.click(); await page.waitForTimeout(900);
  const url = page.url(); console.log(`   ${url.replace(origin, "").slice(0, 160)}`); slow = true; await page.goto("about:blank"); await page.goto(url); await press();
  const started = Date.now(); let was = ""; while (Date.now() - started < 9000) { const now = JSON.stringify(await look(page)); if (now !== was) console.log(`   ${((Date.now() - started) / 1000).toFixed(1)} s ${now.slice(0, 330)}`); was = now; await page.waitForTimeout(80); }
  console.log(`   errors ${errors.length}`); await context.close();
}
await end();
