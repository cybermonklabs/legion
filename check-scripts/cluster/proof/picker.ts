import { writeFileSync } from "node:fs";
import { launch, median, signedIn } from "./lib.ts";
const [base, envoyPort, out, mode = "full"] = process.argv.slice(2);
const sessions = [["11111111-1111-4111-8111-111111111111", "Planner"], ["22222222-2222-4222-8222-222222222222", "Reviewer"]].map(([session_id, title]) => ({
  capabilities: ["aside", "btw"], dir: `/workspaces/${title!.toLowerCase()}`, last_seen: Date.now() - 1000, machine_id: `${title!.toLowerCase()}-host`, roles: [title!.toLowerCase()], session_id, title,
}));
const set = await fetch(`http://127.0.0.1:${envoyPort}/__fixture/sessions`, { method: "PUT", body: JSON.stringify(sessions), headers: { "content-type": "application/json" } });
if (!set.ok) throw new Error(`sessions ${set.status}`);
const browser = await launch();
const reader = await signedIn(browser, base!);
const writer = await signedIn(browser, base!, "bob@example.com");
const result: any = { requests: [] };
const page = await reader.newPage();
page.on("request", (request) => { const url = new URL(request.url()); if (/^\/api\/v\d\/issues$/.test(url.pathname)) result.requests.push(url.pathname + url.search); });
const row = () => page.locator(`[data-agent-row="${sessions[0]!.session_id}"]`);
const list = () => row().locator("xpath=id(.//*[@data-agent-issue-picker]/@aria-controls)");
const toggle = () => row().getByRole("button", { name: /^(Choose issue|Issue:|Issue)/ }).first();
const options = () => list().getByRole("option");
const openPicker = async () => {
  const started = Date.now();
  await toggle().click();
  await list().getByRole("option", { name: /·/ }).first().waitFor({ timeout: 20_000 });
  return Date.now() - started;
};
const close = async () => { await page.keyboard.press("Escape"); await list().waitFor({ state: "hidden" }).catch(() => undefined); };
const times: number[] = [];
for (let run = 0; run < 5; run += 1) {
  await page.goto("/agents");
  await row().waitFor({ timeout: 30_000 });
  await row().locator("[data-agent-toggle]").click();
  await toggle().waitFor({ timeout: 10_000 });
  await page.waitForTimeout(700);
  times.push(await openPicker());
  result.optionsAtOpen = await options().count();
  await close();
}
result.openMs = times; result.openMedian = median(times);
if (mode === "full") {
  const answer = await writer.request.get(`${base}/api/v2/issues?open=true&sort=status&limit=250&offset=1500`);
  const far = (await answer.json()).items as { key: string; title: string }[];
  const [byTitle, byKey, toClose] = [far[10]!, far[60]!, far[110]!];
  const box = () => list().getByRole("combobox", { name: "Issue" });
  const pick = async (typed: string, key: string) => {
    await toggle().click();
    await box().fill(typed);
    const option = list().getByRole("option", { name: new RegExp(`^${key} `) });
    await option.waitFor({ timeout: 8_000 });
    await option.click();
    await page.waitForTimeout(300);
  };
  const named = async () => {
    const button = (await toggle().textContent())?.trim();
    await toggle().click();
    await list().getByRole("option", { name: /·/ }).first().waitFor({ timeout: 20_000 });
    await page.waitForTimeout(1200);
    const text = (await toggle().textContent())?.trim();
    const labels = (await options().allTextContents()).filter((label) => label.includes("(closed)"));
    await close();
    return { button, text, labels };
  };
  const step = async (name: string, run: () => Promise<unknown>) => { try { result[name] = await run(); } catch (error) { result[name] = `FAILED ${String(error).split("\n")[0]}`; await close().catch(() => undefined); } };
  await step("typed title", async () => { await pick(byTitle.title, byTitle.key); return { typed: byTitle.title, key: byTitle.key, after: await named() }; });
  await step("typed key", async () => { await pick(byKey.key, byKey.key); return { key: byKey.key, after: await named() }; });
  await step("scroll", async () => {
    await toggle().click();
    await list().getByRole("option", { name: /·/ }).first().waitFor();
    await page.waitForTimeout(800);
    const before = await options().count();
    const seen = [before];
    for (let turn = 0; turn < 4; turn += 1) {
      await options().last().scrollIntoViewIfNeeded();
      await page.waitForTimeout(900);
      seen.push(await options().count());
    }
    await close();
    return seen;
  });
  await step("closed elsewhere", async () => {
    await pick(toClose.key, toClose.key);
    const closed = await writer.request.patch(`${base}/api/v1/issues/${toClose.key}`, { data: { status: "done" }, headers: { origin: base! } });
    if (!closed.ok()) throw new Error(`close ${closed.status()}`);
    await page.waitForTimeout(1500);
    return { key: toClose.key, after: await named() };
  });
}
result.routes = [...new Set(result.requests.map((path: string) => path.split("?")[0]))];
writeFileSync(out!, JSON.stringify(result, null, 1));
const { requests, ...short } = result;
console.log(JSON.stringify({ ...short, requests: requests.length }, null, 1));
await browser.close();
