// Point 9 with main's shared Retry: an empty Done whose projects could not be read. 503: a Retry that reads the projects too, shows that it reads, and keeps the focus. 4xx: no Retry; a later read brings Done back. LABEL, DIST, ENGINE.
import { dropAll } from "./live.mjs";
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const says = (page) => page.evaluate((row) => {
  const a = document.activeElement; const panel = document.querySelector("[data-testid=issues-table-scroll]");
  const buttons = [...document.querySelectorAll("main button")].filter((b) => /Retry/.test(`${b.innerText}${b.getAttribute("aria-label") ?? ""}`));
  return { lines: [...new Set([...document.querySelectorAll("main [role=alert]")].map((n) => n.innerText.replace(/\s+/g, " ").trim()))], retry: buttons.map((b) => `${b.getAttribute("aria-label") ?? b.innerText}${b.getAttribute("aria-busy") === "true" ? " (reading)" : ""}`), focus: a === document.body ? "NOWHERE" : `${a.tagName} ${(a.getAttribute("aria-label") ?? a.innerText).replace(/\s+/g, " ").slice(0, 32)}`, rows: document.querySelectorAll(row).length, empty: (panel?.innerText ?? "").replace(/\s+/g, " ").match(/No [^.]*issues?[^.]*\.?/i)?.[0] ?? "", loading: [...document.querySelectorAll("main [role=status], main [aria-label*=oading]")].map((n) => n.getAttribute("aria-label") ?? n.innerText.trim()).filter(Boolean).slice(0, 2).join("|") };
}, ROW);
for (const [name, status] of [["an outage", 503], ["a refusal", 400], ["a refusal", 403]]) {
  const { context, errors, page } = await open(1440); let broken = false; let slow = 0; let projects = 0; let done = 0;
  await page.route(/\/api\/v[12]\/issues\?.*status=done/, (route) => { done += 1; return route.request().url().includes("/v2/") ? route.fulfill({ json: { items: [], limit: 50, offset: 0, total: 0 } }) : route.fulfill({ json: [] }); });
  await page.route(/\/api\/v[12]\/projects(\?|$)/, async (route) => { projects += 1; const bad = broken; if (slow) await new Promise((d) => setTimeout(d, slow)); return bad ? route.fulfill({ json: { code: status === 503 ? "UNAVAILABLE" : status === 403 ? "FORBIDDEN" : "INVALID_QUERY", error: "not now" }, status }) : route.fallback(); });
  const t0 = Date.now(); let was = ""; const watch = async (ms) => { const until = Date.now() + ms; do { const now = JSON.stringify(await says(page)); if (now !== was) { console.log(`   ${((Date.now() - t0) / 1000).toFixed(1)} s ${now}; reads: projects ${projects}, done ${done}`); was = now; } await page.waitForTimeout(60); } while (Date.now() < until); };
  await page.goto(`${origin}/projects/INFRA/issues`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(1500); broken = true;
  console.log(`@@ ${process.env.LABEL} ${status}, ${name}`); await page.getByRole("tab", { name: /^Done/ }).click(); await watch(14_000); await picture(page, `l9n-${process.env.LABEL}-${status}-broken`);
  const retry = page.locator("main button", { hasText: "Retry" });
  if (await retry.count()) {
    slow = 1800; const before = projects; await retry.first().focus(); await page.keyboard.press("Enter"); console.log("   -- Enter on Retry, the reads still fail and take 1.8 s"); await watch(8000); console.log(`   -- that press read the projects ${projects - before} times`);
    broken = false; const again = projects; if (await retry.count()) { await retry.first().focus(); await page.keyboard.press("Enter"); } console.log("   -- Enter on Retry, the reads work"); await watch(7000); console.log(`   -- that press read the projects ${projects - again} times`);
  } else {
    console.log("   NO RETRY IN THE LIST"); broken = false; await watch(3000);
    await page.evaluate(() => { document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("focus")); }); console.log("   -- the reads work again, and the reader comes back to the tab"); await watch(5000);
    dropAll(); console.log("   -- the live connection comes back"); await watch(12_000);
  }
  await picture(page, `l9n-${process.env.LABEL}-${status}-after`); console.log(`   errors ${errors.length} ${[...new Set(errors)].slice(0, 2).map((e) => e.slice(0, 120)).join(" / ")}`); await context.close();
}
await end();
