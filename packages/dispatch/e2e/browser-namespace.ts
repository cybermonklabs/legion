/** A local run's Chromium in a network namespace of its own.
 *
 *  Chromium fails every request that is waiting for a connection with `net::ERR_NETWORK_CHANGED`
 *  when the network namespace it runs in gains or loses an address. A host that starts and stops
 *  docker networks does that all day - a dev box shared by many runs did it 44 times in one minute
 *  - and a request waits for a connection whenever the page has six open to one origin already,
 *  as it does while it loads. A lazy chunk that fails that way makes the app reload the page
 *  (`DeploymentResilience.tsx`'s `vite:preloadError`), and the row reading it fails on a page it
 *  did not load: "Execution context was destroyed".
 *
 *  So a local run starts Chromium through `e2e/browser-namespace.sh` (`launchOptions
 *  .executablePath`, `chromiumLaunchOptions` below), which runs this file's `launch`:
 *
 *    - a new user namespace and network namespace (`unshare`), with its loopback device up and
 *      one dummy link that is up and holds a documentation address, 192.0.2.1: Chromium counts a
 *      namespace with no link but loopback as offline (`navigator.onLine` false), which the app
 *      reads, and nothing the host does reaches either link;
 *    - the browser mapped back to this user's own uid and gid, as it runs on the host;
 *    - a SOCKS5 proxy for every connection Chromium makes, loopback included (`--proxy-server`,
 *      `--proxy-bypass-list=<-loopback>`): inside the namespace it listens on 127.0.0.1:1080 and
 *      carries each connection through a Unix socket to its other half on the host, which opens
 *      it to the address asked for on the host's loopback - any port, so the stack's listeners
 *      and a server a row starts for itself are reached alike - and to nothing else. A page's
 *      origin is still the URL it opened, so `http://127.0.0.1:<port>` stays the secure context
 *      the app needs. Through a SOCKS5 proxy Chromium resolves no name itself and hands the proxy
 *      the name and port the URL holds, so the proxy applies Chromium's own
 *      `--host-resolver-rules` to them (`loopbackTarget`): the plain-HTTP projects' `MAP <name>
 *      127.0.0.1`, and `e2e/served-addresses.e2e.ts`'s `MAP *.example.test 127.0.0.1:<port>`.
 *
 *  `DISPATCH_E2E_BROWSER_NETWORK` chooses: `own` for this namespace, `host` for the host's
 *  network. Unset, it is `host` on CI, where a job's browser runs in its own container, and for
 *  a deployed PLAYWRIGHT_BASE_URL outside loopback, which this proxy cannot reach. Elsewhere it
 *  is `own` where this machine lets this user make it, else `host`, said once with the reason
 *  (an issue pod's runtime may refuse an unprivileged user namespace). Firefox and WebKit, and
 *  the visual review's Chromium, which runs in its own container network (`e2e/visual-run.sh`),
 *  are started as before. */
