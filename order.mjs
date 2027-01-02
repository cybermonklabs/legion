// Production's Done by Title, read only: the drawn keys of the first pages against the titles of the page's own answer. ENGINE, PAGES, WIDTHS. Writes order-<width>.json.
import { writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { end, open, origin, read } from "./rigp.mjs";
const { sortingFns } = createRequire(`${process.env.PW_ROOT}/web/package.json`)("@tanstack/react-table");
const ROW = "tr[data-issue-row]";
for (const width of (process.env.WIDTHS ?? "1440,390").split(",").map(Number)) {
  const { context, errors, page } = await open(width); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 60_000 }); await page.waitForTimeout(3000); const pages = []; const items = JSON.parse(await read("/api/v1/issues?project=INFRA&status=done"));
  for (let n = 0; n < Number(process.env.PAGES ?? 3); n += 1) {
    const keys = []; let foot = false; for (let y = 0; y < 5600; y += 320) { for (const k of await page.locator(ROW).evaluateAll((all) => all.map((r) => r.dataset.issueRow))) if (!keys.includes(k)) keys.push(k); if (foot) break; foot = await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (b && !(/auto|scroll/.test(getComputedStyle(b).overflowY) && b.scrollHeight > b.clientHeight + 1)) b = b.parentElement; b ??= document.scrollingElement; b.scrollTop = top; return b.scrollTop < top - 1; }, [ROW, y + 320]); await page.waitForTimeout(110); }
    pages.push(keys); const first = keys[0]; await page.getByRole("button", { name: /^Next/ }).first().click(); await page.waitForFunction(([row, was]) => { const t = document.querySelector(row); return t && t.dataset.issueRow !== was; }, [ROW, first], { timeout: 30_000 }); await page.waitForTimeout(1500);
  }
  const list = Array.isArray(items) ? items : items.items ?? items.issues; const title = new Map(list.map((i) => [i.key, i.title])); const drawn = pages.flat(); const told = {};
  for (const name of ["alphanumeric", "text"]) { const rule = (a, b) => sortingFns[name]({ getValue: () => a }, { getValue: () => b }, "title"); const wrong = drawn.filter((k, i) => i && rule(title.get(drawn[i - 1]) ?? "", title.get(k) ?? "") > 0).length; const should = list.map((i) => i.title).sort(rule).slice(0, drawn.length); told[name] = `pairs out of order ${wrong}, rows at their place in the whole list ${drawn.filter((k, i) => title.get(k) === should[i]).length} of ${drawn.length}`; }
  console.log(`@@ ${width}: ${list.length} done issues answered; ${pages.map((p) => p.length).join("+")} rows drawn on ${pages.length} pages, each once ${new Set(drawn).size === drawn.length}; by the library's rules ${JSON.stringify(told)}; errors ${errors.length}`); writeFileSync(`order-${width}.json`, JSON.stringify({ drawn })); await context.close();
}
await end();
