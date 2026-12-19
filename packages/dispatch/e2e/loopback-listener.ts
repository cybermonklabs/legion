/** One port on both loopbacks for a harness listener a browser opens at `localhost`: the
 *  round-robin proxy (e2e/round-robin-proxy.ts, the second Dispatch hostname) and the fake GitHub
 *  (e2e/fake-github.ts, its web flow at DISPATCH_GITHUB_WEB_ORIGIN). Chromium resolves `localhost`
 *  with its own resolver, tries ::1 first and falls back to 127.0.0.1 only when ::1 refuses the
 *  connection, so a listener held on 127.0.0.1 alone leaves [::1] at its port to any other
 *  program, which then answers the browser in its place. Nothing here runs on import. */
import type { Server } from "bun";

import type { HarnessPort } from "./harness-ports";

// A port taken on ::1 alone is given up and the OS picks again, at most this many times: that many
// ports in a row taken on ::1 alone means something on the host takes them, which more picks would
// only hide.
const portPicks = 10;

/** `serve`'s servers on 127.0.0.1 and, at the same port, on ::1: the port `given` names or, with
 *  it 0, one the OS picks. A port taken on ::1 alone takes a new pick; a given port taken on ::1
 *  is refused, as one taken on 127.0.0.1 is; a host with no IPv6 loopback gets 127.0.0.1 alone
 *  (`v6` undefined); any other ::1 failure is refused. `name` starts each line this prints and
 *  each refusal. */
export function serveOnLoopbacks<T>(
  name: string,
  given: HarnessPort,
  serve: (hostname: string, port: number) => Server<T>
): { readonly v4: Server<T>; readonly v6: Server<T> | undefined } {
  const taken: number[] = [];
  for (;;) {
    const v4 = serve("127.0.0.1", given.port);
    const port = Number(v4.url.port);
    try {
      const v6 = serve("::1", port);
      console.log(`${name}: serving port ${port} on 127.0.0.1 and ::1`);
      return { v4, v6 };
    } catch (error) {
      const code =
        typeof error === "object" && error !== null && "code" in error ? error.code : undefined;
      const why = error instanceof Error ? error.message : String(error);
      // What the ::1 bind fails with on a host with no IPv6 loopback (EADDRNOTAVAIL: IPv6 turned
      // off on lo) or no IPv6 at all (EAFNOSUPPORT). There `localhost` cannot reach ::1, so no
      // other program can answer for this listener on it.
      if (code === "EADDRNOTAVAIL" || code === "EAFNOSUPPORT") {
        console.log(
          `${name}: [::1]:${port} refused with ${code} (${why}), so localhost cannot reach ::1 ` +
            "on this host, and the listener serves 127.0.0.1 alone"
        );
        return { v4, v6: undefined };
      }
      void v4.stop(true);
      if (code !== "EADDRINUSE") {
        throw new Error(
          `${name} cannot listen on [::1]:${port}, beside 127.0.0.1:${port}: ` +
            `${String(code)} (${why}).`
        );
      }
      if (given.port !== 0) {
        throw new Error(
          `${name} cannot listen on [::1]:${port}, the IPv6 loopback side of ` +
            `${given.variable}=${given.port}: address already in use (EADDRINUSE). ` +
            "Free that port on ::1 too, or leave the variable unset to have the OS choose one."
        );
      }
      taken.push(port);
      if (taken.length === portPicks) {
        throw new Error(
          `${name} found no port free on both 127.0.0.1 and ::1 in ${portPicks} picks: each of ` +
            `${taken.join(", ")} was free on 127.0.0.1 and taken on ::1 (EADDRINUSE).`
        );
      }
      console.log(
        `${name}: port ${port} is free on 127.0.0.1 and taken on ::1 (EADDRINUSE), ` +
          `so the OS picks again (pick ${taken.length + 1} of ${portPicks})`
      );
    }
  }
}
