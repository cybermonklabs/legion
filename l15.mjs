// Point 15: the room under the pager, with and without a ticked issue, and the other pages' room. LABEL, DIST, ENGINE, WIDTHS.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const foot = (page) => page.evaluate(async () => {
  const wait = () => new Promise((d) => setTimeout(d, 250)); const pager = document.querySelector("[data-testid=issues-table-pager]"); let out = pager?.parentElement ?? document.querySelector("main"); while (out && !(out.scrollHeight > out.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(out).overflowY))) out = out.parentElement; out = out ?? document.scrollingElement;
  const before = out.scrollTop; out.scrollTop = 99999; await wait(); const b = pager?.getBoundingClientRect(); const bar = document.querySelector("[data-control=selection-bar]")?.getBoundingClientRect(); const box = document.querySelector("[data-testid=issues-table-scroll]")?.getBoundingClientRect();
  const main = document.querySelector("[data-testid=main-content]") ?? document.querySelector("main"); const pads = []; for (let n = pager ?? main; n; n = n.parentElement) { const p = parseFloat(getComputedStyle(n).paddingBottom); if (p > 20) pads.push(Math.round(p)); }
  const res = { room: b && Math.round(innerHeight - b.bottom), pageScrolls: Math.round(out.scrollHeight - out.clientHeight), tableH: box && Math.round(box.height), barTop: bar && Math.round(bar.top), barBottom: bar && Math.round(innerHeight - bar.bottom), pagerUnderBar: bar && b ? b.bottom > bar.top + 1 && b.top < bar.bottom : undefined, pads, mainPad: Math.round(parseFloat(getComputedStyle(main).paddingBottom)) };
  if (!globalThis.keepDown) out.scrollTop = before; return res;
});
for (const width of (process.env.WIDTHS ?? "390,640,820,1279,1280,1440").split(",").map(Number)) {
  const { context, errors, page } = await open(width, process.env.CLOCK);
  for (const view of (process.env.VIEWS ?? "done,open").split(",").filter(Boolean)) {
    await page.goto(`${origin}/projects/INFRA/issues${view === "done" ? "?view=done" : ""}`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(2500);
    console.log(`@@ ${process.env.LABEL} ${width} ${view}: ${JSON.stringify(await foot(page))}`);
    if (view === "open") {
      const tick = page.locator(`${ROW} input[type=checkbox], ${ROW} [role=checkbox]`).first(); await tick.click(); await page.waitForTimeout(1200);
      await page.evaluate(() => { globalThis.keepDown = true; }); console.log(`@@ ${process.env.LABEL} ${width} open, one ticked: ${JSON.stringify(await foot(page))}`);
      await picture(page, `l15-${process.env.LABEL}-ticked-${width}`);
    }
  }
  for (const [name, address] of [["Priorities, the order", "/priorities"], ...(process.env.TABS ?? "").split(",").filter(Boolean).map((t) => [`Priorities, ${t}`, `/priorities?tab=${t}`]), ["an issue", `/issues/${process.env.ISSUE ?? "INFRA-10522"}`], ["Documents", "/projects/INFRA/documents"], ["Architecture", "/projects/INFRA"], ["Agents", "/agents"]]) {
    await page.goto(`${origin}${address}`); await page.waitForTimeout(3500); const f = await foot(page); if (name.includes("Priorities")) await picture(page, `l15-${process.env.LABEL}-${name.replace(/\W+/g, "-")}-${width}`); console.log(`   ${process.env.LABEL} ${width} ${name}: main's padding ${f.mainPad}, paddings above 20 ${f.pads}, pager room ${f.room}`);
  }
  await page.goto(`${origin}/projects/INFRA/issues`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.getByText("Board", { exact: true }).first().click(); await page.waitForTimeout(3000);
  const f = await foot(page); console.log(`   ${process.env.LABEL} ${width} Board: main's padding ${f.mainPad}, paddings above 20 ${f.pads}; errors ${errors.length}`);
  await context.close();
}
await end();
