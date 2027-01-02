// Production, read only: does the list go down to the foot of the window, and does the page itself stay still. ENGINE, WIDTHS.
import { end, open, origin } from "./rigp.mjs";
const ROW = "tr[data-issue-row]";
for (const width of (process.env.WIDTHS ?? "1280,1440").split(",").map(Number)) for (const view of ["?view=done", ""]) {
  const { context, page } = await open(width); await page.goto(`${origin}/projects/INFRA/issues${view}`); await page.locator(ROW).first().waitFor({ timeout: 45_000 }); await page.waitForTimeout(2500);
  const got = await page.evaluate((row) => { let b = document.querySelector(row).closest("table").parentElement; while (b && !(/auto|scroll/.test(getComputedStyle(b).overflowY) && b.scrollHeight > b.clientHeight + 1)) b = b.parentElement; const p = [...document.querySelectorAll("button")].find((n) => /Next/.test(n.innerText))?.getBoundingClientRect(); const r = b?.getBoundingClientRect(); return { window: innerHeight, listEnds: r && Math.round(r.bottom), pagerBegins: p && Math.round(p.top), pagerEnds: p && Math.round(p.bottom), pageScrollsBy: document.documentElement.scrollHeight - innerHeight, wholeRowsSeen: [...document.querySelectorAll(row)].filter((t) => { const q = t.getBoundingClientRect(); return r && q.top >= r.top && q.bottom <= r.bottom; }).length }; }, ROW);
  console.log(`@@ ${process.env.ENGINE ?? "chromium"} ${width} ${view ? "Done" : "Open"}: ${JSON.stringify(got)}`); await context.close();
}
await end();
