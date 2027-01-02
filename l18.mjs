// Done's menu Created by on a phone held sideways, as a reader uses it: to the list's end and a tap on the last name; then a name typed in the menu's search. LABEL, DIST, ENGINE=webkit, TOUCH=1.
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const NAME = process.env.NAME ?? "a";
const state = (page) => page.evaluate(() => { const o = [...document.querySelectorAll("[role=option]")]; const t = [...document.querySelectorAll("button")].find((n) => /^Filter Created by/.test(n.getAttribute("aria-label") ?? "")); const b = t?.getBoundingClientRect(); return { options: o.length, open: t?.getAttribute("aria-expanded") ?? "no trigger", triggerTop: b && Math.round(b.top), rows: document.querySelectorAll("tr[data-issue-row]").length, page: Math.round(scrollY) }; });
const settled = (page) => page.waitForFunction(() => document.querySelectorAll("[role=option]").length > 1000 && ![...document.querySelectorAll("*")].some((n) => n.children.length === 0 && /Reading the agents/.test(n.textContent)), undefined, { timeout: 60_000 });
for (const how of (process.env.HOW ?? "scroll,type").split(",")) {
  const { context, errors, page } = await open(844); await page.setViewportSize({ height: 390, width: 844 });
  await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(3000);
  const b = page.getByRole("button", { name: /^Filter Created by/ }).first(); await b.scrollIntoViewIfNeeded(); await b.tap(); await settled(page);
  console.log(`@@ ${process.env.LABEL} ${how}: open ${JSON.stringify(await state(page))}`);
  if (how === "scroll") {
    for (let i = 0; i < 400; i += 1) { const done = await page.evaluate(() => { let box = document.querySelector("[role=option]")?.parentElement; while (box && !/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement; if (!box) return "gone"; box.scrollTop += 2400; return box.scrollTop + box.clientHeight >= box.scrollHeight - 2 ? "end" : ""; }); if (done) { console.log(`   scrolled its list ${i + 1} times: ${done}; ${JSON.stringify(await state(page))}`); break; } await page.waitForTimeout(60); }
  } else {
    const box = page.getByRole("textbox", { name: "Search Created by" }).or(page.getByRole("combobox", { name: "Search Created by" })).or(page.getByPlaceholder("Search Created by")).first(); await box.tap(); await box.pressSequentially(NAME, { delay: 60 }); await page.waitForTimeout(600); console.log(`   typed "${NAME}": ${JSON.stringify(await state(page))}`);
  }
  await page.waitForTimeout(500); await picture(page, `l18-${process.env.LABEL}-${how}`);
  const last = page.getByRole("option").last(); if (!(await last.count())) { console.log("   NO CHOICE LEFT"); await context.close(); continue; }
  const r = await last.evaluate((n) => { const b = n.getBoundingClientRect(); const at = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2); return { top: Math.round(b.top), bottom: Math.round(b.bottom), name: n.getAttribute("aria-label")?.slice(0, 50), hit: n.contains(at) }; });
  await page.touchscreen.tap(...Object.values(await last.evaluate((n) => { const b = n.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; }))); await page.waitForTimeout(2500);
  console.log(`   last choice ${JSON.stringify(r)}; after the tap: ${page.url().replace(origin, "").slice(0, 90)}, ${JSON.stringify(await state(page))}; errors ${errors.length}`); await picture(page, `l18-${process.env.LABEL}-${how}-after`);
  await context.close();
}
await end();
