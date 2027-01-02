// Point 15: the two tables of Priorities. LABEL, DIST, ENGINE, WIDTHS.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const foot = (page) => page.evaluate(async () => {
  const wait = () => new Promise((d) => setTimeout(d, 250)); const pager = document.querySelector("[data-testid=issues-table-pager]"); let out = pager?.parentElement ?? document.querySelector("main"); while (out && !(out.scrollHeight > out.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(out).overflowY))) out = out.parentElement; out = out ?? document.scrollingElement;
  const before = out.scrollTop; out.scrollTop = 99999; await wait(); const b = pager?.getBoundingClientRect(); const bar = document.querySelector("[data-control=selection-bar]")?.getBoundingClientRect(); const box = document.querySelector("[data-testid=issues-table-scroll]")?.getBoundingClientRect();
  const main = document.querySelector("[data-testid=main-content]") ?? document.querySelector("main"); const pads = []; for (let n = pager ?? main; n; n = n.parentElement) { const p = parseFloat(getComputedStyle(n).paddingBottom); if (p > 20) pads.push(Math.round(p)); }
  const res = { room: b && Math.round(innerHeight - b.bottom), pageScrolls: Math.round(out.scrollHeight - out.clientHeight), tableH: box && Math.round(box.height), barTop: bar && Math.round(bar.top), barBottom: bar && Math.round(innerHeight - bar.bottom), pagerUnderBar: bar && b ? b.bottom > bar.top + 1 && b.top < bar.bottom : undefined, pads, mainPad: Math.round(parseFloat(getComputedStyle(main).paddingBottom)) };
  if (!globalThis.keepDown) out.scrollTop = before; return res;
});
for (const width of (process.env.WIDTHS ?? "820,390").split(",").map(Number)) {
  const { context, page } = await open(width, process.env.CLOCK);
  for (const tab of ["none", "backlog"]) {
    await page.goto(`${origin}/priorities?tab=${tab}`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(2500);
    const keys = await page.evaluate((row) => [...document.querySelectorAll(row)].map((tr) => { const a = tr.querySelector("a[aria-label]"); const r = document.createRange(); r.selectNodeContents(a); return new Set([...r.getClientRects()].filter((x) => x.width > 0.5).map((x) => Math.round(x.top / 4))).size; }), ROW);
    await picture(page, `l15p-${process.env.LABEL}-${tab}-${width}`); console.log(`@@ ${process.env.LABEL} ${width} ${tab}: ${JSON.stringify(await foot(page))}; rows drawn ${keys.length}, keys in two lines ${keys.filter((n) => n > 1).length}`);
  }
  await context.close();
}
await end();
