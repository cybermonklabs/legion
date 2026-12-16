/** Where the stubbed layer's pages are served from, read by e2e/playwright.config.ts (the `stub`
 *  projects' `baseURL` and the `webServer` that serves them) and by e2e/stub/static-server.ts.
 *
 *  The server binds port 0 and prints the address the kernel gave it (`stubListening`). The
 *  config's `webServer.wait` reads that line and stores its named group as DISPATCH_E2E_STUB_PORT
 *  in the runner's environment (Playwright 1.64.1, lib/runner/index.js, WebServerPlugin), before
 *  any worker starts. Each worker inherits it and loads the config again
 *  (lib/common/index.js, deserializeConfig), so a stub project's `baseURL` there is that server.
 *  The runner's own load of the config comes before the server and has no port, nor needs one.
 *  Other harness listeners also bind port 0 (e2e/harness-start.ts).
 *
 *  One server serves every worker. It holds no state - it answers files out of this tree's dist and
 *  nothing else - so four workers reading it at once is contention on the kernel's accept queue
 *  and nothing more.
 *
 *  A committed recording carries no origin of its own (e2e/stub/recording.ts rewrites each URL to
 *  `recordedOrigin` as it is written), so no port is in any recording: the fixture retargets every
 *  entry at the run's own base URL before it replays. */

/** The variable Playwright sets to the stub server's port once the server is listening. */
export const stubPortVariable = "DISPATCH_E2E_STUB_PORT";

/** The line e2e/stub/static-server.ts prints once it listens, which `webServer.wait` waits for:
 *  its named group becomes stubPortVariable, upper-cased as Playwright stores it. */
export const stubListening =
  /dispatch stub static server: listening http:\/\/127\.0\.0\.1:(?<dispatch_e2e_stub_port>[1-9][0-9]*)\//;

/** The stub server's origin, once Playwright has read its port; undefined before that. */
export function stubOrigin(env: NodeJS.ProcessEnv = process.env): string | undefined {
  const named = (env[stubPortVariable] ?? "").trim();
  if (named === "") return undefined;
  const port = Number(named);
  if (!Number.isInteger(port) || port < 1 || port > 65_535) {
    throw new Error(
      `${stubPortVariable} must be the stub server's port, not ${JSON.stringify(named)}: ` +
        "Playwright sets it from the line e2e/stub/static-server.ts prints"
    );
  }
  return `http://127.0.0.1:${port}`;
}

/** The origin every committed recording names. It is a placeholder, not an address: no server
 *  answers it, and the fixture replaces it with the run's own origin before replay. A recording
 *  that carried a real port would pin the stub server's port into every committed file. */
export const recordedOrigin = "http://dispatch.stub";
