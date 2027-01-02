// The labels of the issue KEY in Done: before and after the press on "+n". ENGINE, WIDTHS.
import { end, open, origin } from "./rigp.mjs";
const key = process.env.KEY; const E = process.env.ENGINE ?? "chromium"; const flat = (t) => t.replace(/\s+/g, " ").trim();
for (const width of (process.env.WIDTHS ?? "1440,390").split(",").map(Number)) {
  const { context, page } = await open(width); const errors = []; page.on("pageerror", (e) => errors.push(e.message));
  await page.goto(`${origin}/projects/INFRA/issues?view=done&q=${key}`); const row = page.locator(`tr[data-issue-row="${key}"]`); await row.waitFor({ timeout: 45_000 }); await page.waitForTimeout(1500);
  const at = await page.locator('th[data-column="labels"]').evaluate((h) => h.cellIndex); const cell = row.locator("td").nth(at); const before = flat(await cell.innerText());
  const more = cell.getByRole("button").filter({ hasText: /^\+\d+/ }); const n = await more.count(); if (n) { await more.first().click(); await page.waitForTimeout(600); }
  console.log(`@@ ${E} ${width} ${key}: "${before}"; buttons "+n" ${n}; after the press "${flat(await cell.innerText())}"; the tab ${flat(await page.getByRole("tab", { name: /^Done/ }).innerText())}; page errors ${errors.length}`); await context.close();
}
await end();
