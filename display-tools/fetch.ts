import { appendFileSync, writeFileSync } from "node:fs";
const unix = process.env.DISPATCH_PROXY_SOCKET as string;
const out = process.argv[2], want = Number(process.argv[3] ?? 2000);
const kinds: Record<string, number> = {};
const seen = new Set<string>();
writeFileSync(out, "");
async function get(path: string): Promise<any> {
  const answer = await fetch(`http://dispatch${path}`, { unix, headers: { "Dispatch-Trees": "1" } } as any);
  if (!answer.ok) { kinds[`${path.split("?")[0].replace(/[A-Z]+-\d+|[0-9a-f-]{36}|\d+/g, "*")} ${answer.status}`] = (kinds[`${path.split("?")[0].replace(/[A-Z]+-\d+|[0-9a-f-]{36}|\d+/g, "*")} ${answer.status}`] ?? 0) + 1; return undefined; }
  return answer.json().catch(() => undefined);
}
function take(source: string, value: any): void {
  if (Array.isArray(value)) return value.forEach((one) => take(source, one));
  if (value === null || typeof value !== "object") return;
  for (const [key, inner] of Object.entries(value) as [string, any][]) {
    if (key.endsWith("_tree") && inner?.type === "doc") {
      const field = key.slice(0, -5), markdown = value[field];
      if (typeof markdown !== "string") { kinds[`${source}.${field} without its text`] = (kinds[`${source}.${field} without its text`] ?? 0) + 1; continue; }
      const kind = `${source}.${field}`, sum = kind + Bun.hash(markdown);
      if (seen.has(sum)) continue;
      seen.add(sum); kinds[kind] = (kinds[kind] ?? 0) + 1;
      appendFileSync(out, `${JSON.stringify({ kind, markdown, tree: inner })}\n`);
    } else take(source, inner);
  }
}
const all = (source: string) => Object.entries(kinds).filter(([kind]) => kind.startsWith(`${source}.`)).reduce((sum, [, n]) => sum + n, 0);
const keys: string[] = [];
for (const project of ["INFRA", "LINUX", "EVALS", "TASKS", "PROOF"]) {
  for (let offset = 0; offset < 1500; offset += 250) {
    const page = await get(`/api/v1/issues?project=${project}&limit=250&offset=${offset}`);
    const found = (page?.issues ?? []).map((issue: any) => issue.key);
    keys.push(...found);
    if (found.length < 250) break;
  }
}
console.log(keys.length, "issues");
const began = Date.now();
const stop = () => Date.now() - began > Number(process.argv[4] ?? 240) * 1000;
async function each<T>(items: T[], work: (item: T) => Promise<void>) {
  let next = 0;
  await Promise.all(Array.from({ length: 2 }, async () => { while (next < items.length && !stop()) await work(items[next++]); }));
}
const mixed = keys.map((key, index) => [(index * 7919) % keys.length, key] as const).sort((a, b) => a[0] - b[0]).map(([, key]) => key);
await each(mixed, async (key) => {
  if (all("ask") < want) take("ask", await get(`/api/v2/issues/${key}/asks?limit=200`));
  if (all("message") < want) take("message", await get(`/api/v1/issues/${key}/messages`));
  if (all("version") < want) {
    const artifacts = (await get(`/api/v1/issues/${key}/artifacts`)) ?? [];
    for (const artifact of artifacts.slice(0, 4)) {
      const numbers = (artifact.versions ?? []).map((version: any) => version.number ?? version).slice(0, 400);
      for (const number of numbers.filter((_: number, index: number) => index % Math.ceil(numbers.length / 6) === 0)) {
        if (!stop()) take("version", await get(`/api/v1/artifacts/${artifact.id}/versions/${number}`));
      }
    }
  }
});
const agents = (await get("/api/v1/agents")) ?? [];
await each(agents as any[], async ({ session_id }) => { if (all("answer") < want) take("answer", await get(`/api/v1/agents/${session_id}/answers`)); });
console.log(kinds);
