import type { Server } from "bun";

const portOffers = 20;

export function serveAtLocalhost<T>(
  port: number,
  serve: (hostname: string, port: number) => Server<T>
): [Server<T>, ...Server<T>[]] {
  for (let offer = 1; ; offer++) {
    const ipv4 = serve("127.0.0.1", port);
    const bound = ipv4.port;
    if (bound === undefined) throw new Error("the server at 127.0.0.1 reported no port");
    try {
      return [ipv4, serve("::1", bound)];
    } catch (error) {
      const code = errorCode(error);
      if (code === "EADDRNOTAVAIL") return [ipv4];
      ipv4.stop(true);
      if (code !== "EADDRINUSE") throw error;
      if (port !== 0 || offer === portOffers) {
        throw new Error(
          `[::1]:${ipv4.port} is held by another program, so a browser that reaches localhost ` +
            `there would never reach this server${port === 0 ? ` (after ${portOffers} ports)` : ""}`,
          { cause: error }
        );
      }
    }
  }
}

function errorCode(error: unknown): unknown {
  return error instanceof Error && "code" in error ? error.code : undefined;
}
