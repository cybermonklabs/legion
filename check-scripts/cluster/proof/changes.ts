import { writeFileSync } from "node:fs";
import { launch, median, signedIn } from "./lib.ts";

const [base, envoyPort, out, secondsText = "120", partsText = "stream,family,priority,agent,sixty,last"] = process.argv.slice(2);
const seconds = Number(secondsText);
const parts = new Set(partsText.split(","));
const all = "9007199254740991";
const browser = await launch();
const windowHeight = Number(process.env.PROOF_HEIGHT ?? "2000");
const reader = await signedIn(browser, base!, undefined, windowHeight);
const writer = await signedIn(browser, base!, "bob@example.com");
const call = async (method: string, path: string, data?: unknown, headers: Record<string, string> = {}): Promise<any> => {
  for (let attempt = 0; ; attempt += 1) {
    const answer = await writer.request.fetch(base + path, { method, data: data as any, headers: { origin: base!, "content-type": "application/json", ...headers } });
    if (answer.ok()) return answer.json().catch(() => undefined);
    if (attempt < 3 && [409, 503].includes(answer.status())) { await pause(100); continue; }
    throw new Error(`${method} ${path}: ${answer.status()} ${(await answer.text()).slice(0, 300)}`);
  }
};
const pause = (ms: number) => new Promise<void>((done) => setTimeout(done, ms));
const patch = (key: string, data: unknown) => call("PATCH", `/api/v1/issues/${key}`, data);
const fixture = async (path: string, method: string, body: unknown) => {
  const answer = await fetch(`http://127.0.0.1:${envoyPort}${path}`, { method, body: JSON.stringify(body), headers: { "content-type": "application/json" } });
  if (!answer.ok) throw new Error(`${path}: ${answer.status}`);
};
const session = "11111111-1111-4111-8111-111111111111";
await fixture("/__fixture/sessions", "PUT", [{ capabilities: [], dir: "/workspaces/planner", last_seen: Date.now() - 1000, machine_id: "planner-host", roles: ["planner"], session_id: session, title: "Planner" }]);

interface Ask { at: number; path: string; whole: boolean }
const everything: { at: number; path: string }[] = [];
const watched = async (path: string) => {
  const page = await reader.newPage();
  const asked: Ask[] = [];
  page.on("request", (request: any) => { const url = new URL(request.url()); if (url.pathname.startsWith("/api/") && request.method() === "GET") everything.push({ at: Date.now(), path: url.pathname + url.search }); });
  page.on("request", (request: any) => {
    const url = new URL(request.url());
    if (!["/api/v1/issues", "/api/v2/issues"].includes(url.pathname) || request.method() !== "GET") return;
    const named = url.searchParams.has("key") || url.searchParams.has("ancestor");
    const list = url.searchParams.get("project") === "CORE" || url.searchParams.has("advances");
    if (list) asked.push({ at: Date.now(), path: url.pathname + url.search, whole: !named && (process.env.PROOF_COUNTS_TOO === "1" || url.searchParams.get("limit") !== "0") });
  });
  await page.goto(path);
  await ready(page);
  return { asked, page };
};
const ready = async (page: any) => {
  await page.waitForFunction(() => { const text = (document.querySelector("main") ?? document.body).textContent ?? ""; return document.querySelector("[data-issue-row]") !== null && !/Loading (the rest|closed)/.test(text) && /\d of \d[\d,]* issues?|Page \d+ of \d+|\d issues?\b/.test(text); }, undefined, { timeout: 60_000 });
  await page.waitForTimeout(500);
};
const rowText = (page: any, key: string): Promise<string | null> => page.evaluate((key: string) => document.querySelector(`[data-issue-row="${key}"]`)?.textContent ?? null, key);
const visible = (page: any): Promise<{ key: string; text: string }[]> => page.evaluate((bottom: number) => [...document.querySelectorAll<HTMLElement>("[data-issue-row]")]
  .map((row) => ({ key: row.dataset.issueRow!, text: row.textContent ?? "", box: row.getBoundingClientRect() }))
  .filter(({ box }) => box.top > 370 && box.bottom < bottom).sort((a, b) => a.box.top - b.box.top).map(({ key, text }) => ({ key, text })), windowHeight - 70);
