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
for (let n = 1; n <= 60; n++) await call("PUT", `/api/v1/me/issues/CORE-${n * 7}/state`, { pinned: true });
const doc = await call<{ id?: string; slug?: string; artifact?: { slug: string } }>("POST", "/api/v1/projects/LEAN/artifacts", {
  name: "Lists",
  content: "# Lists\n\ndispatch://issues?project=CORE&status=backlog&status=todo\n\nThe end of the lists.\n",
});
console.log(`document ${JSON.stringify(doc).slice(0, 400)}`);
