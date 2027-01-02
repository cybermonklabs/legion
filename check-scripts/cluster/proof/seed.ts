const [base, login = "ada@example.com"] = process.argv.slice(2);
if (base === undefined) throw new Error("usage: bun seed.ts <base> [login]");
const signin = await fetch(`${base}/auth/_dev/signin?login=${login}`, { redirect: "manual" });
const cookie = signin.headers.getSetCookie().map((value) => value.split(";")[0]).join("; ");
if (!cookie) throw new Error(`no session: ${signin.status}`);
let calls = 0;
async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    calls++;
    const answer = await fetch(base + path, {
      method,
      headers: { cookie, origin: base!, "content-type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (answer.ok) return (await answer.json().catch(() => undefined)) as T;
    const text = await answer.text();
    if (attempt < 5 && (answer.status === 503 || answer.status === 429 || answer.status === 409)) {
      await Bun.sleep(200 * (attempt + 1));
      continue;
    }
    throw new Error(`${method} ${path}: ${answer.status} ${text.slice(0, 300)}`);
  }
}
async function pool<T>(items: readonly T[], run: (item: T, index: number) => Promise<void>, width = 8) {
  let at = 0;
  await Promise.all(
    Array.from({ length: width }, async () => {
      while (at < items.length) {
        const index = at++;
        await run(items[index]!, index);
      }
    })
  );
}
for (const [key, name] of [["CORE", "Core"], ["LEAN", "Lean"], ["ROCQ", "Rocq"]]) {
  await call("POST", "/api/v1/projects", { key, name }).catch((error) => console.error(String(error)));
}
await call("POST", "/api/v2/priorities", { id: "verify", title: "Verify the corpus" }).catch(async (error) => {
  console.error("priority:", String(error));
  throw error;
});
const counts = { triage: 250, icebox: 350, backlog: 700, todo: 450, in_progress: 300, testing: 100, needs_review: 100, retro: 50, done: 600 };
const core: { status: string; n: number }[] = Object.entries(counts).flatMap(([status, count]) =>
  Array.from({ length: count }, (_, n) => ({ status, n }))
);
core.sort((a, b) => (Bun.hash(`${a.status}${a.n}`) < Bun.hash(`${b.status}${b.n}`) ? -1 : 1));
const parents: string[] = [];
const words = ["parser", "lexer", "cache", "deploy", "ledger", "audit", "roster", "index", "pager", "lemma"];
const at = Date.now();
await pool(core, async ({ status, n }, index) => {
  const { key } = await call<{ key: string }>("POST", "/api/v1/issues", {
    force: true,
    project: "CORE",
    title: `${words[index % words.length]} work ${status} ${n}`,
    ...(index % 3 === 0 ? { priority: index % 4 } : {}),
    ...(index > 200 && index % 7 === 0 && parents.length > 0 ? { parent: parents[index % parents.length] } : {}),
    ...(status === "todo" && n % 3 === 0 ? { labels: ["legion"] } : index % 11 === 0 ? { labels: ["docs"] } : {}),
  });
  if (status !== "done" && parents.length < 40) parents.push(key);
  if (status !== "triage") {
    await call("PATCH", `/api/v1/issues/${key}`, { status }).catch((error) => console.error(key, String(error)));
  }
});
console.log(`CORE in ${Math.round((Date.now() - at) / 1000)} s, ${calls} calls`);
const open = ["backlog", "todo", "in_progress", "testing", "needs_review", "icebox", "triage"];
await pool(Array.from({ length: 5_000 }, (_, n) => n), async (n) => {
  const { key } = await call<{ key: string }>("POST", "/api/v1/issues", {
    force: true,
    project: n % 5 < 3 ? "LEAN" : "ROCQ",
    title: `proof ${n}`,
    advances: ["verify"],
    ...(n % 4 === 0 ? { priority: n % 3 } : {}),
  });
  const status = n % 5 === 0 ? open[(n / 5) % open.length]! : "done";
  if (status !== "triage") await call("PATCH", `/api/v1/issues/${key}`, { status });
});
console.log(`priority in ${Math.round((Date.now() - at) / 1000)} s, ${calls} calls`);
for (let n = 1; n <= 60; n++) await call("PUT", `/api/v1/me/issues/CORE-${n * 7}/state`, { pinned: true });
console.log(`done in ${Math.round((Date.now() - at) / 1000)} s, ${calls} calls`);
const doc = await call<{ id?: string; slug?: string; artifact?: { slug: string } }>("POST", "/api/v1/projects/LEAN/artifacts", {
  name: "Lists",
  content: "# Lists\n\ndispatch://issues?project=CORE&status=backlog&status=todo\n\nThe end of the lists.\n",
});
console.log(`document ${JSON.stringify(doc).slice(0, 400)}`);
