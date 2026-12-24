import { afterAll, beforeAll } from "bun:test";
import { METADATA_HOST_VAR } from "../src/metadata-identity";

export function serveMetadataIdentity(token: string): void {
  let stop = () => {};
  let previousHost: string | undefined;
  beforeAll(() => {
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: () => new Response(`${token}\n`),
    });
    stop = () => server.stop(true);
    previousHost = process.env[METADATA_HOST_VAR];
    process.env[METADATA_HOST_VAR] = `127.0.0.1:${server.port}`;
  });
  afterAll(() => {
    stop();
    if (previousHost === undefined) delete process.env[METADATA_HOST_VAR];
    else process.env[METADATA_HOST_VAR] = previousHost;
  });
}