const until = (page: any, test: (argument: any) => boolean, argument: unknown, timeout = 30_000) => page.waitForFunction(test, argument, { timeout, polling: 20 });
const has = ({key, text}: any) => [...document.querySelectorAll('[data-issue-row="' + key + '"]')].some((row) => row.textContent!.includes(text));
const gone = ({key}: any) => document.querySelector('[data-issue-row="' + key + '"]') === null;
const follows = ({key, after}: any) => { const rows = [...document.querySelectorAll('[data-issue-row]')].map((row) => ({ key: (row as HTMLElement).dataset.issueRow, top: row.getBoundingClientRect().top })).sort((a, b) => a.top - b.top).map((row) => row.key); return rows.indexOf(key) > 0 && rows[rows.indexOf(key) - 1] === after; };

const walk = async (page: any): Promise<[string, string][]> => { await page.bringToFront(); return page.evaluate(async () => {
  const held = new Map<string, string>();
  const frame = () => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => done())));
  const box = (document.querySelector("[data-testid='issues-table-scroll']") ?? document.scrollingElement) as HTMLElement;
  const scroller = (box.scrollHeight > box.clientHeight + 4 ? box : document.scrollingElement) as HTMLElement;
  scroller.scrollTop = 0;
  await frame();
  const take = () => {
    for (const { row } of [...document.querySelectorAll<HTMLElement>("[data-issue-row]")].map((row) => ({ row, top: row.getBoundingClientRect().top })).sort((a, b) => a.top - b.top))
      if (!held.has(row.dataset.issueRow!)) held.set(row.dataset.issueRow!, [...row.children].map((cell) => cell.textContent ?? "").join("|").replace(/\b(just now|now|yesterday|last week|last month|\d+ ?(s|sec|secs|seconds?|m|min|mins|minutes?|h|hours?|d|days?|w|weeks?|mo|months?)( ago)?)\b/g, "~"));
  };
  for (;;) {
    take();
    const before = scroller.scrollTop;
    scroller.scrollTop = before + Math.max(200, scroller.clientHeight * 0.8);
    await frame();
    if (scroller.scrollTop <= before + 1) { await frame(); take(); scroller.scrollTop = 0; return [...held]; }
  }
}); };
const compared = async (page: any, path: string) => {
  const live = await walk(page);
  const fresh = await reader.newPage();
  await fresh.goto(path);
  await ready(fresh);
  const loaded = await walk(fresh);
  await fresh.close();
  await page.bringToFront();
  const places = new Map(loaded.map(([key], place) => [key, place]));
  const texts = new Map(loaded);
  const held = new Set(live.map(([key]) => key));
  return {
    live: live.length, fresh: loaded.length,
    missing: loaded.filter(([key]) => !held.has(key)).map(([key]) => key).slice(0, 15),
    extra: live.filter(([key]) => !places.has(key)).map(([key]) => key).slice(0, 15),
    moved: live.filter(([key], place) => places.get(key) !== place).length,
    unlike: live.filter(([key, text]) => texts.has(key) && texts.get(key) !== text).map(([key, text]) => ({ key, live: text, fresh: texts.get(key) })).slice(0, 5),
    equal: JSON.stringify(live) === JSON.stringify(loaded),
  };
};

