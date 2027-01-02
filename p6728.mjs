import { end, open, origin, picture } from "./rigp.mjs";
const { page } = await open(390); await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator("tr[data-issue-row]").first().waitFor({ timeout: 40000 }); await page.waitForTimeout(2500);
await page.getByPlaceholder("Search issues").fill(process.env.KEY); await page.locator(`tr[data-issue-row="${process.env.KEY}"]`).waitFor({ timeout: 40000 }); await page.waitForTimeout(1500);
console.log(await page.locator(`tr[data-issue-row="${process.env.KEY}"]`).evaluate((tr) => { const a = tr.querySelector("[data-issue-link]"); return `${a.textContent} || rows shown ${document.querySelectorAll("tr[data-issue-row]").length}`; })); await picture(page, "p4-webkit-390-one-row"); await end();
