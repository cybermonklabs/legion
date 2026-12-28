import { afterAll, expect, test } from "bun:test";
import { registerDom } from "../web/test/dom";
import { pageScript } from "./speed-page";
import type { ApiRead } from "./speed-verdict";

await registerDom("http://activity.test/?experiment=made-up-experiment&hours=24");

// The stand-in server behind the page's fetch: each /api/ read answers after its delay with its
// status, or fails, or never answers. The delays are real: the script times reads on the page's
// own clock (performance.now), which fake timers do not move.
const answers: Record<string, { delayMs: number; status: number } | "fails" | "never"> = {
  "/api/overview?hours=24": { delayMs: 30, status: 200 },
  "/api/overview?hours=168": { delayMs: 50, status: 503 },
  "/api/hosts?hours=24": "fails",
  "/api/slow?hours=24": "never",
};
const timers: Timer[] = [];
afterAll(() => {
  for (const timer of timers) clearTimeout(timer);
});
window.fetch = ((input: string) => {
  const { pathname, search } = new URL(input, location.href);
  const answer = answers[`${pathname}${search}`];
  if (!pathname.startsWith("/api/") || answer === undefined)
    return Promise.resolve(new Response("asset"));
  if (answer === "never") return Promise.withResolvers<Response>().promise;
  const { promise, resolve, reject } = Promise.withResolvers<Response>();
  if (answer === "fails")
    timers.push(setTimeout(() => reject(new TypeError("Failed to fetch")), 5));
  else
    timers.push(
      setTimeout(
        () => resolve(new Response(JSON.stringify({ busy: answer.status === 503 }), answer)),
        answer.delayMs
      )
    );
  return promise;
}) as typeof window.fetch;

// The page's script wraps the stand-in's fetch, as it wraps the browser's.
Function(pageScript("overview", undefined, 0))();

test("the page notes each /api/ read with its status, its times, and whether it read ahead", async () => {
  // As the page does: its own window's read, then the other window's ahead, which the server
  // answers 503 busy; a read that fails, one that never answers, and an asset, which is no read.
  await (await window.fetch("/api/overview?hours=24")).text();
  await (await window.fetch("/api/overview?hours=168")).text();
  await window.fetch("/api/hosts?hours=24").catch(() => {});
  void window.fetch("/api/slow?hours=24");
  await window.fetch("/assets/index.js");
  // The reader picks 7 days: a read for 7 days is now the page's own, and one for 1 day reads ahead.
  history.replaceState(null, "", "/?experiment=made-up-experiment&hours=168");
  await (await window.fetch("/api/overview?hours=168")).text();
  await (await window.fetch("/api/overview?hours=24")).text();
  // The script notes an answer once it has read its own copy of the body: wait for every read but
  // the one that never answers to be noted, a turn of the event loop at a time.
  for (let turn = 0; turn < 1_000 && Reflect.get(window, "__speedApiOpen") !== 1; turn++) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setImmediate(resolve);
    await promise;
  }

  // Each /api/ read the script noted, as c-speed reads them off the page.
  const reads: ApiRead[] = structuredClone(Reflect.get(window, "__speedApiReads"));
  expect(reads.map(({ read, readAhead, status }) => ({ read, readAhead, status }))).toEqual([
    { read: "/api/overview?hours=24", readAhead: false, status: 200 },
    { read: "/api/overview?hours=168", readAhead: true, status: 503 },
    { read: "/api/hosts?hours=24", readAhead: false, status: null },
    { read: "/api/slow?hours=24", readAhead: false, status: null },
    { read: "/api/overview?hours=168", readAhead: false, status: 503 },
    { read: "/api/overview?hours=24", readAhead: true, status: 200 },
  ]);
  // A read that failed has an end and no status; one still on its way has neither.
  expect(reads.map(({ endMs }) => endMs !== null)).toEqual([true, true, true, false, true, true]);
  const [own, ahead] = reads;
  // Times are on the page's clock, to a tenth of a millisecond, in the order the page sent them.
  expect(reads.every(({ startMs }) => Number.isInteger(startMs * 10))).toBe(true);
  expect(reads.map(({ startMs }) => startMs)).toEqual(
    reads.map(({ startMs }) => startMs).toSorted((a, b) => a - b)
  );
  // Each answered read ends no sooner than the stand-in answered it (less the tenth's rounding).
  expect((own?.endMs ?? 0) - (own?.startMs ?? 0)).toBeGreaterThanOrEqual(30 - 0.2);
  expect((ahead?.endMs ?? 0) - (ahead?.startMs ?? 0)).toBeGreaterThanOrEqual(50 - 0.2);
});