const result: any = {};
const save = () => writeFileSync(out!, JSON.stringify(result, null, 1));
const path = process.env.PROOF_LIST ?? `/projects/CORE/issues?size=${all}`;
const { page, asked } = await watched(path);
type Mark = { kind: string; key: string; ms: number; at: number; part: string; after?: string; before?: string; found?: unknown };
let part = "stream";
const failures: string[] = [];
const attempt = (name: string, run: () => Promise<void>) => run().catch((error) => { failures.push(`${name}: ${String(error).slice(0, 300)}`); result.failures = failures; save(); });
const measured: Mark[] = [];
const pending: Promise<void>[] = [];
const busy = new Set<string>();
const found = async (keys: string[]) => {
  const drawn: string[] = await page.evaluate(() => [...document.querySelectorAll<HTMLElement>("[data-issue-row]")].map((row) => ({ key: row.dataset.issueRow!, top: row.getBoundingClientRect().top })).sort((a, b) => a.top - b.top).map(({ key }) => key));
  const rows = await Promise.all(keys.map(async (key) => { const issue = await call("GET", `/api/v1/issues/${key}`); return { key, place: drawn.indexOf(key), status: issue.status, rank: issue.rank }; }));
  return { rows, drawn };
};
const change = async (kind: string, key: string, body: unknown, test: (argument: any) => boolean, argument: unknown, beside: { after?: string; before?: string } = {}) => {
  const of = part;
  const keys = [key, beside.after, beside.before].filter((name) => name !== undefined);
  for (const name of keys) busy.add(name);
  const free = () => { for (const name of keys) busy.delete(name); };
  const sent = Date.now();
  await patch(key, body).catch((error) => { free(); throw error; });
  const mark = { kind, key, at: sent, part: of, ...beside };
  pending.push(until(page, test, argument).then(
    () => { measured.push({ ...mark, ms: Date.now() - sent }); free(); },
    async () => { measured.push({ ...mark, ms: -1, found: await found(keys).catch((error) => String(error).slice(0, 200)) }); free(); },
  ));
};
const numbers = (marks: Mark[]) => {
  const shown = marks.filter(({ ms }) => ms >= 0).map(({ ms }) => ms).sort((a, b) => a - b);
  return { changes: marks.length, missed: marks.filter(({ ms }) => ms < 0), medianMs: median(shown), p90: shown[Math.floor(shown.length * 0.9)], maxMs: shown.at(-1) };
};
const starts = (since: number) => {
  const wholes = asked.filter(({ at, whole }) => whole && at >= since).map(({ at }) => at);
  return wholes.filter((at, place) => place === 0 || at - wholes[place - 1]! > 3_000).map((at) => at - since);
};
const kinds = (process.env.PROOF_KINDS ?? "title,rank,status,parent,priority,close").split(",");
const recent: string[] = [];
const one = async (index: number) => {
  const kind = kinds[index % kinds.length]!;
  const rows = await visible(page);
  const unused = ({ key }: { key: string }) => !recent.includes(key) && !busy.has(key);
  const free = rows.filter(unused);
  const bare = free.filter(({ text }) => text.includes("No priority"));
  const row = kind === "parent" ? bare[0] : free[(index * 5) % free.length];
  if (!row) throw new Error(`no free row for ${kind}`);
  const { key } = row;
  recent.push(key);
  if (recent.length > 6) recent.shift();
  if (kind === "title") {
    const title = `changed ${index} at ${Date.now() % 100000}`;
    await change(kind, key, { title }, has, { key, text: title });
  } else if (kind === "priority") {
    const level = /P0/.test(row.text) ? 1 : 0;
    await change(kind, key, { priority: level }, has, { key, text: `P${level}` });
  } else if (kind === "status" || kind === "close") {
    await change(kind, key, { status: kind === "close" ? "done" : "retro" }, gone, { key });
  } else if (kind === "rank") {
    const others = rows.filter((other) => other.key !== key);
    const from = rows.findIndex((other) => other.key === key);
    const places = others.map((_, place) => place).filter((place) => place + 1 < others.length && place + 1 !== from && unused(others[place]!) && unused(others[place + 1]!));
    const place = places.at(-2) ?? places.at(-1);
    if (place === undefined) throw new Error("no two free rows stand together");
    const beside = { after: others[place]!.key, before: others[place + 1]!.key };
    await change(kind, key, { rank: beside }, follows, { key, after: beside.after }, beside);
  } else {
    await change(kind, key, { parent: raised }, has, { key, text: "P3" });
  }
};
const raised = (await call("POST", "/api/v1/issues", { project: "CORE", title: `A parent of priority 3, ${Date.now()}`, priority: 3, force: true })).key;
await pause(3_000);

