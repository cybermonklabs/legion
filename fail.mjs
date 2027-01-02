// Production's list, read only, with reads that fail or wait inside the browser alone. 1: a later read of the projects fails (503) after Done is drawn: do the page and its rows stay? 2: the number on the open tab while the read of a changed search waits, and after it. ENGINE, WIDTHS, WORD.
import { end, open, origin, picture } from "./rigp.mjs";
const ROW = "tr[data-issue-row]"; const word = process.env.WORD ?? "architect";
const state = (page) => page.evaluate((row) => ({ rows: document.querySelectorAll(row).length, tabs: [...document.querySelectorAll("[role=tab]")].map((n) => n.innerText.replace(/\s+/g, " ").trim()).filter((t) => /^(Open|Done)/.test(t)).join(" | "), says: [...new Set([...document.querySelectorAll("main [role=alert], main [role=status], main p")].map((n) => n.innerText?.trim().replace(/\s+/g, " ") ?? "").filter((t) => /could not|not found|failed|retry/i.test(t)))].map((t) => t.slice(0, 120)) }), ROW);
for (const width of (process.env.WIDTHS ?? "1440,390").split(",").map(Number)) {
  const { context, errors, page } = await open(width); const tag = `@@ ${process.env.ENGINE ?? "chromium"} ${width}`;
  let broken = false; let failed = 0; let hold = false; let waiting = [];
  await page.route(/\/api\/v1\/projects(\?|$)/, (route) => { if (!broken) return route.fallback(); failed += 1; return route.fulfill({ json: { code: "UNAVAILABLE", error: "not now" }, status: 503 }); });
  await page.route(/\/api\/v[12]\/issues\?/, (route) => { if (!hold) return route.fallback(); waiting.push(route); });
  const follow = async (ms) => { const seen = []; const from = Date.now(); while (Date.now() - from < ms) { const now = JSON.stringify(await state(page)); if (seen.at(-1)?.[1] !== now) seen.push([((Date.now() - from) / 1000).toFixed(1), now]); await page.waitForTimeout(120); } return seen.map(([at, now]) => `\n     ${at} s ${now}`).join(""); };
  await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(2000);
  console.log(`${tag} Done as loaded: ${JSON.stringify(await state(page))}`);
  await page.waitForTimeout(32_000); broken = true; await page.evaluate(() => { document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("focus")); });
  const after = await follow(15_000); console.log(`${tag} a later read of the projects fails, ${failed} answers of 503:${after}`); await picture(page, `fail-${process.env.ENGINE}-${width}`); broken = false;
  for (const view of ["done", "open"]) {
    await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : ""}`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(2500);
    console.log(`${tag} ${view}, before the search: ${JSON.stringify(await state(page))}`);
    for (const text of [word, ""]) { hold = true; waiting = []; await page.getByPlaceholder("Search issues").fill(text); const held = await follow(3500); const n = waiting.length; hold = false; for (const r of waiting) await r.fallback(); const then = await follow(5000); console.log(`${tag} ${view}, search ${text ? "typed" : "cleared"}, ${n} reads held:${held}\n   and let go:${then}`); }
  }
  console.log(`${tag} page errors ${errors.length} ${[...new Set(errors)].map((e) => e.slice(0, 120)).join(" || ")}`); await context.close();
}
await end();
