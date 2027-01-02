import { closeSync, mkdirSync, openSync, readFileSync, statSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { goOutput } from "@legion/test-fixtures/go-command";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";
import { z } from "zod";

const {
  LEGION_E2E_ENVOY_STACK,
  LEGION_ENVOY_STACK_BIN: configuredStackBin,
  TEST_SRCDIR,
  BUN_RUNNER_RUNFILE_ONLY_ENVOY_STACK_BINARIES: stackRunfile,
} = process.env;
const LEGION_ENVOY_STACK_BIN =
  configuredStackBin ||
  (TEST_SRCDIR && stackRunfile ? path.join(TEST_SRCDIR, stackRunfile) : undefined);

export const envoyStackEnabled = LEGION_E2E_ENVOY_STACK === "1";

export interface EnvoyStack {
  readonly envoyUrl: string;
  readonly natsUrl: string;
  readonly natsHostPort: string;
  readonly monitorUrl: string;
  readonly seedFile?: string;
  exited(): string | undefined;
  stop(): Promise<void>;
}

export function useEnvoyStackDirectory(): string {
  return temporaryDirectory("envoy-stack");
}

export type StackServer = "dispatch" | "listener";

export type PortChosen = (server: StackServer, port: number) => Promise<void>;

export interface EnvoyStackOptions {
  readonly work: string;
  readonly listenerEnv?: Readonly<Record<string, string>>;
  readonly natsConfig?: string;
  readonly portChosen?: PortChosen;
  readonly privateProjectsSynced?: boolean;
  readonly native?: { readonly introspect: string };
  readonly signal?: AbortSignal;
}

export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../envoy");
const TAIL_LINES = 10;
export const STOP_GRACE_MS = 10_000;

const STACK_COMMANDS: Readonly<Record<string, string>> = {
  natsd: "./internal/testnats/cmd/natsd",
  fixturebuckets: "./internal/testnats/cmd/fixturebuckets",
  listener: "./cmd/listener",
  catchup: "./cmd/catchup",
  fanout: "./cmd/fanout",
  "role-service": "./cmd/role-service",
  dispatch: "./cmd/dispatch",
  calloutd: "./internal/testnats/cmd/calloutd",
  cipherd: "./cmd/cipherd",
  "dev-oidc-issuer": "./cmd/dev-oidc-issuer",
  "dev-proxy-stands": "./cmd/dev-proxy-stands",
  "agent-secrets": "./cmd/cipher",
  "ci-report": "./cmd/ci-report",
  "spec-check": "./cmd/spec-check",
};

function refuseUnlisted(entries: readonly (readonly [string, string])[]): void {
  const unlisted = entries
    .filter(([name, pkg]) => !Object.hasOwn(STACK_COMMANDS, name) || STACK_COMMANDS[name] !== pkg)
    .map(([, pkg]) => pkg);
  if (unlisted.length > 0) {
    throw new Error(
      `STACK_COMMANDS (packages/envoy-client/test/envoy-stack.ts) names no ${unlisted.join(" and no ")}: add each there and to //packages/envoy:envoy_stack_binaries`
    );
  }
}

export interface GoBuild {
  readonly bin: string;
  readonly packages: readonly string[];
  readonly stack: string;
  readonly binaries: string;
  readonly module?: string;
  readonly env?: Readonly<Record<string, string>>;
  readonly signal?: AbortSignal;
}

const NATS_SERVER_COMMANDS = new Set(
  ["natsd", "fixturebuckets"].map((name) => STACK_COMMANDS[name])
);

function natsServerStamp(module: string): string[] {
  const helper = path.join(module, "scripts", "nats-server-stamp.sh");
  const result = Bun.spawnSync([helper], { stdout: "pipe", stderr: "pipe" });
  if (result.exitCode !== 0) {
    throw new Error(
      `cannot read the stamp rule's flags from ${helper}: ${result.stderr.toString()}`
    );
  }
  return result.stdout.toString().trim().split("\n");
}

export async function buildGoBinaries(build: GoBuild): Promise<void> {
  if (Bun.which("go") === null) {
    throw new Error(`the ${build.stack} stack needs go on PATH to build ${build.binaries}`);
  }
  const module = build.module ?? ENVOY_MODULE;
  const servers = build.packages.filter((pkg) => NATS_SERVER_COMMANDS.has(pkg));
  const builds: { flags: string[]; packages: string[] }[] = [
    { flags: [], packages: build.packages.filter((pkg) => !NATS_SERVER_COMMANDS.has(pkg)) },
    { flags: servers.length > 0 ? natsServerStamp(module) : [], packages: servers },
  ].filter(({ packages }) => packages.length > 0);
  let failure: unknown;
  try {
    for (const { flags, packages } of builds) {
      await goOutput(
        ["build", "-tags", "testhooks", ...flags, "-o", `${build.bin}${path.sep}`, ...packages],
        {
          cwd: module,
          ...(build.env === undefined ? {} : { env: build.env }),
          ...(build.signal === undefined ? {} : { signal: build.signal }),
        }
      );
    }
  } catch (error) {
    failure = error;
  }
  if (build.signal?.aborted === true) {
    throw new Error(`go build ${build.packages.join(" ")} was stopped: its start was stopped`);
  }
  if (failure !== undefined) throw failure;
}

export function prebuiltStackBin(names: readonly string[]): string | undefined {
  refuseUnlisted(names.map((name) => [name, STACK_COMMANDS[name] ?? name] as const));
  if (!LEGION_ENVOY_STACK_BIN) return undefined;
  const bin = LEGION_ENVOY_STACK_BIN;
  const setting = `LEGION_ENVOY_STACK_BIN=${JSON.stringify(bin)}`;
  if (!path.isAbsolute(bin)) throw new Error(`${setting} names no absolute directory`);
  const missing = names.filter(
    (name) => statSync(path.join(bin, name), { throwIfNoEntry: false })?.isFile() !== true
  );
  if (missing.length > 0) {
    throw new Error(`${setting} holds no ${missing.join(" and no ")} as a regular file`);
  }
  return bin;
}

export async function checkoutBinaries(build: Omit<GoBuild, "module" | "env">): Promise<string> {
  refuseUnlisted(build.packages.map((pkg) => [path.basename(pkg), pkg] as const));
  const prebuilt = prebuiltStackBin(build.packages.map((pkg) => path.basename(pkg)));
  if (prebuilt !== undefined) return prebuilt;
  await buildGoBinaries(build);
  return build.bin;
}

interface ServerStart {
  readonly command: readonly string[];
  readonly env: Readonly<Record<string, string>>;
  readonly log: string;
  readonly cwd?: string;
}

function startServer(
  start: ServerStart,
  held?: { readonly fd: number; readonly fdEnv: string }
): Subprocess {
  const out = openSync(start.log, "a");
  try {
    return Bun.spawn([...start.command], {
      ...(start.cwd === undefined ? {} : { cwd: start.cwd }),
      env: held === undefined ? { ...start.env } : { ...start.env, [held.fdEnv]: "3" },
      stdio: held === undefined ? ["ignore", out, out] : ["ignore", out, out, held.fd],
    });
  } finally {
    closeSync(out);
  }
}

export async function startOnHeldPort(
  server: StackServer,
  fdEnv: string,
  portChosen: PortChosen | undefined,
  start: (port: number) => ServerStart
): Promise<{ readonly child: Subprocess; readonly port: number }> {
  const listener = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  try {
    if (!("fd" in listener) || typeof listener.fd !== "number") {
      throw new Error(
        `Bun.listen gave the socket held for ${server} no descriptor (fd) to pass on`
      );
    }
    const fd = listener.fd;
    await portChosen?.(server, listener.port);
    return { child: startServer(start(listener.port), { fd, fdEnv }), port: listener.port };
  } finally {
    listener.stop(true);
  }
}

export function tail(file: string, lines: number): string {
  try {
    return readFileSync(file, "utf8").trimEnd().split("\n").slice(-lines).join("\n");
  } catch {
    return "(no log)";
  }
}

function exitOf(what: string, child: Subprocess, log: string, lines: number): string | undefined {
  if (child.exitCode === null && child.signalCode === null) return undefined;
  return `${what} exited (${child.exitCode ?? child.signalCode}): ${tail(log, lines)}`;
}

export function throwIfExited(stack: EnvoyStack, doing: string): void {
  const exited = stack.exited();
  if (exited !== undefined) throw new Error(`${doing}: ${exited}`);
}

export function throwIfRowEnded(ended: AbortSignal, doing: string): void {
  if (ended.aborted) throw new Error(`stopped ${doing}: the row ended`);
}

export async function readInRow<T>(
  ended: AbortSignal,
  doing: string,
  exited: () => string | undefined,
  read: () => T | Promise<T>
): Promise<T> {
  throwIfRowEnded(ended, doing);
  let value: T;
  try {
    value = await read();
  } catch (error) {
    throwIfRowEnded(ended, doing);
    const exit = exited();
    if (exit === undefined) throw error;
    throw new Error(`${doing}: ${exit}`, { cause: error });
  }
  throwIfRowEnded(ended, doing);
  return value;
}

export async function untilStopped<T>(
  stopped: AbortSignal | undefined,
  operation: () => Promise<T>
): Promise<T> {
  if (stopped === undefined) return operation();
  if (stopped.aborted) throw new Error("stopped");
  const cancelled = Promise.withResolvers<never>();
  const stop = (): void => cancelled.reject(new Error("stopped"));
  stopped.addEventListener("abort", stop, { once: true });
  try {
    return await Promise.race([operation(), cancelled.promise]);
  } finally {
    stopped.removeEventListener("abort", stop);
  }
}

export async function releaseAll(releases: (() => Promise<void>)[], what: string): Promise<void> {
  const failures: unknown[] = [];
  for (let release = releases.pop(); release !== undefined; release = releases.pop()) {
    try {
      await release();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} of ${what} failed`);
  }
}

export interface ReadyBudget {
  readonly timeoutMs: number;
  readonly tailLines: number;
}

export async function awaitReady(
  what: string,
  child: Subprocess,
  log: string,
  budget: ReadyBudget,
  ready: (signal: AbortSignal) => Promise<boolean>
): Promise<void> {
  const timeoutMs = Math.max(0, budget.timeoutMs);
  const spent = AbortSignal.timeout(timeoutMs);
  const passed = Promise.withResolvers<false>();
  spent.addEventListener("abort", () => passed.resolve(false), { once: true });
  for (;;) {
    const exited = exitOf(what, child, log, budget.tailLines);
    if (exited !== undefined) throw new Error(exited);
    if (await Promise.race([ready(spent).catch(() => false), passed.promise])) return;
    if (spent.aborted) {
      const why =
        timeoutMs > 0
          ? `within ${timeoutMs} ms`
          : `by its deadline, which had passed ${-budget.timeoutMs} ms before its wait began`;
      throw new Error(`${what} was not ready ${why}: ${tail(log, budget.tailLines)}`);
    }
    await Bun.sleep(100);
  }
}

export type NotReadyReason =
  | { readonly kind: "guard" }
  | { readonly kind: "exited"; readonly status: number | string }
  | { readonly kind: "stopped" };

export function notReadyWords(reason: NotReadyReason): string {
  switch (reason.kind) {
    case "guard":
      return "was not ready by the guard in force";
    case "exited":
      return `exited (${reason.status})`;
    case "stopped":
      return "was not ready: its wait was stopped";
  }
}

export class PartNotReady extends Error {
  override readonly name = "PartNotReady";

  constructor(
    readonly part: string,
    readonly reason: NotReadyReason,
    readonly logTail: string,
    options?: ErrorOptions
  ) {
    const words = `${part} ${notReadyWords(reason)}`;
    super(reason.kind === "stopped" ? words : `${words}: ${logTail}`, options);
  }
}

function serving(
  what: string,
  child: Subprocess,
  log: string,
  stopped: AbortSignal | undefined,
  ready: (signal: AbortSignal) => Promise<boolean>,
  tailLines = TAIL_LINES
): () => Promise<boolean> {
  const checks = stopped ?? new AbortController().signal;
  return async () => {
    const status = child.exitCode ?? child.signalCode;
    if (status !== null) {
      throw new PartNotReady(what, { kind: "exited", status }, tail(log, tailLines));
    }
    if (checks.aborted) throw new PartNotReady(what, { kind: "stopped" }, "");
    return await ready(checks).catch(() => false);
  };
}

export async function untilServing(
  what: string,
  child: Subprocess,
  log: string,
  stopped: AbortSignal | undefined,
  ready: (signal: AbortSignal) => Promise<boolean>
): Promise<void> {
  const tailLines = 20;
  try {
    await until(`${what} to come up`, serving(what, child, log, stopped, ready, tailLines));
  } catch (error) {
    if (error instanceof PartNotReady) throw error;
    throw new PartNotReady(what, { kind: "guard" }, tail(log, tailLines), { cause: error });
  }
}

export type StartFailureReporter = (stack: string, failure: unknown) => void;

export function reportStartFailure(
  stack: string,
  failure: unknown,
  report?: StartFailureReporter
): void {
  if (report === undefined) console.error(`the ${stack} did not start:`, failure);
  else report(stack, failure);
}

const StatusSchema = z.object({ status: z.string() });
const JszSchema = z.object({
  account_details: z
    .array(z.object({ stream_detail: z.array(z.object({ name: z.string() })).optional() }))
    .optional(),
});

async function getJson<T>(
  url: string,
  schema: z.ZodType<T>,
  signal: AbortSignal
): Promise<T | undefined> {
  const response = await fetch(url, {
    signal: AbortSignal.any([signal, AbortSignal.timeout(2_000)]),
  });
  if (!response.ok) return undefined;
  const parsed = schema.safeParse(await response.json());
  return parsed.success ? parsed.data : undefined;
}

export async function stopProcess(child: Subprocess, signal: "SIGTERM" | "SIGINT"): Promise<void> {
  child.kill(signal);
  const timer = setTimeout(() => child.kill("SIGKILL"), STOP_GRACE_MS);
  await child.exited;
  clearTimeout(timer);
}

interface NativeKeys {
  readonly callout: string;
  readonly seedFile: string;
  readonly tokens: string;
  readonly grants: string;
}

interface NativeStart {
  readonly bin: string;
  readonly work: string;
  readonly natsUrl: string;
  readonly signal: AbortSignal | undefined;
  readonly started: (child: Subprocess) => void;
}

const EVERY_RIGHT = { Publish: [">"], Subscribe: [">"] };
const NATIVE_ACCOUNT = "system:serviceaccount:example-ns:example";
const NATIVE_SIGN_INS = {
  catchup: ["catchup-store", "catchup-answer"],
  fanout: ["fanout", "fanout-answer"],
  "role-service": ["role-service", "role-storage"],
} as const;
type NativeService = keyof typeof NATIVE_SIGN_INS;

function serviceToken(account: string): string {
  const now = Math.floor(Date.now() / 1_000);
  const parts = [
    { alg: "RS256", typ: "JWT" },
    { sub: account, iat: now, exp: now + 3_600 },
  ].map((part) => Buffer.from(JSON.stringify(part)).toString("base64url"));
  return [...parts, fixtureSecret("service")].join(".");
}

function makeNativeKeys(work: string): NativeKeys {
  const [callout, tokens, grants] = ["callout", "service-tokens", "service-grants"].map((name) =>
    path.join(work, name)
  ) as [string, string, string];
  for (const directory of [callout, tokens, grants]) mkdirSync(directory, { mode: 0o700 });
  for (const service of Object.keys(NATIVE_SIGN_INS)) {
    const account = `${NATIVE_ACCOUNT}-${service}`;
    writeFileSync(path.join(tokens, account), `${serviceToken(account)}\n`, { mode: 0o600 });
  }
  writeFileSync(path.join(grants, "session.json"), JSON.stringify(EVERY_RIGHT));
  return { callout, seedFile: path.join(work, "static-user.seed"), tokens, grants };
}

async function startCallout(
  start: NativeStart,
  keys: NativeKeys,
  introspect: string
): Promise<void> {
  const services = Object.entries(NATIVE_SIGN_INS).flatMap(([service, users]) =>
    users.map((user) => `${user}/-/*=${NATIVE_ACCOUNT}-${service}`)
  );
  const log = path.join(start.work, "calloutd.log");
  const calloutd = startServer({
    command: [
      path.join(start.bin, "calloutd"),
      ...["-keys", keys.callout],
      ...["-nats", start.natsUrl],
      ...["-introspect", introspect],
      ...["-services", services.join(" ")],
      ...["-service-tokens", keys.tokens],
      ...["-service-grants", keys.grants],
    ],
    env: {},
    log,
  });
  start.started(calloutd);
  await until(
    "calloutd to admit the stack's clients",
    serving("calloutd", calloutd, log, start.signal, async () =>
      readFileSync(log, "utf8").includes("calloutd: ready")
    )
  );
}

function nativeSettings(
  service: NativeService,
  natsUrl: string,
  tokenFile: string,
  port: number
): Readonly<Record<string, string>> {
  switch (service) {
    case "catchup":
      return {
        ENVOY_CATCHUP_NATS_URLS: natsUrl,
        ENVOY_CATCHUP_NATS_TOKEN_FILE: tokenFile,
        ENVOY_CATCHUP_HEALTH_PORT: String(port),
      };
    case "fanout":
      return {
        NATS_URLS: natsUrl,
        ENVOY_FANOUT_NATS_TOKEN_FILE: tokenFile,
        ENVOY_FANOUT_HEALTH_PORT: String(port),
      };
    case "role-service":
      return {
        NATS_URLS: natsUrl,
        NATS_SERVICE_TOKEN_FILE: tokenFile,
        ENVOY_ROLE_LISTEN_ADDR: `127.0.0.1:${port}`,
      };
  }
}

const holdPort = () => Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });

function freePort(): number {
  const held = holdPort();
  held.stop(true);
  return held.port;
}

async function startNativeService(
  service: NativeService,
  start: NativeStart,
  keys: NativeKeys
): Promise<() => string | undefined> {
  const tokenFile = path.join(keys.tokens, `${NATIVE_ACCOUNT}-${service}`);
  for (;;) {
    const port = freePort();
    const log = path.join(start.work, `${service}-${port}.log`);
    const child = startServer({
      command: [path.join(start.bin, service)],
      env: nativeSettings(service, start.natsUrl, tokenFile, port),
      log,
    });
    start.started(child);
    try {
      await until(
        `${service} to answer ready`,
        serving(service, child, log, start.signal, async (signal) => {
          const answer = await fetch(`http://127.0.0.1:${port}/readyz`, {
            signal: AbortSignal.any([signal, AbortSignal.timeout(2_000)]),
          });
          return answer.ok;
        })
      );
      return () => exitOf(service, child, log, TAIL_LINES);
    } catch (error) {
      const isPortTaken =
        error instanceof PartNotReady && error.logTail.includes("address already in use");
      if (!isPortTaken) throw error;
    }
  }
}

async function startNativeServices(
  start: NativeStart,
  keys: NativeKeys
): Promise<(() => string | undefined)[]> {
  const fanout = await startNativeService("fanout", start, keys);
  return [
    fanout,
    ...(await Promise.all([
      startNativeService("catchup", start, keys),
      startNativeService("role-service", start, keys),
    ])),
  ];
}

interface NatsServer {
  readonly name: string;
  readonly child: Subprocess;
  readonly log: string;
}

interface NatsAddresses {
  readonly client: string;
  readonly monitor: string;
}

const NATIVE_COPIES = 3;

function clusterArguments(): string[][] {
  const held = Array.from({ length: NATIVE_COPIES }, holdPort);
  for (const one of held) one.stop(true);
  const addresses = held.map(({ port }) => `nats://127.0.0.1:${port}`);
  return addresses.map((address, at) => [
    ...["-a", "127.0.0.1"],
    ...["-n", `natsd-${at}`],
    ...["-cluster_name", "envoy-stack"],
    ...["-cluster", address],
    ...["-routes", addresses.filter((other) => other !== address).join(",")],
    "-no_advertise",
  ]);
}

async function untilUp(
  { name, child, log }: NatsServer,
  signal: AbortSignal | undefined
): Promise<NatsAddresses> {
  let addresses: NatsAddresses | undefined;
  await until(
    `${name} to take connections`,
    serving(name, child, log, signal, async () => {
      addresses = natsdAddresses(log);
      return addresses !== undefined;
    })
  );
  if (addresses === undefined) throw new Error(`${name} reported no ports: ${tail(log, 10)}`);
  return addresses;
}

async function untilHealthy(
  { name, child, log }: NatsServer,
  { monitor }: NatsAddresses,
  signal: AbortSignal | undefined
): Promise<void> {
  await until(
    `${name} to answer healthy`,
    serving(
      name,
      child,
      log,
      signal,
      async (stopped) =>
        (await getJson(`http://${monitor}/healthz`, StatusSchema, stopped))?.status === "ok"
    )
  );
}

export async function startEnvoyStack(options: EnvoyStackOptions): Promise<EnvoyStack> {
  const { PATH = "" } = process.env;
  const work = options.work;
  const processes: Subprocess[] = [];
  const stop = async () => {
    for (const child of processes.reverse()) await stopProcess(child, "SIGTERM");
  };
  const stopping = options.signal === undefined ? {} : { signal: options.signal };
  try {
    const bin = await checkoutBinaries({
      bin: path.join(work, "bin"),
      packages: [
        "./internal/testnats/cmd/natsd",
        "./internal/testnats/cmd/fixturebuckets",
        "./cmd/listener",
        ...(options.native === undefined
          ? []
          : [
              "./internal/testnats/cmd/calloutd",
              "./cmd/fanout",
              "./cmd/catchup",
              "./cmd/role-service",
            ]),
      ],
      stack: "Envoy",
      binaries: "natsd, fixturebuckets, the listener and the services the stack starts",
      ...stopping,
    });
    const natsHome = path.join(work, "nats-home");
    const listenerHome = path.join(work, "listener-home");
    mkdirSync(natsHome);
    mkdirSync(listenerHome);
    const natsArgs = ["-p", "-1", "-m", "-1"];
    if (options.natsConfig !== undefined) natsArgs.push("-c", options.natsConfig);
    const keys = options.native === undefined ? undefined : makeNativeKeys(work);
    if (keys !== undefined) {
      natsArgs.push("-callout-keys", keys.callout, "-callout-static-seed", keys.seedFile);
    }
    const startNats = (name: string, args: readonly string[]): NatsServer => {
      const log = path.join(work, `${name}.log`);
      const store = path.join(work, `${name}-store`);
      const child = startServer({
        command: [path.join(bin, "natsd"), ...natsArgs, "-store_dir", store, ...args],
        env: { ...bunCacheOff, PATH, HOME: natsHome },
        log,
      });
      processes.push(child);
      return { name, child, log };
    };
    const [ownArgs = [], ...peerArgs] = keys === undefined ? [] : clusterArguments();
    const natsd = startNats("natsd", ownArgs);
    const addresses = await untilUp(natsd, options.signal);
    const peers = peerArgs.map((args, at) => startNats(`natsd-${at + 1}`, args));
    await Promise.all([
      untilHealthy(natsd, addresses, options.signal),
      ...peers.map(async (peer) =>
        untilHealthy(peer, await untilUp(peer, options.signal), options.signal)
      ),
    ]);
    const natsLog = natsd.log;
    const natsHostPort = addresses.client;
    const natsUrl = `nats://${natsHostPort}`;
    const monitor = `http://${addresses.monitor}`;
    options.signal?.throwIfAborted();
    const seedFile = keys?.seedFile ?? options.listenerEnv?.["NATS_NKEY_SEED_FILE"];
    const ciEvidence =
      options.listenerEnv?.["ENVOY_GITHUB_CI_COPIES"] === "on" ? ["-ci-evidence"] : [];
    const privateProjects =
      options.privateProjectsSynced === true ? ["-private-projects-synced"] : [];
    const nativeStores =
      keys === undefined
        ? []
        : ["-native-stores", "-role-stores", "-replicas", String(NATIVE_COPIES)];
    const provision = Bun.spawn(
      [
        path.join(bin, "fixturebuckets"),
        ...["-url", natsUrl],
        ...ciEvidence,
        ...privateProjects,
        ...nativeStores,
      ],
      {
        env: {
          PATH,
          ...(seedFile === undefined ? {} : { FIXTUREBUCKETS_NKEY_SEED_FILE: seedFile }),
        },
        stdout: "ignore",
        stderr: "pipe",
        ...stopping,
      }
    );
    const [provisionError, provisionCode] = await Promise.all([
      new Response(provision.stderr).text(),
      provision.exited,
    ]);
    options.signal?.throwIfAborted();
    if (provisionCode !== 0) {
      throw new Error(
        `fixturebuckets -url ${natsUrl} exited ${provisionCode}: ${provisionError}\n${tail(natsLog, TAIL_LINES)}`
      );
    }

    const services: (() => string | undefined)[] = [];
    if (options.native !== undefined && keys !== undefined) {
      const started = (child: Subprocess): void => void processes.push(child);
      const start = { bin, work, natsUrl, signal: options.signal, started };
      await startCallout(start, keys, options.native.introspect);
      services.push(...(await startNativeServices(start, keys)));
    }

    const listenerLog = path.join(work, "listener.log");
    const { child: listener, port: listenerPort } = await startOnHeldPort(
      "listener",
      "ENVOY_LISTEN_FD",
      options.portChosen,
      (port) => ({
        command: [path.join(bin, "listener")],
        env: {
          PATH,
          HOME: listenerHome,
          PORT: String(port),
          ENVOY_LISTEN_HOST: "127.0.0.1",
          ENVOY_MACHINE_ID: `envoy-stack-${process.pid}`,
          NATS_URLS: natsUrl,
          ...options.listenerEnv,
          ...(keys === undefined ? {} : { NATS_NKEY_SEED_FILE: keys.seedFile }),
        },
        log: listenerLog,
      })
    );
    processes.push(listener);
    const envoyUrl = `http://127.0.0.1:${listenerPort}`;
    await until(
      "the listener to answer healthy",
      serving(
        "the listener",
        listener,
        listenerLog,
        options.signal,
        async (signal) =>
          (await getJson(`${envoyUrl}/healthz`, StatusSchema, signal))?.status === "healthy"
      )
    );
    await until(
      "natsd to hold the ENVOY_NOTIFICATIONS stream",
      serving("natsd", natsd.child, natsLog, options.signal, async (signal) => {
        const jsz = await getJson(`${monitor}/jsz?streams=true`, JszSchema, signal);
        return (jsz?.account_details ?? []).some((account) =>
          (account.stream_detail ?? []).some((stream) => stream.name === "ENVOY_NOTIFICATIONS")
        );
      })
    );
    const exited = () =>
      [natsd, ...peers]
        .map(({ name, child, log }) => exitOf(name, child, log, TAIL_LINES))
        .find((exit) => exit !== undefined) ??
      exitOf("the listener", listener, listenerLog, TAIL_LINES) ??
      services.map((exit) => exit()).find((exit) => exit !== undefined);
    if (options.signal?.aborted === true) throw new Error("the Envoy stack's start was stopped");
    return {
      envoyUrl,
      natsUrl,
      natsHostPort,
      monitorUrl: monitor,
      ...(keys === undefined ? {} : { seedFile: keys.seedFile }),
      exited,
      stop,
    };
  } catch (error) {
    await stop();
    throw error;
  }
}

export function startStoppableEnvoyStack(options: Omit<EnvoyStackOptions, "signal">): {
  readonly started: Promise<EnvoyStack>;
  stop(): Promise<void>;
} {
  const stopStart = new AbortController();
  const started = startEnvoyStack({ ...options, signal: stopStart.signal });
  return {
    started,
    stop: async () => {
      stopStart.abort();
      const stack = await started.catch(() => undefined);
      await stack?.stop();
    },
  };
}

export function natsdAddresses(log: string): NatsAddresses | undefined {
  const text = readFileSync(log, "utf8");
  if (!text.includes("Server is ready")) return undefined;
  const client = /Listening for client connections on (\S+:\d+)/.exec(text)?.[1];
  const monitor = /Starting http monitor on (\S+:\d+)/.exec(text)?.[1];
  return client === undefined || monitor === undefined ? undefined : { client, monitor };
}
