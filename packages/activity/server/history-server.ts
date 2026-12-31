/**
 * Serves the Activity web app with the issue history alone: it reads Dispatch and GitHub through
 * this host's `dispatch` and `gh` commands, and no other Activity source. It listens on 127.0.0.1
 * and names every request's caller `local`, so it is for one person on their own machine.
 * `ACTIVITY_HISTORY_WARM` names issues, separated by commas, to start reading at once and to keep
 * fresh: every two minutes the server asks for them again, and the route reads them again once
 * their history is older than its maximum age, with or without a visitor.
 *
 *   ACTIVITY_DISPATCH_URL=https://dispatch.example ACTIVITY_HISTORY_WARM=DEMO-1 bun server/history-server.ts
 */
import { resolve } from "node:path";
import { serveAssets } from "./assets";
import { callerHeader, createHandler } from "./http";
import { historyRoutes, hostReader } from "./surfaces/history";

const web = resolve(process.env.ACTIVITY_WEB_DIST ?? resolve(import.meta.dir, "../web/dist"));
if (!(await Bun.file(resolve(web, "index.html")).exists()))
  throw new Error("Build the Activity web app (bun run build) before starting the history server.");
const assets = serveAssets(web);
const handler = createHandler(
  historyRoutes({ read: hostReader(process.env.ACTIVITY_DISPATCH_URL) }),
  {
    asset: (_request, path) => assets(path),
  }
);
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(process.env.ACTIVITY_PORT ?? 8790),
  fetch(request) {
    const headers = new Headers(request.headers);
    headers.set(callerHeader, "local");
    return handler(new Request(request, { headers }));
  },
});
console.log(`Issue history at http://127.0.0.1:${server.port}/history`);
const warm = (process.env.ACTIVITY_HISTORY_WARM ?? "")
  .split(",")
  .map((item) => item.trim())
  .filter(Boolean);
const ask = (key: string) =>
  handler(
    new Request(`http://127.0.0.1/api/history?${new URLSearchParams({ issue: key })}`, {
      headers: new Headers({ [callerHeader]: "local" }),
    })
  );
for (const key of warm) {
  // The first request starts the read; the answer is "warming" until it ends.
  await ask(key);
  console.log(`Reading ${key} now.`);
}
setInterval(() => {
  for (const key of warm) void ask(key);
}, 120_000);
