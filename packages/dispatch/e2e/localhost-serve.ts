/** A harness server that a browser reaches as `localhost` serves one port at both 127.0.0.1 and
 *  [::1]. Chromium reaches `localhost` at [::1] before 127.0.0.1, and on a shared machine another
 *  program can hold the same port number at [::1]: a server bound at 127.0.0.1 alone is then never
 *  reached, and every navigation to it lands on that program instead. Holding both addresses from
 *  the start leaves the port to nobody else. Of e2e/ this imports nothing, so a listener started
 *  as its own process may import it. */
import type { Server } from "bun";

/** How many ports the OS offers before `serveAtLocalhost` gives up finding one free at [::1]. */
const portOffers = 20;

/** The servers `serve` starts at 127.0.0.1 and at [::1] on one port, 127.0.0.1's first: `port`,
 *  or with 0 one the OS offers at 127.0.0.1 that is free at [::1] too. An asked-for port another
 *  program holds at [::1] is refused, naming it. A machine with no IPv6 loopback gets the
 *  127.0.0.1 server alone, since no browser there reaches `localhost` at [::1] either. */
export function serveAtLocalhost<T>(
  port: number,
  serve: (hostname: string, port: number) => Server<T>
): [Server<T>, ...Server<T>[]] {
  for (let offer = 1; ; offer++) {
    const ipv4 = serve("127.0.0.1", port);
    // Bun types a server's port as optional, for a server on a unix socket; one at an address has it.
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

/** The system error code of a failed bind, as Bun's `serve` reports it. */
function errorCode(error: unknown): unknown {
  return error instanceof Error && "code" in error ? error.code : undefined;
}
