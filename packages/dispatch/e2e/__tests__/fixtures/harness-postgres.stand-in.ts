import { join } from "node:path";
import type { stackPostgres as realStackPostgres } from "../../harness-postgres";

export const pgBinVariable = "DISPATCH_E2E_PG_BIN";
export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
export const startedUrls: string[] = [];
export const stoppedUrls: string[] = [];

export const stackPostgres: typeof realStackPostgres = ({ dir }) => ({
  name: "stand-in Postgres",
  async start(index) {
    const socketDirectory = join(dir, `pg-${index}-${startedUrls.length}`);
    const url = `postgres://postgres@/dispatch_e2e?host=${encodeURIComponent(socketDirectory)}`;
    startedUrls.push(url);
    return {
      url,
      socketDirectory,
      async stop() {
        stoppedUrls.push(url);
      },
    };
  },
});
