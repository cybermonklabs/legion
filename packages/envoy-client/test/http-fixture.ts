import { afterAll, afterEach } from "bun:test";

type Handler = (request: Request) => Response | Promise<Response>;

export function useHttpFixture(): (options: { fetch: Handler }) => string {
  let server: Bun.Server<undefined> | undefined;
  let handle: Handler | undefined;
  afterEach(() => {
    handle = undefined;
  });
  afterAll(() => server?.stop(true));

  return ({ fetch: handler }) => {
    handle = handler;
    server ??= Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: (request) => {
        if (handle === undefined) throw new Error(`No test handler for ${request.url}`);
        return handle(request);
      },
    });
    return server.url.origin;
  };
}
