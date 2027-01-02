import { writeFileSync } from "node:fs";
import { launch, median, signedIn } from "./lib.ts";
// agent.ts <base> <fakeEnvoyPort> <out.json> <samples>: how long after its end a list shows that the agent that holds an issue ended
const [base, envoyPort, out, samplesText = "10"] = process.argv.slice(2);
const browser = await launch();
const reader = await signedIn(browser, base!);
const writer = await signedIn(browser, base!, "bob@example.com");
const pause = (ms: number) => new Promise<void>((done) => setTimeout(done, ms));
const fixture = async (path: string, method: string, body: unknown) => {
  const answer = await fetch(`http://127.0.0.1:${envoyPort}${path}`, { method, body: JSON.stringify(body), headers: { "content-type": "application/json" } });
  if (!answer.ok) throw new Error(`${path}: ${answer.status}`);
};
const page = await reader.newPage();
await page.goto(`/projects/CORE/issues?size=9007199254740991`);
await page.waitForFunction(() => document.querySelectorAll("[data-issue-row]").length > 5 && !/Loading the rest/.test(document.body.textContent ?? ""), undefined, { timeout: 60_000 });
const keys: string[] = await page.evaluate(() => [...document.querySelectorAll<HTMLElement>("[data-issue-row]")].map((row) => ({ key: row.dataset.issueRow!, top: row.getBoundingClientRect().top })).filter(({ top }) => top > 370 && top < 900).sort((a, b) => a.top - b.top).map(({ key }) => key));
const pollMs = 15_000;
const samples: number[] = [];
const firsts: number[] = [];
const notes: unknown[] = [];
for (let n = 0; n < Number(samplesText); n += 1) {
  const key = keys[n % keys.length]!;
  const id = `${String(n + 10).padStart(8, "0")}-1111-4111-8111-${String(Date.now() % 1e12).padStart(12, "0")}`;
  await fixture("/__fixture/sessions", "PUT", [{ capabilities: [], dir: "/workspaces/planner", last_seen: Date.now() - 1000, machine_id: "planner-host", roles: ["planner"], session_id: id, title: `Planner ${n}` }]);
  await pause(1_500);
  const answer = await writer.request.fetch(`${base}/api/v1/issues/${key}/claim`, { method: "POST", data: { actor: { kind: "session", id } }, headers: { origin: base!, "content-type": "application/json", Authorization: "Bearer e2e-token" } });
  if (!answer.ok()) { notes.push({ key, claim: answer.status(), text: (await answer.text()).slice(0, 200) }); continue; }
  const text = (key: string) => page.evaluate((key: string) => document.querySelector(`[data-issue-row="${key}"]`)?.textContent ?? "", key);
  await page.waitForFunction(({ key, name }: any) => document.querySelector(`[data-issue-row="${key}"]`)?.textContent?.includes(name), { key, name: `Planner ${n}` }, { timeout: 60_000, polling: 20 });
  await page.waitForRequest((request: any) => /\/api\/v\d\/agents(\/states)?(\?|$)/.test(request.url().replace(base!, "")), { timeout: 60_000 });
  await pause(((n + 0.5) / Number(samplesText)) * pollMs);
  const held = await text(key);
  const sent = Date.now();
  await fixture(`/__fixture/sessions/${id}`, "PATCH", { live: false });
  const steps: { ms: number; text: string }[] = [];
  let last = held;
  while (Date.now() - sent < 90_000) {
    const now = await text(key);
    if (now !== last) { steps.push({ ms: Date.now() - sent, text: now.slice(-90) }); last = now; }
    if (/not running/.test(now)) break;
    await pause(20);
  }
  const ms = /not running/.test(last) ? steps.at(-1)!.ms : -1;
  samples.push(ms);
  firsts.push(steps[0]?.ms ?? -1);
  notes.push({ key, ms, held: held.slice(-60), steps });
  console.log(ms, steps.length, JSON.stringify(steps));
}
const good = samples.filter((ms) => ms >= 0).sort((a, b) => a - b);
console.log(JSON.stringify({ n: samples.length, missed: samples.length - good.length, median: median(good), min: good[0], max: good.at(-1), firstChangeMedian: median(firsts), steps: notes.map((note: any) => note.steps?.length) }));
writeFileSync(out!, JSON.stringify({ samples, notes }, null, 1));
await browser.close();