if (parts.has("stream")) {
  const began = Date.now();
  const errors: string[] = [];
  for (let second = 0; second < seconds; second += 1) {
    const due = began + second * 1000;
    if (Date.now() < due) await pause(due - Date.now());
    await one(second).catch((error) => errors.push(`${second} ${kinds[second % kinds.length]} ${String(error).slice(0, 200)}`));
  }
  await Promise.all(pending);
  result.stream = { ...numbers(measured), errors, byKind: Object.fromEntries(kinds.map((kind) => [kind, numbers(measured.filter((mark) => mark.kind === kind))])), wholeStartsMs: starts(began), wholeRequests: asked.filter(({ at, whole }) => whole && at >= began).length, namedRequests: asked.filter(({ at, whole }) => !whole && at >= began).length, marks: measured.map((mark) => ({ ...mark, at: mark.at - began })), requests: everything.filter(({ at }) => at >= began).map(({ at, path }) => `${at - began} ${path}`) };
  save();
  console.log("stream", JSON.stringify({ ...result.stream, marks: undefined, requests: undefined, byKind: Object.fromEntries(kinds.map((kind) => [kind, result.stream.byKind[kind].medianMs])) }));
}
if (parts.has("family") || parts.has("priority")) await attempt("family", async () => {
  const name = `family${Date.now() % 100000}`;
  const made: string[] = [];
  for (const place of ["top", "middle", "low"]) made.push((await call("POST", "/api/v1/issues", { project: "CORE", title: `${name} ${place}`, force: true, ...(made.length ? { parent: made.at(-1) } : {}) })).key);
  const shown = async (title: string, path: string, change: () => Promise<unknown>, test: (argument: any) => boolean) => {
    const seen = await watched(path).catch(async () => { const page = await reader.newPage(); await page.goto(path); await page.waitForTimeout(4_000); return { page, asked: [] }; });
    await pause(1_000);
    const sent = Date.now();
    await change();
    const times = await Promise.all(made.map((key) => until(seen.page, test, { key, text: "P0" }, 20_000).then(() => Date.now() - sent, () => -1)));
    result[title] = { keys: made, ms: times };
    await seen.page.close();
    await page.bringToFront();
    save();
    console.log(title, JSON.stringify(result[title]));
  };
  await shown("family: priority 0 on the top issue", `/projects/CORE/issues?q=${name}`, () => patch(made[0]!, { priority: 0 }), has);
  await shown("family: joins the priority's page", `/priorities/verify?w.q=${name}`, () => patch(made[0]!, { advances: ["verify"] }), ({key}: any) => document.querySelector('[data-issue-row="' + key + '"]') !== null);
});
if (parts.has("agent")) await attempt("agent", async () => {
  const row = (await visible(page))[2]!;
  await call("POST", `/api/v1/issues/${row.key}/claim`, { actor: { kind: "session", id: session } }, { Authorization: "Bearer e2e-token" });
  await until(page, has, { key: row.key, text: "Planner" }, 60_000);
  await page.waitForRequest((request: any) => /\/api\/v\d\/agents(\/states)?(\?|$)/.test(request.url().replace(base!, "")), { timeout: 60_000 });
  const afterPollMs = ((Number(process.env.PROOF_ROUND ?? "3") - 0.5) / 5) * 15_000;
  await pause(afterPollMs);
  const held = await rowText(page, row.key);
  const sent = Date.now();
  await fixture(`/__fixture/sessions/${session}`, "PATCH", { live: false });
  const since = (test: (argument: any) => boolean) => until(page, test, { key: row.key }, 90_000).then(() => Date.now() - sent, () => -1);
  const [nameMs, notRunningMs] = await Promise.all([
    since(({ key }: any) => { const row = document.querySelector('[data-issue-row="' + key + '"]'); return row !== null && !row.textContent!.includes("Planner"); }),
    since(({ key }: any) => /not running/.test(document.querySelector('[data-issue-row="' + key + '"]')?.textContent ?? "")),
  ]);
  result.agent = { key: row.key, afterPollMs, held: held?.slice(-90), ended: (await rowText(page, row.key))?.slice(-90), nameMs, notRunningMs };
  save();
  console.log("agent", JSON.stringify(result.agent));
});
if (parts.has("sixty")) await attempt("sixty", async () => {
  const rows = (await page.evaluate(() => [...document.querySelectorAll<HTMLElement>("[data-issue-row]")].map((row) => row.dataset.issueRow!))) as string[];
  const keys = [...new Set([...rows, ...(await walk(page)).map(([key]) => key)])].slice(0, 60);
  await pause(1_000);
  const seenNow = (await visible(page)).map(({ key }) => key).filter((key) => keys.includes(key));
  const sent = Date.now();
  await Promise.all(keys.map((key) => patch(key, { title: `sixty ${key}` })));
  const wrote = Date.now() - sent;
  const times = await Promise.all(seenNow.map((key) => until(page, has, { key, text: `sixty ${key}` }, 20_000).then(() => Date.now() - sent, () => -1)));
  await pause(4_000);
  result.sixty = { wrote, visible: times, compared: await compared(page, path) };
  save();
  console.log("sixty", JSON.stringify({ ...result.sixty, visible: { n: times.length, max: Math.max(...times), missed: times.filter((ms) => ms < 0).length } }));
});
const budgetLeft = () => page.evaluate(() => new Promise<number | null>((done) => {
  const opening = indexedDB.open("dispatch-background-reads");
  opening.onerror = () => done(null);
  opening.onsuccess = () => {
    const database = opening.result;
    try {
      const asking = database.transaction("starts").objectStore("starts").get("left");
      asking.onerror = () => { database.close(); done(null); };
      asking.onsuccess = () => { database.close(); const kept = asking.result; done(kept === undefined ? 30 : Math.round(10 * Math.min(30, Math.max(0, kept.left) + (Date.now() - kept.at) / 750)) / 10); };
    } catch { database.close(); done(null); }
  };
}));
if (parts.has("last")) {
  const cycleMs = 120_000;
  const lastWhole = () => asked.filter(({ whole }) => whole).at(-1)?.at ?? 0;
  const untilMoment = async (at: number) => { if (Date.now() < at) await pause(at - Date.now()); };
  const wholeSince = async (since: number) => {
    const began = Date.now();
    while (lastWhole() < since && Date.now() - began < 75_000) { await one(0).catch(() => undefined); await pause(1_500); }
    if (lastWhole() < since) throw new Error("no whole read came within 75 s");
  };
  part = "before round 1";
  let whole = 0;
  await attempt("the whole read before round 1", async () => {
    await wholeSince(Date.now());
    whole = lastWhole();
    await untilMoment(whole + 5_000);
    await one(0).catch(() => undefined);
  });
  for (let round = 1; round <= Number(process.env.PROOF_LASTS ?? "3"); round += 1) await attempt(`last ten, round ${round}`, async () => {
    part = `before round ${round}`;
    const due = whole + cycleMs;
    const quietMs = due - Date.now();
    await untilMoment(due);
    const budgetBefore = await budgetLeft();
    await one(0).catch(() => undefined);
    await pause(1_000);
    await wholeSince(due - 2_000);
    const ends = Date.now() + 15_000;
    while (Date.now() - lastWhole() < 1_500 && Date.now() < ends) await pause(100);
    const wholeAt = whole = lastWhole();
    const budget = await budgetLeft();
    part = `round ${round}`;
    const errors: string[] = [];
    const first = Date.now();
    for (let index = 0; index < 10; index += 1) {
      await untilMoment(first + index * 1000);
      await one(index).catch((error) => errors.push(String(error).slice(0, 200)));
    }
    await Promise.all(pending);
    await pause(2_000);
    const at = Date.now();
    const answer = await compared(page, path);
    const ended = Date.now();
    const marks = measured.filter((mark) => mark.part === `round ${round}`);
    const again = asked.filter(({ whole, at: when }) => whole && when > wholeAt + 3_000 && when < ended).length;
    (result.lasts ??= []).push({ ...numbers(marks), before: numbers(measured.filter((mark) => mark.part === `before round ${round}`)), errors, quietMs, budgetBefore, budget, startedMsAfterDue: first - due, startedMsAfterWhole: first - wholeAt, wholeReadsBetween: again, comparedMsAfterWhole: at - wholeAt, comparedUntilMs: ended - wholeAt, compared: answer, marks: marks.map((mark) => ({ ...mark, at: mark.at - wholeAt })), requests: everything.filter(({ at: when }) => when >= wholeAt - 15_000).map(({ at: when, path }) => `${when - wholeAt} ${path}`) });
    save();
    console.log("last ten, round", round, JSON.stringify({ ...result.lasts.at(-1), requests: undefined, marks: undefined }));
  });
}
save();
await browser.close();
