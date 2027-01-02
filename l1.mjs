// Points 1 and 3: the facts with two builds serving and with the builds' read failing; where the focus stands when both lines with Retry leave. LABEL, DIST, ENGINE.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const facts = (page) => page.evaluate((row) => { const names = [...document.querySelectorAll("thead tr:last-child th")].map((th) => th.innerText.trim().split("\n")[0]); const at = names.indexOf("Attempts"); const all = [...document.querySelectorAll(row)]; return { rows: all.length, withFacts: all.filter((r) => /\d/.test(r.querySelectorAll(":scope > td, :scope > th")[at]?.innerText ?? "")).length, says: [...new Set([...document.querySelectorAll("main [role=alert], main p, main [role=status]")].map((n) => n.innerText.trim().replace(/\s+/g, " ")).filter((t) => /Could not|Loading/.test(t)))] }; }, ROW);
for (const [name, answer] of process.env.ONLY === "focus" ? [] : [["one build", null], ["two builds serve", { json: { items: [{ entry: "/assets/index-a.js", serving: true }, { entry: "/assets/index-b.js", serving: true }], limit: 50, offset: 0, total: 2 } }], ["the builds cannot be read", { json: { code: "UNAVAILABLE", error: "no" }, status: 503 }]]) {
  for (const address of ["view=done", "view=done&sort=title"]) {
    const { context, errors, page } = await open(1440, process.env.CLOCK); if (answer) await page.route(/\/api\/v2\/dashboard-builds/, (route) => route.fulfill(answer));
    await page.goto(`${origin}/projects/INFRA/issues?${address}`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(4000);
    console.log(`@@ ${process.env.LABEL} ${name}, ${address}: ${JSON.stringify(await facts(page))}; errors ${errors.length}`); await context.close();
  }
}
for (const width of [1440, 390]) {
  const { context, errors, page } = await open(width, process.env.CLOCK); let broken = false;
  await page.route(/\/api\/v[12]\/issues\?.*(status=done|plan_facts)/, (route) => (broken && !route.request().url().includes("limit=1&") ? route.fulfill({ json: { code: "UNAVAILABLE", error: "no" }, status: 503 }) : route.fallback()));
  await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3000); broken = true;
  await page.getByRole("button", { name: /^Next/ }).first().click(); await page.waitForTimeout(1500);
  const where = () => page.evaluate(() => { const a = document.activeElement; return `${a.tagName}${a.getAttribute("aria-label") ? ` "${a.getAttribute("aria-label")}"` : ""} ${a === document.body ? "LOST" : a.innerText?.trim().slice(0, 20).replace(/\s+/g, " ")}`; });
  await page.waitForTimeout(9000); const retry = page.locator("main button", { hasText: "Retry" }); console.log(`@@ ${process.env.LABEL} focus ${width}: lines with Retry ${await retry.count()}, ${JSON.stringify((await facts(page)).says)}`);
  if (await retry.count()) { await retry.first().focus(); await page.keyboard.press("Enter"); await page.waitForTimeout(9000); console.log(`   after a Retry that fails again: ${await where()}, lines ${await retry.count()}`); broken = false; if (await retry.count()) { await retry.first().focus(); await page.keyboard.press("Enter"); } await page.waitForTimeout(4000); console.log(`   after a Retry that works: ${await where()}, lines ${await retry.count()}, ${JSON.stringify(await facts(page))}`); }
  console.log(`   errors ${errors.length}`); await context.close();
}
await end();
