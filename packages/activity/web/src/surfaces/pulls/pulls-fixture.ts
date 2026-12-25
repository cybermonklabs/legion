import { routes } from "../../../../server/surfaces/pulls/index";
import {
  markBehind,
  type PullsFixture,
  replayPullsSql,
  runPullsSqlFixture,
} from "../../../../server/surfaces/pulls/sql-fixture";

export interface PullsServer {
  url: URL;
  /** The generation the service reads now. */
  generation: () => string;
  /** Make the service read the second published read model, as a new generation would. */
  publish: () => void;
  /** Record a pull request as behind in the read model the service reads now, as a refresh over budget would. */
  markBehind: (number: number, changedAt: string) => void;
}

/**
 * Serve the Pulls routes over two read models that the real refresh published from the recorded
 * store responses. The service reads the first until `publish`, then the second, so a page that
 * holds the first generation sees the data change. The server adds the caller header that the
 * authenticated edge adds in a deployment.
 */
export async function servePulls<T>(use: (server: PullsServer) => Promise<T>): Promise<T> {
  const [first, second] = [await replayPullsSql(), await replayPullsSql()];
  return runPullsSqlFixture(
    first.read,
    (one: PullsFixture) =>
      runPullsSqlFixture(
        second.read,
        async (two: PullsFixture) => {
          let current = one;
          const server = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const headers = new Headers(request.headers);
              headers.set("Tailscale-User-Login", "fixture@example.com");
              return current.fetch(new Request(request, { headers }));
            },
          });
          try {
            return await use({
              url: server.url,
              generation: () => current.generation,
              publish: () => {
                current = two;
              },
              markBehind: (number, changedAt) =>
                markBehind(current.db, number, Date.parse(changedAt)),
            });
          } finally {
            await server.stop(true);
          }
        },
        routes
      ),
    routes
  );
}

if (import.meta.main) {
  await servePulls(async ({ url }) => {
    console.log(`Pull requests fixture API at ${url}`);
    await new Promise(() => {});
  });
}
