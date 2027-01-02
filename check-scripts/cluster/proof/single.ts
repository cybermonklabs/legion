import { writeFileSync } from "node:fs";
import { launch, signedIn } from "./lib.ts";
const [base, out] = process.argv.slice(2);
const browser = await launch();
const writer = await signedIn(browser, base!, "bob@example.com");
const headers = { origin: base!, "content-type": "application/json" };
const all = "9007199254740991";
const result: any[] = [];
const send = async (method: string, path: string, data: unknown) => {
  const answer = await writer.request.fetch(base + path, { method, data: data as any, headers });
  if (!answer.ok()) throw new Error(`${method} ${path}: ${answer.status()} ${(await answer.text()).slice(0, 200)}`);
  return answer.json();
};
const totalNow = async () => (await (await writer.request.get(`${base}/api/v2/issues?project=CORE&open=true&limit=0`)).json()).total as number;
for (const kind of ["closes", "opens"] as const) {
  const reader = await signedIn(browser, base!);
  const page = await reader.newPage();
  const began = Date.now();
  const at = () => Date.now() - began;
  const held = Promise.withResolvers<void>();
  const changed = Promise.withResolvers<void>();
  const answered = new Map<string, string>();
  let holding = 0;
  let counted: number | undefined;
  let counts = 0;
  let socketAsked: number | undefined;
  let socketConnected: number | undefined;
  const named: { at: number; path: string }[] = [];
  page.on("response", async (response: any) => {
    const url = new URL(response.url());
    if (url.pathname !== "/api/v2/issues" || url.searchParams.has("key")) return;
    const body = await response.json().catch(() => undefined);
    if (url.searchParams.get("limit") === "0") { counts += 1; counted ??= body?.total; }
    for (const row of body?.items ?? []) answered.set(row.key, row.status);
  });
  page.on("request", (request: any) => {
    const url = new URL(request.url());
    if (url.pathname === "/api/v2/issues" && url.searchParams.has("key")) named.push({ at: at(), path: url.search });
  });
  await page.route((url: URL) => url.pathname === "/api/v2/issues" && url.searchParams.getAll("status").join() === "testing", async (route: any) => { holding += 1; if (holding === 1) await held.promise; await route.continue(); });
  await page.routeWebSocket(/.*/, async (socket: any) => {
    socketAsked ??= at();
    await changed.promise;
    socketConnected ??= at();
    socket.connectToServer();
  });
  await page.goto(`/projects/CORE/issues?size=${all}`);
  await page.waitForTimeout(5_000);
  if (holding === 0) throw new Error("the read asked for no held part");
  let key: string;
  if (kind === "closes") {
    const found = [...answered].find(([, status]) => status === "retro");
    if (found === undefined) throw new Error("no issue of a status already read");
    key = found[0];
    await send("PATCH", `/api/v1/issues/${key}`, { status: "done" });
  } else {
    key = (await send("POST", "/api/v1/issues", { project: "CORE", title: `Opened during the read ${Date.now()}`, force: true })).key;
  }
  const changeAt = at();
  const heldWhile = holding;
  changed.resolve();
  await page.waitForTimeout(1_500);
  const loading = await page.evaluate(() => /Loading the rest/.test(document.body.innerText));
  const countOf = () => page.evaluate(() => Number(/of (\d[\d,]*) issues?\b/.exec(document.body.innerText)?.[1]?.replace(/,/g, "") ?? Number.NaN));
  held.resolve();
  await page.waitForFunction(() => /\b\d[\d,]* of \d[\d,]* issues?\b/.test(document.body.innerText) && !/Loading the rest/.test(document.body.innerText), undefined, { timeout: 60_000, polling: 20 });
  const landedAt = at();
  const atLanding = await countOf();
  const total = await totalNow();
  const right = await page.waitForFunction((total: number) => Number(/of (\d[\d,]*) issues?\b/.exec(document.body.innerText)?.[1]?.replace(/,/g, "")) === total, total, { timeout: 20_000, polling: 20 }).then(() => at(), () => -1);
  await page.waitForTimeout(2_000);
  const entry = { kind, key, openingCount: counted, counts, heldWhile, socketAsked, changeAt, socketConnected, stillLoadingAfterChange: loading, landedAt, rowsAtLanding: atLanding, total, rightAt: right, msFromLandingToRight: right < 0 ? -1 : right - landedAt, atEnd: await countOf(), namesTheIssue: named.filter(({ path }) => path.includes(`key=${key}`)).map(({ at }) => at) };
  result.push(entry);
  console.log(JSON.stringify(entry));
  await reader.close();
}
writeFileSync(out!, JSON.stringify(result, null, 1));
await browser.close();
