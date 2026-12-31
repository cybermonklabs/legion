/**
 * Serves the issue history page alone, from the history build (`bun run build:history`): it reads
 * Dispatch and GitHub through this host's `dispatch` and `gh` commands, and no other Activity
 * source. It listens on 127.0.0.1 and names every request's caller `local`, so it is for one
 * person on their own machine. `ACTIVITY_HISTORY_WARM` names issues, separated by commas, to start
 * reading at once and to keep fresh: every two minutes the server asks for them again, and the
 * route reads them again once their history is older than its maximum age, with or without a
 * visitor.
 *
 *   bun run build:history
 *   ACTIVITY_DISPATCH_URL=https://dispatch.example ACTIVITY_HISTORY_WARM=DEMO-1 bun server/history-server.ts
 */
import { resolve } from "node:path";
import { errorSchema } from "../shared/contract";
import { serveAssets } from "./assets";
import { callerHeader, createHandler } from "./http";
import { historyRoutes, hostReader } from "./surfaces/history";

/** The built page the server serves: `ACTIVITY_WEB_DIST`, else the history build's output. */
export function historyWebDirectory(env: NodeJS.ProcessEnv = process.env) {
  return resolve(env.ACTIVITY_WEB_DIST ?? resolve(import.meta.dir, "../web/dist-history"));
}

if (import.meta.main) {
  const web = historyWebDirectory();
  if (!(await Bun.file(resolve(web, "index.html")).exists()))
    throw new Error(
      `${web} holds no built page: run \`bun run build:history\` in packages/activity before starting the history server.`
    );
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
    // The first request starts the read, and the answer is "warming" until it ends. While other
    // reads fill every place it is "busy", and an ask every two minutes starts the read later.
    const answer = errorSchema.safeParse(await (await ask(key)).json());
    console.log(
      answer.success && answer.data.error.code === "busy"
        ? `${key} waits for a running read to end.`
        : `Reading ${key} now.`
    );
  }
  setInterval(() => {
    for (const key of warm) void ask(key);
  }, 120_000);
}
