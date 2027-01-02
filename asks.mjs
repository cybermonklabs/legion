// Production's Done, read only: every read the page makes from the press on the heading Title until 8 s later. ENGINE, WIDTHS.
import { asked, end, open, origin } from "./rigp.mjs";
const ROW = "tr[data-issue-row]";
for (const width of (process.env.WIDTHS ?? "1440").split(",").map(Number)) {
  const { context, errors, page } = await open(width); await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 45_000 }); await page.waitForTimeout(5000);
  const kinds = () => { const n = new Map(); for (const a of asked.splice(0)) { const k = `${a.status} ${a.path.split("?")[0].replace(/[0-9a-f]{8}-[0-9a-f-]{27,}/g, "<id>").replace(/[A-Z]+-\d+/g, "<KEY>")}`; const ids = (a.path.match(/[0-9a-f]{8}-[0-9a-f-]{27,}/g) ?? []).length; const was = n.get(k) ?? [0, 0]; n.set(k, [was[0] + 1, was[1] + ids]); } return [...n].map(([k, [c, ids]]) => `${k} x${c}${ids ? ` naming ${ids} sessions` : ""}`).join("\n     "); };
  console.log(`@@ ${process.env.ENGINE ?? "chromium"} ${width}: opening Done read\n     ${kinds()}`); const t = Date.now(); const first = await page.locator(ROW).first().getAttribute("data-issue-row"); await page.getByRole("button", { name: /^(Sort by )?Title/ }).first().click(); await page.waitForFunction(([row, was]) => { const r = document.querySelector(row); return r && r.dataset.issueRow !== was; }, [ROW, first], { timeout: 30_000 }); const ms = Date.now() - t; await page.waitForTimeout(8000); console.log(`   by Title, first row after ${ms} ms; it read\n     ${kinds()}\n   errors ${errors.length}`); await context.close();
}
await end();
