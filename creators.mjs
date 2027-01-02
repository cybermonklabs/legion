// How long Done's menu of creators takes to open, and how long the page stands still. LABEL, ENGINE, VIEW.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const width = Number(process.env.WIDTH ?? 1440);
for (const [view, name] of [["list", "Created by"], ["done", "Labels"], ["done", "Created by"], ["done", "Created by"]]) {
  const { context, page } = await open(width, undefined);
  page.setDefaultTimeout(60_000);
  await page.goto(`${origin}/projects/INFRA/issues?view=${view}`);
  await page.locator(ROW).first().waitFor({ timeout: 50_000 }); await page.waitForTimeout(Number(process.env.SETTLE ?? 9000));
  await page.evaluate(() => { window.gaps = []; let last = performance.now(); const tick = () => { const now = performance.now(); if (now - last > 200) window.gaps.push(Math.round(now - last)); last = now; setTimeout(tick, 20); }; tick(); });
  const b = page.locator("thead button").filter({ hasNotText: /zzz/ }).and(page.getByRole("button", { name: new RegExp(`^Filter ${name}`) })).first();
  await b.scrollIntoViewIfNeeded(); const t = Date.now();
  await b.evaluate((n) => { window.t0 = performance.now(); setTimeout(() => n.click(), 0); });
  await page.waitForFunction(() => document.querySelectorAll('[role=option]').length > 0, undefined, { timeout: 60_000 });
  const n = await page.evaluate(() => new Promise((d) => requestAnimationFrame(() => requestAnimationFrame(() => d([document.querySelectorAll("[role=option]").length, Math.round(performance.now() - window.t0)])))));
  await page.waitForTimeout(1500);
  const key = Date.now(); await page.keyboard.type("leg"); await page.evaluate(() => new Promise((d) => requestAnimationFrame(() => requestAnimationFrame(d)))); const typed = Date.now() - key;
  const esc = Date.now(); await page.keyboard.press("Escape"); await page.evaluate(() => new Promise((d) => requestAnimationFrame(() => requestAnimationFrame(d))));
  console.log(`@@ ${process.env.LABEL} ${view} ${name} ${width}: ${n[0]} choices, drawn ${n[1]} ms after the press (${Date.now() - t - 1500} ms in all), three letters ${typed} ms, Escape ${Date.now() - esc} ms, page stood still ${await page.evaluate(() => window.gaps.join("+"))} ms`);
  await context.close();
}
await end();
