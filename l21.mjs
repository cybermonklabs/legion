// Point 3: both lines with a Retry leave at once, over standing rows, when the connection comes back. Then a server that refuses include=plan_facts. LABEL, DIST, ENGINE.
import { end, open, origin, ROW } from "./rig2.mjs";
import { dropAll, sayEvent } from "./live.mjs";
const ISSUE = process.env.ISSUE ?? "INFRA-10522";
const focus = (page) => page.evaluate(() => { const a = document.activeElement; return JSON.stringify({ focus: a === document.body ? "NOWHERE (body)" : `${a.tagName} "${(a.getAttribute("aria-label") ?? a.innerText).replace(/\s+/g, " ").slice(0, 50)}"`, lines: [...document.querySelectorAll("button")].filter((b) => /^Retry loading/.test(b.getAttribute("aria-label") ?? b.innerText)).length, rows: document.querySelectorAll("tr[data-issue-row]").length }); });
for (const which of [0, 1]) {
  const { context, errors, page } = await open(1440); let failing = false; let slow = 0;
  await page.route(/\/api\/v[12]\/issues\?.*(status=done|plan_facts)/, async (route) => { if (failing) return route.fulfill({ json: { code: "UNAVAILABLE", error: "no" }, status: 503 }); if (slow) await new Promise((d) => setTimeout(d, slow)); return route.fallback(); });
  await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3000);
  failing = true; console.log(`   I say that ${ISSUE} changed, to ${sayEvent("7", { actor: { id: "a@example.invalid", kind: "user" }, created_at: new Date().toISOString(), id: 7, project: "INFRA", payload: { changes: ["title"], issue: ISSUE, thread_logins: [] }, type: "issue.updated" })}`); const until = Date.now() + 25_000; const retries = page.getByRole("button", { name: /^Retry loading (issues|plans and ratings)$/ }); while (Date.now() < until && (await retries.count()) < 2) { await page.evaluate(() => { document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("focus")); }); await page.waitForTimeout(1000); }
  console.log(`@@ ${process.env.LABEL} focus on line ${which + 1}: both lines up ${await focus(page)}; ${(await page.getByRole("alert").allInnerTexts()).map((t) => t.replace(/\s+/g, " ")).join(" / ")}`);
  if ((await retries.count()) < 2) { console.log("   I COULD NOT GET BOTH LINES"); await context.close(); continue; }
  await retries.nth(which).focus(); console.log(`   I focus ${await focus(page)}`); failing = false; slow = 2500; dropAll(); let was = ""; const t = Date.now();
  while (Date.now() - t < 14_000) { const now = await focus(page); if (now !== was) console.log(`   ${((Date.now() - t) / 1000).toFixed(1)} s ${now}`); was = now; await page.waitForTimeout(40); }
  await page.keyboard.press("Tab"); console.log(`   Tab goes to ${await focus(page)}; errors ${errors.length}`); await context.close();
}
for (const view of process.env.ONLY === "focus" ? [] : ["view=done", "view=done&sort=title"]) {
  const { context, errors, page } = await open(1440); await page.route(/\/api\/v2\/issues\?.*plan_facts/, (route) => route.fulfill({ json: { code: "INVALID_QUERY", error: 'include takes billing_owner_email, steps; "plan_facts" is none of them' }, status: 400 }));
  await page.goto(`${origin}/projects/INFRA/issues?${view}`); await page.waitForTimeout(9000);
  console.log(`@@ ${process.env.LABEL} a server without plan_facts, ${view}: ${await focus(page)}; ${(await page.getByRole("alert").allInnerTexts()).map((t) => t.replace(/\s+/g, " ")).join(" / ")}; tabs ${(await page.getByRole("tab", { name: /^(Open|Done)/ }).allInnerTexts()).join(" | ").replace(/\s+/g, " ")}; errors ${errors.length}`); await context.close();
}
await end();
