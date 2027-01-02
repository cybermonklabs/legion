import { end, open, origin, picture, reads } from "./rig.mjs";
const ROW = "tr[data-issue-row]";
const say = (text) => console.log(`@@ ${text}`);
const tabsOf = async (page) => (await page.getByRole("tab").allInnerTexts()).map((t) => t.replace(/\s+/g, " ")).filter((t) => /Open|Done|Finished/.test(t)).join(" | ");
const drawn = async (page) => {
  const rows = new Map();
  const move = (to) => page.evaluate(([row, top]) => {
    let box = document.querySelector(row)?.closest("table")?.parentElement;
    while (box && !(box.scrollHeight > box.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(box).overflowY))) box = box.parentElement;
    box ??= document.scrollingElement;
    box.scrollTop = top === 0 ? 0 : box.scrollTop + Math.max(120, box.clientHeight * 0.6);
    return box.scrollTop + box.clientHeight >= box.scrollHeight - 2;
  }, [ROW, to]);
  let last = await move(0);
  for (let step = 0; step < 90; step += 1) {
    await page.waitForTimeout(150);
    for (const cells of await page.locator(ROW).evaluateAll((all) => all.map((row) => [...row.querySelectorAll("td,th")].map((cell) => cell.innerText.replace(/\s+/g, " ").trim())))) {
      const key = cells.find((cell) => /^[A-Z0-9]+-\d+$/.test(cell));
      if (!rows.has(key)) rows.set(key, cells);
    }
    if (last) break;
    last = await move(1);
  }
  await move(0);
  return rows;
};
const seconds = (text) => { const m = /^([\d.]+)(s|m|h|d)$/.exec(text); return m && Number(m[1]) * { d: 86400, h: 3600, m: 60, s: 1 }[m[2]]; };
const compare = (rows, items, label) => {
  const keys = [...rows.keys()];
  const wrong = [];
  for (const item of items) {
    const cells = rows.get(item.key);
    const facts = item.plan_facts;
    if (cells === undefined || facts === undefined || facts === null) { wrong.push(`${item.key}: ${cells === undefined ? "not drawn" : "no facts in the answer"}`); continue; }
    const at = cells.length - 9;
    const [plan, duration, attempts, failures, fixes, rating] = cells.slice(at, at + 6);
    const want = [facts.attempts, facts.failures, facts.fixes].map(String).join();
    if ([attempts, failures, fixes].join() !== want) wrong.push(`${item.key}: drawn ${[attempts, failures, fixes]} answered ${want}`);
    if ((facts.ratings?.length ?? 0) > 0 !== /\d\/5/.test(rating)) wrong.push(`${item.key}: rating "${rating.slice(0, 30)}" answered ${facts.ratings?.length}`);
    if ((facts.plans?.length ?? 0) > 0 === /^(—|)$/.test(plan)) wrong.push(`${item.key}: plan "${plan.slice(0, 30)}" answered ${facts.plans?.length}`);
    const took = facts.started_at && facts.ended_at ? (Date.parse(facts.ended_at) - Date.parse(facts.started_at)) / 1000 : undefined;
    const shown = seconds(duration);
    if (took === undefined ? !/^(n\/a|—)$/.test(duration) : shown === null || Math.abs(shown - took) > Math.max(60, took * 0.05)) wrong.push(`${item.key}: duration "${duration}" answered ${took}`);
  }
  say(`${label}: drawn ${keys.length}, answered ${items.length}, same order ${keys.join() === items.map(({ key }) => key).join()}, wrong cells ${wrong.length} ${JSON.stringify(wrong.slice(0, 6))}`);
};
const isList = (r) => /\/api\/v2\/issues\?include=plan_facts&limit=50&offset=/.test(r.url());
for (const width of [1440, 390]) {
  const { context, errors, page } = await open(width);
  let began = Date.now();
  const first = page.waitForResponse(isList);
  await page.goto(`${origin}/projects/INFRA/issues?view=done`);
  await page.locator(ROW).first().waitFor({ timeout: 30_000 });
  say(`${width} Done: first row after ${Date.now() - began} ms from opening the address`);
  await page.waitForTimeout(1500);
  say(`${width} Done: tabs ${await tabsOf(page)}; columns ${(await page.locator("thead th").allInnerTexts()).map((t) => t.replace(/\s+/g, " ")).join(", ")}`);
  await picture(page, `done-${width}`);
  const answer = await (await first).json();
  console.log(reads());
  const firstRows = await drawn(page);
  compare(firstRows, answer.items, `${width} page 1`);
  say(`${width} a row: ${JSON.stringify([...firstRows.values()][0]?.map((t) => t.slice(0, 60)))}`);
  const wide = await page.evaluate(() => {
    window.scrollTo(0, 0);
    const head = [...document.querySelectorAll("thead th")].find((th) => /^Plan/.test(th.innerText.trim()));
    let box = head?.parentElement;
    while (box && box.scrollWidth <= box.clientWidth + 1) box = box.parentElement;
    return { across: box ? [box.clientWidth, box.scrollWidth, box.tagName] : null, page: [document.documentElement.clientWidth, document.documentElement.scrollWidth] };
  });
  say(`${width} widths: ${JSON.stringify(wide)}`);
  for (const [name, head] of [["facts", "Plan"], ["ratings", "Rating"]]) {
    await page.evaluate((text) => {
      const th = [...document.querySelectorAll("thead th")].find((one) => one.innerText.trim().startsWith(text));
      let box = th.parentElement;
      while (box && box.scrollWidth <= box.clientWidth + 1) box = box.parentElement;
      if (!box) return;
      const pinned = Math.max(0, ...[...document.querySelectorAll("thead th")].filter((one) => getComputedStyle(one).position === "sticky" && getComputedStyle(one).left !== "auto" && one !== th).map((one) => one.getBoundingClientRect().right - box.getBoundingClientRect().left).filter((right) => right < box.clientWidth));
      box.scrollLeft = th.offsetLeft - pinned;
    }, head);
    await page.waitForTimeout(400);
    await picture(page, `done-${name}-${width}`);
  }
  const second = page.waitForResponse((r) => isList(r) && r.url().includes("offset=50"));
  began = Date.now();
  await page.getByRole("button", { name: /^Next/ }).click();
  const page2 = await (await second).json();
  await page.locator(ROW, { hasText: page2.items[0].key }).first().waitFor();
  say(`${width} page 2: first row after ${Date.now() - began} ms; address ${page.url().replace(origin, "")}; tabs ${await tabsOf(page)}`);
  await page.waitForTimeout(600);
  await picture(page, `page2-${width}`);
  const secondRows = await drawn(page);
  compare(secondRows, page2.items, `${width} page 2`);
  say(`${width} rows on both pages: ${[...secondRows.keys()].filter((key) => firstRows.has(key)).length}`);
  console.log(reads());
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.getByRole("button", { exact: true, name: "Previous" }).or(page.getByRole("button", { name: /Previous/ })).first().click();
  await page.waitForTimeout(1200);
  reads();
  await page.evaluate((row) => {
    window.longTasks.length = 0;
    window.samples = [];
    const zero = performance.now();
    window.sampling = setInterval(() => {
      const rows = [...document.querySelectorAll(row)];
      const cells = [...(rows[0]?.querySelectorAll("td,th") ?? [])];
      const text = `${rows.length} rows, first ${cells[1]?.innerText.trim().split(/\s/)[0]} attempts "${cells.at(-7)?.innerText.trim()}", ${document.querySelector("main").innerText.match(/Loading[^\n]*|Could not[^\n]*/)?.[0] ?? "no notice"}, tabs ${[...document.querySelectorAll("[role=tab]")].map((t) => t.innerText.replace(/\s+/g, " ")).filter((t) => /Open|Done/.test(t)).join("|")}`;
      if (window.samples.at(-1)?.[1] !== text) window.samples.push([Math.round(performance.now() - zero), text]);
    }, 50);
  }, ROW);
  began = Date.now();
  await page.getByRole("button", { name: /^Title/ }).first().click();
  await page.waitForTimeout(8000);
  say(`${width} by title: what the page showed, by ms from just before the press:`);
  console.log((await page.evaluate(() => { clearInterval(window.sampling); return window.samples; })).map(([ms, text]) => `     ${ms} ms: ${text}`).join("\n"));
  say(`${width} by title: tasks over 50 ms (start, length): ${JSON.stringify(await page.evaluate(() => window.longTasks))}`);
  const titles = [...(await drawn(page)).values()].map((cells) => cells.at(-11));
  const order = (options) => titles.every((title, i) => i === 0 || titles[i - 1].replace(/^[A-Z0-9]+-\d+ /, "").localeCompare(title.replace(/^[A-Z0-9]+-\d+ /, ""), undefined, options) <= 0);
  say(`${width} by title: ${titles.length} rows on the page; in order ${order({ numeric: true, sensitivity: "base" })}/${order({})}; first ${JSON.stringify(titles.slice(0, 3).map((t) => t?.slice(0, 70)))} last ${JSON.stringify(titles.slice(-2).map((t) => t?.slice(0, 70)))}; address ${page.url().replace(origin, "")}; tabs ${await tabsOf(page)}`);
  console.log(reads());
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.waitForTimeout(600);
  await picture(page, `title-${width}`);
  await page.reload();
  await page.locator(ROW).first().waitFor({ timeout: 60_000 });
  say(`${width} by title, opened again by its address: first ${(await page.locator(ROW).first().innerText()).match(/[A-Z]+-\d+/g)?.slice(0, 2)}`);
  await page.getByRole("button", { name: /^Next/ }).click();
  await page.waitForTimeout(2500);
  const more = await drawn(page);
  say(`${width} by title, page 2: ${more.size} rows, rows without attempts ${[...more.values()].filter((cells) => !/^\d+$/.test(cells.at(-7))).length}; first ${JSON.stringify([...more.values()][0]?.slice(1, 3).map((t) => t.slice(0, 60)))}`);
  for (const [key, name] of (process.env.EMPTY ?? "").split(",").filter(Boolean).map((e) => e.split(":"))) {
    began = Date.now();
    await page.goto(`${origin}/projects/${key}/issues?view=done`);
    await page.getByRole("tab", { name: /^Done 0/ }).waitFor({ timeout: 15_000 }).catch(() => say(`${width} ${key}: the tab never said "Done 0"`));
    await page.waitForTimeout(3000);
    say(`${width} ${key} (${name}): tabs ${await tabsOf(page)}; rows ${await page.locator(ROW).count()}; main ${JSON.stringify((await page.locator("main").first().innerText()).replace(/\s+/g, " ").slice(-260))}`);
    await picture(page, `none-${key}-${width}`);
  }
  await page.goto(`${origin}/projects/INFRA/finished`);
  await page.locator(ROW).first().waitFor({ timeout: 30_000 });
  await page.waitForTimeout(800);
  say(`${width} /projects/INFRA/finished opens ${page.url().replace(origin, "")}; tabs ${await tabsOf(page)}; selected ${JSON.stringify((await page.locator('[role=tab][aria-selected=true]').allInnerTexts()).map((t) => t.replace(/\s+/g, " ")))}; rows ${await page.locator(ROW).count()}`);
  await picture(page, `finished-${width}`);
  say(`${width} script errors: ${JSON.stringify(errors)}`);
  await context.close();
}
await end();