import { spawn, spawnSync } from "node:child_process";
import { mkdtempSync, readdirSync, rmSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { createConnection, createServer, isIPv4, type Server } from "node:net";
import { constants, tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import type { LaunchOptions } from "@playwright/test";

import { pipeBoth, relaySocketsToPorts } from "./visual-relay";

export const browserNetworkVariable = "DISPATCH_E2E_BROWSER_NETWORK";

export type BrowserNetwork = "own" | "host";

/** The namespace's own setup, run as its root: the loopback device and the dummy link up, then
 *  the browser's command under a user namespace that maps this user's uid and gid back. Its
 *  arguments are the uid, the gid and the command. */
const namespaceSetup = [
  "set -e",
  "ip link set lo up",
  "ip link add dispatch0 type dummy",
  "ip address add 192.0.2.1/32 dev dispatch0",
  "ip link set dispatch0 up",
  "uid=$1 gid=$2",
  "shift 2",
  'exec unshare --user --map-user="$uid" --map-group="$gid" -- "$@"',
].join("\n");

/** The `unshare` command that makes the namespace and runs `command` in it as this user. */
function inNamespace(command: readonly string[]): string[] {
  return [
    "unshare",
    "--user",
    "--map-root-user",
    "--net",
    "--",
    "sh",
    "-c",
    namespaceSetup,
    "browser-namespace",
    String(process.getuid?.() ?? 0),
    String(process.getgid?.() ?? 0),
    ...command,
  ];
}

let probed: { readonly refusal: string | undefined } | undefined;

/** Why this machine refuses this user the namespace, read by making one and running `true` in
 *  it exactly as the launcher runs the browser, once per process; undefined where it makes one. */
export function namespaceRefusal(): string | undefined {
  if (probed === undefined) {
    const [program, ...args] = inNamespace(["true"]);
    const made = spawnSync(program ?? "", args, { encoding: "utf8", timeout: 10_000 });
    probed = {
      refusal:
        made.status === 0
          ? undefined
          : (made.error?.message ?? (made.stderr.trim() || `exit ${made.status ?? made.signal}`)),
    };
  }
  return probed.refusal;
}

/** The network a run's Chromium gets: what `DISPATCH_E2E_BROWSER_NETWORK` names; unset, `host`
 *  on CI or for a deployed URL outside loopback, else `own` unless `refusal` says why this machine
 *  makes no namespace. A decision made here is written into `env`, so it is made once:
 *  Playwright's main process loads the config first, and every worker it starts inherits that
 *  environment and reads the decision rather
 *  than probing again, so a worker cannot fall back on its own with no line said. The fallback
 *  is said on stderr: stdout carries what a `--list --reporter=json` run prints, which a line of
 *  its own there would make no JSON. Any other value is refused rather than read as either. */
export function browserNetwork(
  env: NodeJS.ProcessEnv = process.env,
  refusal: () => string | undefined = namespaceRefusal
): BrowserNetwork {
  const named = env[browserNetworkVariable];
  if (named === "own" || named === "host") return named;
  if (named !== undefined && named !== "") {
    throw new Error(
      `${browserNetworkVariable} is ${JSON.stringify(named)}: it is "own" (Chromium in a network ` +
        `namespace of its own) or "host" (Chromium on the host's network), or unset.`
    );
  }
  if (env.CI) return "host";
  if (
    env.PLAYWRIGHT_BASE_URL &&
    loopbackTarget(new URL(env.PLAYWRIGHT_BASE_URL).hostname.replace(/^\[|\]$/g, ""), 0, []) ===
      undefined
  ) {
    return "host";
  }
  const refused = refusal();
  const decided: BrowserNetwork = refused === undefined ? "own" : "host";
  env[browserNetworkVariable] = decided;
  if (refused !== undefined) {
    console.error(
      `e2e: Chromium runs on the host's network, where a network the host adds or removes fails ` +
        `the requests waiting for a connection: this machine made no network namespace for it ` +
        `(${refused}). ${browserNetworkVariable}=own makes that an error.`
    );
  }
  return decided;
}

/** The executable Playwright starts in place of Chromium for a namespace of its own. */
export const browserLauncher = fileURLToPath(new URL("./browser-namespace.sh", import.meta.url));

/** `options` as a Chromium project or row launches with them: started through the launcher
 *  where the browser gets a namespace of its own. Every Chromium launch of a local run goes
 *  through here, `args` and all, since a row's own `launchOptions` replace a project's whole. */
export function chromiumLaunchOptions(
  options: LaunchOptions = {},
  env: NodeJS.ProcessEnv = process.env
): LaunchOptions {
  return browserNetwork(env) === "own" ? { ...options, executablePath: browserLauncher } : options;
}

/** The part of a Playwright `BrowserType` the launch guard wraps: the three calls that start a
 *  browser (`launchServer` too, whose browser a row reaches with `connect`), and the Playwright
 *  object whose `_defaultLaunchOptions` the worker's `browser` fixture fills from the project's
 *  and the row's `launchOptions` before it calls `launch()` with none (playwright/lib/index.js,
 *  `_browserOptions` and `browser`); `launchServer` merges the same defaults. */
type GuardedType = {
  launch(options?: LaunchOptions): Promise<unknown>;
  launchPersistentContext(userDataDir: string, options?: LaunchOptions): Promise<unknown>;
  launchServer(options?: LaunchOptions): Promise<unknown>;
};

/** The options a launch of `type` with `options` starts the browser with, merged as Playwright's
 *  own `launch` merges them: its default launch options first (unset until a worker's
 *  `_browserOptions` fixture fills them), the call's own over them. */
function effectiveLaunchOptions(type: object, options: LaunchOptions | undefined): LaunchOptions {
  const playwright: unknown = Reflect.get(type, "_playwright");
  if (typeof playwright !== "object" || playwright === null) {
    throw new Error(
      "e2e/browser-namespace.ts: this Playwright's BrowserType has no `_playwright`, whose " +
        "`_defaultLaunchOptions` the launch guard reads; read the guard again against it."
    );
  }
  const defaults: unknown = Reflect.get(playwright, "_defaultLaunchOptions");
  return { ...(typeof defaults === "object" && defaults !== null ? defaults : {}), ...options };
}

/** Makes every launch of `type` (Chromium's) fail by name unless it starts through the launcher,
 *  where the run's browser network is its own. A row's or a file's own `launchOptions` replace
 *  the project's whole, so one written without `chromiumLaunchOptions` would start Chromium on the
 *  host's network with nothing said; this is where that is caught, at the launch itself, whatever
 *  `test` the spec imports. e2e/playwright.config.ts installs it on Playwright's own Chromium
 *  (`guardedChromium`) in every process that loads the config, its workers included. */
export function guardChromiumLaunches(
  type: GuardedType,
  env: NodeJS.ProcessEnv = process.env
): void {
  if (browserNetwork(env) !== "own") return;
  const refuseUnrouted = (options: LaunchOptions) => {
    if (options.executablePath === browserLauncher) return;
    throw new Error(
      `e2e: a Chromium launch did not start through e2e/browser-namespace.sh ` +
        `(executablePath ${JSON.stringify(options.executablePath ?? null)}) while ` +
        `${browserNetworkVariable} is "own": build a row's or a file's launchOptions with ` +
        `chromiumLaunchOptions (e2e/browser-namespace.ts), or set ${browserNetworkVariable}=host.`
    );
  };
  const launch = type.launch.bind(type);
  const persistent = type.launchPersistentContext.bind(type);
  const server = type.launchServer.bind(type);
  type.launch = async (options) => {
    refuseUnrouted(effectiveLaunchOptions(type, options));
    return launch(options);
  };
  type.launchPersistentContext = async (userDataDir, options) => {
    refuseUnrouted(effectiveLaunchOptions(type, options));
    return persistent(userDataDir, options);
  };
  type.launchServer = async (options) => {
    refuseUnrouted(effectiveLaunchOptions(type, options));
    return server(options);
  };
}

/** Whether `value` has the three launch calls the guard wraps. */
function isGuardedType(value: unknown): value is GuardedType {
  return (
    typeof value === "object" &&
    value !== null &&
    typeof Reflect.get(value, "launch") === "function" &&
    typeof Reflect.get(value, "launchPersistentContext") === "function" &&
    typeof Reflect.get(value, "launchServer") === "function"
  );
}

/** Playwright's own Chromium `BrowserType`: the object the `browser` fixture launches, reached as
 *  that fixture reaches it (`require("playwright-core")` from the `playwright` package that
 *  `@playwright/test` loads), so the guard wraps the very object every worker launches from. */
export function guardedChromium(): GuardedType {
  const fromHere = createRequire(import.meta.url);
  const fromTest = createRequire(fromHere.resolve("@playwright/test/package.json"));
  const fromPlaywright = createRequire(fromTest.resolve("playwright/package.json"));
  const core: unknown = fromPlaywright("playwright-core");
  const chromium: unknown =
    typeof core === "object" && core !== null ? Reflect.get(core, "chromium") : undefined;
  if (!isGuardedType(chromium)) {
    throw new Error(
      "e2e/browser-namespace.ts: playwright-core exports no Chromium launcher to guard"
    );
  }
  return chromium;
}

/** Where Chromium reaches its proxy inside its namespace. The namespace is the browser's alone,
 *  so no other listener can hold the port. */
export const proxyPort = 1080;

/** A SOCKS5 reply with no bound address, as Chromium reads one: `code` 0 is success. */
function reply(code: number): Buffer {
  return Buffer.from([5, code, 0, 1, 0, 0, 0, 0, 0, 0]);
}

/** SOCKS5 reply codes (RFC 1928, 6). */
const socks = {
  succeeded: 0,
  generalFailure: 1,
  notAllowed: 2,
  connectionRefused: 5,
  commandNotSupported: 7,
  addressNotSupported: 8,
} as const;

/** A CONNECT request read out of `buffered`: the length it took, its command, the host it names
 *  (an address, or a name) and the port; undefined while the request is incomplete; null for an
 *  address type SOCKS5 does not define. */
function readRequest(
  buffered: Buffer
): { length: number; command: number; host: string; port: number } | null | undefined {
  if (buffered.length < 5) return undefined;
  const type = buffered[3];
  let at = 4;
  let host: string;
  if (type === 1) {
    if (buffered.length < at + 4 + 2) return undefined;
    host = [...buffered.subarray(at, at + 4)].join(".");
    at += 4;
  } else if (type === 3) {
    const length = buffered[at] ?? 0;
    if (buffered.length < at + 1 + length + 2) return undefined;
    host = buffered.subarray(at + 1, at + 1 + length).toString("latin1");
    at += 1 + length;
  } else if (type === 4) {
    if (buffered.length < at + 16 + 2) return undefined;
    const words: string[] = [];
    for (let word = 0; word < 8; word += 1) {
      words.push(buffered.readUInt16BE(at + word * 2).toString(16));
    }
    host = words.join(":");
    at += 16;
  } else {
    return null;
  }
  return { command: buffered[1] ?? 0, host, length: at + 2, port: buffered.readUInt16BE(at) };
}

/** One `MAP` rule of Chromium's `--host-resolver-rules`, as Chromium reads it
 *  (net/base/host_mapping_rules.cc): `MAP <pattern> <host>[:<port>]` sends a request whose host,
 *  or whose `host:port`, matches the pattern to that host, and to that port where the rule names
 *  one. In a pattern `*` stands for any run of characters and `?` for one, and a rule is read in
 *  lower case. */
type MapRule = {
  readonly verb: "MAP";
  readonly pattern: string;
  readonly host: string;
  readonly port?: number;
};

/** A `MAP` rule, or an `EXCLUDE <pattern>`, which keeps a host it matches from every `MAP`. */
export type ResolverRule = MapRule | { readonly verb: "EXCLUDE"; readonly pattern: string };

/** The rules of each `--host-resolver-rules` in Chromium's own arguments, in their order. A
 *  rule Chromium would not read either - another verb, a word too many or too few - is left out. */
export function resolverRules(args: readonly string[]): ResolverRule[] {
  const rules: ResolverRule[] = [];
  for (const arg of args) {
    if (!arg.startsWith("--host-resolver-rules=")) continue;
    for (const written of arg.slice("--host-resolver-rules=".length).split(",")) {
      const words = written.trim().toLowerCase().split(/\s+/);
      const [verb, pattern = "", replacement = ""] = words;
      if (verb === "exclude" && words.length === 2) rules.push({ pattern, verb: "EXCLUDE" });
      if (verb !== "map" || words.length !== 3) continue;
      const target = /^(?:\[([^\]]+)\]|([^:]+))(?::(\d+))?$/.exec(replacement);
      if (target === null) continue;
      const [, bracketed, plain, port] = target;
      const host = bracketed ?? plain ?? "";
      rules.push(
        port === undefined
          ? { host, pattern, verb: "MAP" }
          : { host, pattern, port: Number(port), verb: "MAP" }
      );
    }
  }
  return rules;
}

/** Whether `text` matches `pattern` as Chromium's `base::MatchPattern` reads it: `*` is any run
 *  of characters, `?` is one, and every other character is itself. */
function matchesPattern(text: string, pattern: string): boolean {
  const source = [...pattern]
    .map((character) =>
      character === "*"
        ? ".*"
        : character === "?"
          ? "."
          : character.replace(/[\\^$.+()[\]{}|/-]/g, "\\$&")
    )
    .join("");
  return new RegExp(`^${source}$`, "s").test(text);
}

/** Where on the host's loopback a connection Chromium asks for `host` and `port` goes, or
 *  undefined where it would go anywhere else. The first `MAP` of `rules` whose pattern matches the
 *  host, or the host and port, names the host and, where it names one, the port, unless an
 *  `EXCLUDE` matches the host (`RewriteHost` in the file `MapRule` names); `localhost` is
 *  127.0.0.1. The host that results must be an IPv4 address in 127.0.0.0/8 or IPv6's ::1. */
export function loopbackTarget(
  host: string,
  port: number,
  rules: readonly ResolverRule[]
): { readonly host: string; readonly port: number } | undefined {
  const asked = host.toLowerCase();
  const excluded = rules.some(
    (rule) => rule.verb === "EXCLUDE" && matchesPattern(asked, rule.pattern)
  );
  const mapped = excluded
    ? undefined
    : rules.find(
        (rule): rule is MapRule =>
          rule.verb === "MAP" &&
          (matchesPattern(asked, rule.pattern) || matchesPattern(`${asked}:${port}`, rule.pattern))
      );
  const named = mapped?.host ?? asked;
  const to = mapped?.port ?? port;
  const address = named === "localhost" ? "127.0.0.1" : named;
  if (isIPv4(address)) return address.startsWith("127.") ? { host: address, port: to } : undefined;
  return address === "0:0:0:0:0:0:0:1" || address === "::1" ? { host: "::1", port: to } : undefined;
}

/** The host half of the proxy: a SOCKS5 server (no authentication, CONNECT alone) that opens
 *  each connection asked of it on the host's loopback, where Chromium's own resolver `rules` send
 *  it (`loopbackTarget`), and refuses the rest. */
export function loopbackSocksServer(rules: readonly ResolverRule[]): Server {
  return createServer({ allowHalfOpen: true }, (client) => {
    const ended = () => client.destroy();
    client.once("end", ended);
    let buffered = Buffer.alloc(0);
    let greeted = false;
    const refuse = (code: number) => {
      client.end(reply(code));
    };
    const read = (chunk: Buffer) => {
      buffered = Buffer.concat([buffered, chunk]);
      if (!greeted) {
        if (buffered.length < 2) return;
        if (buffered[0] !== 5) {
          client.destroy();
          return;
        }
        const count = buffered[1] ?? 0;
        if (buffered.length < 2 + count) return;
        const methods = buffered.subarray(2, 2 + count);
        buffered = buffered.subarray(2 + count);
        if (!methods.includes(0)) {
          client.end(Buffer.from([5, 0xff]));
          return;
        }
        greeted = true;
        client.write(Buffer.from([5, 0]));
      }
      const request = readRequest(buffered);
      if (request === undefined) return;
      client.off("data", read);
      client.pause();
      if (request === null) {
        refuse(socks.addressNotSupported);
        return;
      }
      if (request.command !== 1) {
        refuse(socks.commandNotSupported);
        return;
      }
      const target = loopbackTarget(request.host, request.port, rules);
      if (target === undefined) {
        refuse(socks.notAllowed);
        return;
      }
      const early = buffered.subarray(request.length);
      const upstream = createConnection({ allowHalfOpen: true, ...target });
      const failed = (error: NodeJS.ErrnoException) => {
        refuse(error.code === "ECONNREFUSED" ? socks.connectionRefused : socks.generalFailure);
      };
      upstream.once("error", failed);
      upstream.once("connect", () => {
        upstream.off("error", failed);
        if (client.destroyed) {
          upstream.destroy();
          return;
        }
        client.off("end", ended);
        client.write(reply(socks.succeeded));
        if (early.length > 0) upstream.write(early);
        pipeBoth(client, upstream);
        client.resume();
      });
    };
    client.on("data", read);
    client.on("error", () => client.destroy());
  });
}

/** The Chromium executable Playwright would have started for these arguments: the headless shell
 *  for a headless launch, as Playwright picks it, else Chromium itself. Read from Playwright's own
 *  registry of the browsers it installed, through `@playwright/test`'s own dependencies. */
export function chromiumExecutable(args: readonly string[]): string {
  const name = args.includes("--headless") ? "chromium-headless-shell" : "chromium";
  const fromHere = createRequire(import.meta.url);
  const fromTest = createRequire(fromHere.resolve("@playwright/test/package.json"));
  const fromPlaywright = createRequire(fromTest.resolve("playwright/package.json"));
  const bundle: unknown = fromPlaywright("playwright-core/lib/coreBundle");
  const path = registryExecutable(bundle, name);
  if (path === undefined) {
    throw new Error(
      `e2e/browser-namespace.ts: Playwright's registry names no executable for ${name}; ` +
        `run Chromium on the host's network (${browserNetworkVariable}=host) until it is read again.`
    );
  }
  return path;
}

/** `playwright-core/lib/coreBundle`'s `registry.registry.findExecutable(name).executablePath()`,
 *  each step checked, since the bundle is Playwright's own and not a typed API. */
function registryExecutable(bundle: unknown, name: string): string | undefined {
  const step = (value: unknown, key: string): unknown =>
    typeof value === "object" && value !== null && key in value
      ? Reflect.get(value, key)
      : undefined;
  const registry = step(step(bundle, "registry"), "registry");
  const find = step(registry, "findExecutable");
  if (typeof find !== "function") return undefined;
  const executable: unknown = Reflect.apply(find, registry, [name]);
  const path = step(executable, "executablePath");
  if (typeof path !== "function") return undefined;
  const value: unknown = Reflect.apply(path, executable, []);
  return typeof value === "string" ? value : undefined;
}

/** Runs `command` with this process's standard streams and Chromium's two pipes (descriptors 3
 *  and 4, `--remote-debugging-pipe`), passes it the signals this process gets, and exits as it
 *  does. */
function runAsChild(command: readonly string[], then: () => void): void {
  const [program, ...args] = command;
  const child = spawn(program ?? "", args, { stdio: ["inherit", "inherit", "inherit", 3, 4] });
  const forwarded = (["SIGINT", "SIGTERM", "SIGHUP"] as const).map((signal) => {
    const forward = () => child.kill(signal);
    process.on(signal, forward);
    return { signal, forward };
  });
  child.on("error", (error) => {
    console.error(`e2e/browser-namespace.ts: ${program}: ${error.message}`);
    then();
    process.exit(127);
  });
  child.on("exit", (code, signal) => {
    for (const { signal, forward } of forwarded) process.off(signal, forward);
    then();
    process.exit(code ?? (signal === null ? 1 : 128 + constants.signals[signal]));
  });
}

/** The prefix of each launch's directory under `tmpdir()`, which holds the proxy's socket. */
export const launchPrefix = "dispatch-browser-net-";

/** Whether a connection to the Unix socket `path` is refused: nothing listens there, so the
 *  launch that made it is gone. A socket that answers belongs to a launch still running. */
function socketRefuses(path: string): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const socket = createConnection({ path });
  socket.once("connect", () => {
    socket.destroy();
    resolve(false);
  });
  socket.once("error", (error: NodeJS.ErrnoException) => {
    resolve(error.code === "ECONNREFUSED" || error.code === "ENOENT");
  });
  return promise;
}

