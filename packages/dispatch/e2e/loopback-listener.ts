import type { Server } from "bun";

import type { HarnessPort } from "./harness-ports";

const portPicks = 10;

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