/** Removes the directories earlier launches left under `root`: a launch removes its own when
 *  its browser exits, and a SIGKILL of its process group (Playwright's on a second Ctrl-C or a
 *  failed close) leaves it. A directory is left alone while its socket answers, which a running
 *  launch's does, and while it is under a minute old, which a launch between making it and
 *  listening in it is. */
export async function sweepStaleLaunches(root: string): Promise<void> {
  const now = Date.now();
  const stale = readdirSync(root)
    .filter((name) => name.startsWith(launchPrefix))
    .map((name) => join(root, name))
    .filter((path) => {
      try {
        return now - statSync(path).mtimeMs > 60_000;
      } catch {
        return false;
      }
    });
  await Promise.all(
    stale.map(async (path) => {
      if (await socketRefuses(join(path, String(proxyPort)))) {
        rmSync(path, { force: true, recursive: true });
      }
    })
  );
}

/** `launch <Chromium's arguments>`: on the host, the proxy's host half on a Unix socket, and the
 *  namespace with the browser in it. */
async function launch(args: readonly string[]): Promise<void> {
  const executable = chromiumExecutable(args);
  await sweepStaleLaunches(tmpdir());
  const directory = mkdtempSync(join(tmpdir(), launchPrefix));
  const server = loopbackSocksServer(resolverRules(args));
  try {
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.once("error", reject);
    server.listen(join(directory, String(proxyPort)), resolve);
    await promise;
  } catch (error) {
    rmSync(directory, { force: true, recursive: true });
    throw error;
  }
  runAsChild(
    inNamespace([
      process.execPath,
      fileURLToPath(import.meta.url),
      "inside",
      directory,
      "--",
      executable,
      ...args,
      `--proxy-server=socks5://127.0.0.1:${proxyPort}`,
      "--proxy-bypass-list=<-loopback>",
    ]),
    () => {
      server.close();
      rmSync(directory, { force: true, recursive: true });
    }
  );
}

/** `inside <directory> -- <command>`: in the namespace, 127.0.0.1:1080 carried to the host half's
 *  socket under `directory`, then the browser. */
async function inside(argv: readonly string[]): Promise<void> {
  const [directory, separator, ...command] = argv;
  if (directory === undefined || separator !== "--" || command.length === 0) {
    throw new Error("usage: browser-namespace.ts inside <directory> -- <command>...");
  }
  await relaySocketsToPorts(directory, [{ listenPort: proxyPort, socketPort: proxyPort }]);
  runAsChild(command, () => {});
}

if (import.meta.main) {
  const [mode, ...rest] = process.argv.slice(2);
  const run = mode === "launch" ? launch(rest) : mode === "inside" ? inside(rest) : undefined;
  if (run === undefined) {
    console.error(
      "usage: browser-namespace.ts launch <Chromium's arguments>... | inside <directory> -- <command>..."
    );
    process.exit(2);
  }
  run.catch((error: unknown) => {
    console.error(
      `e2e/browser-namespace.ts: ${error instanceof Error ? error.message : String(error)}`
    );
    process.exit(70);
  });
}
