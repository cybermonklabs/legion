import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { closeSync, openSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Subprocess } from "bun";
import { connectNats, NATS_DIAL_PLAN, natsConnectionOptions } from "../src/nats-connection";
import { awaitReady, stopProcess } from "./envoy-stack";
import { type NatsWssRoute, startNatsWssRoute } from "./nats-wss-route";
import { startStallProxy } from "./stall-proxy";

const work = temporaryDirectory("nats-wss");
const cert = join(work, "server.pem");
const key = join(work, "server.key");
const dnsCert = join(work, "dns-server.pem");
const dnsKey = join(work, "dns-server.key");
const log = join(work, "nats.log");
const config = join(work, "nats.conf");
const tlsLog = join(work, "tls.log");
const tlsConfig = join(work, "tls.conf");
const client = join(import.meta.dir, "nats-wss-client.ts");
const user = nkeys.createUser();
const seed = new TextDecoder().decode(user.getSeed());
const natsBin = process.env.NATS_SERVER_BIN ?? process.env.TESTNATS_SERVER_2_15_4 ?? "nats-server";
let server: Subprocess | undefined;
let tcpUrl = "";
let wssUrl = "";
let tlsServer: Subprocess | undefined;
let tlsUrl = "";
let tlsMonitor = "";

interface ProbeSettings {
  readonly trusted?: boolean;
  readonly credential?: string;
  readonly reconnect?: boolean;
  readonly secondUrl?: string;
  readonly insecureEnvironment?: boolean;
  readonly caFile?: string;
}

async function probe(
  url: string,
  settings: ProbeSettings = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    NATS_TEST_URL: url,
    NATS_TEST_SEED: settings.credential ?? seed,
    NATS_TEST_RECONNECT: settings.reconnect === true ? "1" : "0",
  };
  if (settings.secondUrl !== undefined) env.NATS_TEST_URL2 = settings.secondUrl;
  else delete env.NATS_TEST_URL2;
  delete env.NATS_TEST_ADVERTISEMENT;
  delete env.NATS_TEST_SERVER_RESTART;
  delete env.NATS_TEST_DISCOVERY_CONTROL;
  delete env.NATS_TEST_DISCOVERY;
  if (settings.insecureEnvironment === true) env.NODE_TLS_REJECT_UNAUTHORIZED = "0";
  else delete env.NODE_TLS_REJECT_UNAUTHORIZED;
  if (settings.trusted !== false) env.NODE_EXTRA_CA_CERTS = settings.caFile ?? cert;
  else delete env.NODE_EXTRA_CA_CERTS;
  const child = Bun.spawn([process.execPath, client], { env, stdout: "pipe", stderr: "pipe" });
  const timer = setTimeout(() => child.kill("SIGKILL"), 12_000);
  try {
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  } finally {
    clearTimeout(timer);
  }
}

async function probeHost(host: "pi" | "claude", url: string): Promise<void> {
  const entry =
    host === "pi"
      ? join(import.meta.dir, "../../pi-envoy/test/nats-wss-host.ts")
      : join(import.meta.dir, "../../claude-envoy/tests/nats-wss-host.ts");
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    ENVOY_CONFIG_FILE: join(work, "missing-envoy.json"),
    ENVOY_INBOUND: "nats",
    ENVOY_URL: "http://127.0.0.1:9020",
    ENVOY_NATS_URL: url,
    NATS_NKEY_SEED: seed,
    NATS_TEST_SEED: seed,
    NATS_TEST_URL: url,
    NODE_EXTRA_CA_CERTS: cert,
  };
  delete env.NATS_AUTH;
  delete env.NATS_NKEY_SEED_FILE;
  delete env.NODE_TLS_REJECT_UNAUTHORIZED;
  const args =
    host === "pi"
      ? [
          "--preload",
          join(import.meta.dir, "../../pi-envoy/scripts/role-takeover/host-stub.ts"),
          entry,
        ]
      : [entry];
  const child = Bun.spawn([process.execPath, ...args], { env, stdout: "pipe", stderr: "pipe" });
  const timer = setTimeout(() => child.kill("SIGKILL"), 35_000);
  try {
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    const expected = host === "pi" ? "registered" : "delivered";
    if (code !== 0 || !stdout.includes(`${expected}\n`)) {
      throw new Error(`${host} session exited ${code}: ${stdout}\n${stderr}`);
    }
  } finally {
    clearTimeout(timer);
  }
}

function clusterConfig(
  name: string,
  wsPort: number,
  routePort: number,
  advertise: string,
  routes: string[]
): string {
  return `
    server_name: ${JSON.stringify(name)}
    authorization { users = [{ nkey: ${JSON.stringify(user.getPublicKey())} }] }
    cluster {
      name: "wss-test"
      host: "127.0.0.1"
      port: ${routePort}
      routes: ${JSON.stringify(routes)}
    }
    websocket {
      host: "127.0.0.1"
      port: ${wsPort}
      advertise: ${JSON.stringify(advertise)}
      tls {
        cert_file: ${JSON.stringify(dnsCert)}
        key_file: ${JSON.stringify(dnsKey)}
      }
    }
  `;
}

async function startClusterMember(
  configPath: string,
  logPath: string,
  children: Subprocess[]
): Promise<{ process: Subprocess; websocket: string; route: string }> {
  const fd = openSync(logPath, "w");
  let child: Subprocess;
  try {
    child = Bun.spawn([natsBin, "-c", configPath, "-a", "127.0.0.1", "-p", "-1"], {
      stdout: fd,
      stderr: fd,
    });
  } finally {
    closeSync(fd);
  }
  children.push(child);
  let websocket = "";
  let route = "";
  await awaitReady(
    "clustered nats-server",
    child,
    logPath,
    { timeoutMs: 15_000, tailLines: 20 },
    async () => {
      const text = readFileSync(logPath, "utf8");
      websocket =
        text.match(/Listening for websocket clients on (wss:\/\/127\.0\.0\.1:\d+)/)?.[1] ?? "";
      route = text.match(/Listening for route connections on (127\.0\.0\.1:\d+)/)?.[1] ?? "";
      return websocket !== "" && route !== "" && text.includes("Server is ready");
    }
  );
  return { process: child, websocket, route };
}

async function startDiscoverySession(
  url: string,
  advertised: string,
  discovery: boolean,
  logPath: string,
  children: Subprocess[]
): Promise<Subprocess> {
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    NODE_EXTRA_CA_CERTS: dnsCert,
    NODE_TLS_REJECT_UNAUTHORIZED: "1",
    NATS_TEST_URL: url,
    NATS_TEST_SEED: seed,
    NATS_TEST_RECONNECT: "0",
    NATS_TEST_SERVER_RESTART: "1",
    NATS_TEST_ADVERTISEMENT: advertised,
    NATS_TEST_DISCOVERY: discovery ? "1" : "0",
  };
  delete env.NATS_TEST_URL2;
  const fd = openSync(logPath, "w");
  let session: Subprocess;
  try {
    session = Bun.spawn([process.execPath, client], { env, stdout: fd, stderr: fd });
  } finally {
    closeSync(fd);
  }
  children.push(session);
  await awaitReady(
    "WSS session",
    session,
    logPath,
    { timeoutMs: 20_000, tailLines: 20 },
    async () => readFileSync(logPath, "utf8").includes("connected\n")
  );
  return session;
}

async function finishDiscoverySession(
  session: Subprocess,
  logPath: string
): Promise<{ code: number; output: string }> {
  let killed = false;
  const timer = setTimeout(() => {
    killed = true;
    session.kill("SIGKILL");
  }, 25_000);
  let code: number;
  try {
    code = await session.exited;
  } finally {
    clearTimeout(timer);
  }
  const output = readFileSync(logPath, "utf8");
  if (killed) throw new Error(`WSS session did not stop: ${output}`);
  return { code, output };
}

const HANDSHAKE_GUARD_MS = 15_000;
const ROLL_GUARD_MS = 150_000;

test(
  "a timed-out WSS handshake closes its socket",
  async () => {
    useRowGuard(HANDSHAKE_GUARD_MS);
    const proxy = await startStallProxy("127.0.0.1:0");
    try {
      proxy.stallNext(1);
      const outcome = await connectNats(
        connect,
        {
          ...natsConnectionOptions({
            servers: [proxy.url.replace("nats://", "wss://")],
            name: "stalled-handshake",
            credential: { kind: "seed", seed: { value: seed, source: "test" } },
          }),
          timeout: 5_000,
        },
        { ...NATS_DIAL_PLAN, budgetMs: 5_000 }
      ).then(
        async (connection) => {
          await connection.close();
          return "connected";
        },
        () => "rejected"
      );
      expect(outcome).toBe("rejected");
      expect(proxy.connections).toHaveLength(1);
      const [connection] = proxy.connections;
      if (connection === undefined) throw new Error("the client did not reach the stalled socket");
      await settled("the stalled socket to close before proxy cleanup", connection.closed);
    } finally {
      await proxy.close();
    }
  },
  HANDSHAKE_GUARD_MS
);

describe("session NATS transports against nats-server", () => {
  beforeAll(async () => {
    const openssl = Bun.spawnSync(
      [
        "openssl",
        "req",
        "-x509",
        "-newkey",
        "rsa:2048",
        "-nodes",
        "-days",
        "1",
        "-subj",
        "/CN=localhost",
        "-addext",
        "subjectAltName=DNS:localhost,IP:127.0.0.1",
        "-keyout",
        key,
        "-out",
        cert,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    if (openssl.exitCode !== 0) throw new Error(`openssl: ${openssl.stderr.toString()}`);
    const dnsOpenssl = Bun.spawnSync(
      [
        "openssl",
        "req",
        "-x509",
        "-newkey",
        "rsa:2048",
        "-nodes",
        "-days",
        "1",
        "-subj",
        "/CN=localhost",
        "-addext",
        "subjectAltName=DNS:localhost",
        "-keyout",
        dnsKey,
        "-out",
        dnsCert,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    if (dnsOpenssl.exitCode !== 0) {
      throw new Error(`openssl DNS certificate: ${dnsOpenssl.stderr.toString()}`);
    }
    writeFileSync(
      config,
      `
      authorization { users = [{ nkey: ${JSON.stringify(user.getPublicKey())} }] }
      websocket {
        host: "127.0.0.1"
        port: -1
        tls {
          cert_file: ${JSON.stringify(cert)}
          key_file: ${JSON.stringify(key)}
        }
      }
    `
    );
    const fd = openSync(log, "w");
    try {
      server = Bun.spawn(
        [
          process.env.NATS_SERVER_BIN ?? process.env.TESTNATS_SERVER_2_15_4 ?? "nats-server",
          "-c",
          config,
          "-a",
          "127.0.0.1",
          "-p",
          "-1",
        ],
        { stdout: fd, stderr: fd }
      );
    } finally {
      closeSync(fd);
    }
    await awaitReady("nats-server", server, log, { timeoutMs: 15_000, tailLines: 20 }, async () => {
      const text = readFileSync(log, "utf8");
      const tcp = text.match(/Listening for client connections on (127\.0\.0\.1:\d+)/)?.[1];
      const websocket = text.match(
        /Listening for websocket clients on (wss:\/\/127\.0\.0\.1:\d+)/
      )?.[1];
      if (tcp === undefined || websocket === undefined || !text.includes("Server is ready"))
        return false;
      tcpUrl = `nats://${tcp}`;
      wssUrl = websocket;
      return true;
    });
    writeFileSync(
      tlsConfig,
      `
      authorization { users = [{ nkey: ${JSON.stringify(user.getPublicKey())} }] }
      http: "127.0.0.1:-1"
      allow_non_tls: true
      tls {
        cert_file: ${JSON.stringify(cert)}
        key_file: ${JSON.stringify(key)}
      }
    `
    );
    const tlsFd = openSync(tlsLog, "w");
    try {
      tlsServer = Bun.spawn([natsBin, "-c", tlsConfig, "-a", "127.0.0.1", "-p", "-1"], {
        stdout: tlsFd,
        stderr: tlsFd,
      });
    } finally {
      closeSync(tlsFd);
    }
    await awaitReady(
      "nats-server that offers TLS",
      tlsServer,
      tlsLog,
      { timeoutMs: 10_000, tailLines: 20 },
      async () => {
        const text = readFileSync(tlsLog, "utf8");
        const client = text.match(/Listening for client connections on (127\.0\.0\.1:\d+)/)?.[1];
        const monitor = text.match(/Starting http monitor on (127\.0\.0\.1:\d+)/)?.[1];
        if (client === undefined || monitor === undefined || !text.includes("Server is ready"))
          return false;
        tlsUrl = `tls://${client}`;
        tlsMonitor = `http://${monitor}`;
        return true;
      }
    );
  }, 30_000);

  afterAll(async () => {
    if (server !== undefined) await stopProcess(server, "SIGTERM");
    if (tlsServer !== undefined) await stopProcess(tlsServer, "SIGTERM");
  }, 30_000);

  test("a trusted WSS client authenticates and receives a message", async () => {
    const result = await probe(wssUrl);
    expect(result).toEqual({ code: 0, stdout: "delivered\n", stderr: "" });
  }, 15_000);

  test("the existing TCP client authenticates and receives a message", async () => {
    const result = await probe(tcpUrl);
    expect(result).toEqual({ code: 0, stdout: "delivered\n", stderr: "" });
  }, 15_000);

  test("a tls:// server that offers TLS without requiring it admits the client over TLS, again after a reconnect", async () => {
    const result = await probe(tlsUrl, { reconnect: true });
    expect(result).toEqual({ code: 0, stdout: "delivered\n", stderr: "" });
    const listed = await fetch(`${tlsMonitor}/connz?state=closed`);
    const { connections } = (await listed.json()) as {
      connections: { readonly tls_version?: string }[];
    };
    expect(connections.map((one) => one.tls_version)).toEqual(["1.3", "1.3"]);
  });

  test("a Pi session registers over WSS and TCP", async () => {
    await probeHost("pi", wssUrl);
    await probeHost("pi", tcpUrl);
  }, 90_000);

  test("a Claude channel receives over WSS and TCP", async () => {
    await probeHost("claude", wssUrl);
    await probeHost("claude", tcpUrl);
  }, 90_000);

  test("a WSS session reconnects and receives on its existing subscription", async () => {
    const result = await probe(wssUrl, { reconnect: true });
    expect(result).toEqual({ code: 0, stdout: "delivered\n", stderr: "" });
  }, 15_000);

  test("concurrent TCP and WSS sessions both reconnect and receive", async () => {
    const result = await probe(tcpUrl, { reconnect: true, secondUrl: wssUrl });
    expect(result).toEqual({ code: 0, stdout: "delivered\n", stderr: "" });
  }, 15_000);

  test(
    "WSS ignores an advertised address after backend loss, with a discovery-following control",
    async () => {
      useRowGuard(ROLL_GUARD_MS);
      const children: Subprocess[] = [];
      let attempts = 0;
      let cleartextAttempts = 0;
      let unavailable = Promise.withResolvers<void>();
      let advertisedDial = Promise.withResolvers<void>();
      const serverName = Promise.withResolvers<string>();
      const trap = Bun.listen({
        hostname: "127.0.0.1",
        port: 0,
        socket: {
          data(socket, bytes) {
            if (bytes[0] === 22) {
              attempts += 1;
              advertisedDial.resolve();
            } else cleartextAttempts += 1;
            socket.end();
          },
        },
      });
      let route: NatsWssRoute | undefined;
      try {
        route = await startNatsWssRoute(dnsCert, dnsKey, {
          noBackend: () => unavailable.resolve(),
          serverName: serverName.resolve,
        });
        const wssRoute = route;
        const configuredAdvertisement = new URL(wssRoute.url).host;
        const internalAdvertisement = `127.0.0.1:${trap.port}`;
        const memberConfig = (name: string, advertise: string, routes: string[]) => {
          const path = join(work, `${name}.conf`);
          writeFileSync(path, clusterConfig(name, -1, -1, advertise, routes));
          return path;
        };
        const internal = await startClusterMember(
          memberConfig("internal", internalAdvertisement, []),
          join(work, "internal.log"),
          children
        );

        const roll = async (name: string, discovery: boolean) => {
          const first = await startClusterMember(
            memberConfig(`${name}-first`, configuredAdvertisement, [`nats://${internal.route}`]),
            join(work, `${name}-first.log`),
            children
          );
          wssRoute.pointTo(first.websocket);
          const logPath = join(work, `${name}-session.log`);
          const session = await startDiscoverySession(
            wssRoute.url,
            internalAdvertisement,
            discovery,
            logPath,
            children
          );
          const replacement = await startClusterMember(
            memberConfig(`${name}-replacement`, configuredAdvertisement, []),
            join(work, `${name}-replacement.log`),
            children
          );
          const before = attempts;
          unavailable = Promise.withResolvers<void>();
          advertisedDial = Promise.withResolvers<void>();
          wssRoute.pointTo(undefined);
          await stopProcess(first.process, "SIGTERM");
          await settled(
            discovery
              ? "a dial to the advertised address"
              : "a dial to the route without a backend",
            discovery ? advertisedDial.promise : unavailable.promise
          );
          wssRoute.pointTo(replacement.websocket);
          const result = await finishDiscoverySession(session, logPath);
          await stopProcess(replacement.process, "SIGTERM");
          return { ...result, internalDials: attempts - before };
        };

        const sniMember = await startClusterMember(
          memberConfig("sni", configuredAdvertisement, []),
          join(work, "sni.log"),
          children
        );
        wssRoute.pointTo(sniMember.websocket);
        const hostname = await probe(wssRoute.url, { caFile: dnsCert });
        if (hostname.code !== 0)
          throw new Error(
            `trusted hostname exited ${hostname.code}: ${hostname.stdout}\n${hostname.stderr}`
          );
        expect(hostname.stdout).toContain("delivered");
        expect(await settled("the routed ClientHello's server name", serverName.promise)).toBe(
          "localhost"
        );
        const beforeIp = wssRoute.connections;
        const ip = await probe(wssRoute.ipUrl, { caFile: dnsCert });
        expect(wssRoute.connections).toBeGreaterThan(beforeIp);
        expect(ip.code).not.toBe(0);
        expect(ip.stdout).not.toContain("delivered");
        expect(ip.stderr).toMatch(/certificate|hostname|alt.?name|TLS/i);
        await stopProcess(sniMember.process, "SIGTERM");

        const control = await roll("control", true);
        expect(control.internalDials).toBeGreaterThan(0);
        const session = await roll("session", false);
        if (session.code !== 0)
          throw new Error(`WSS session exited ${session.code}: ${session.output}`);
        expect(session.output).toBe("connected\ndelivered\n");
        expect(session.internalDials).toBe(0);
        expect(cleartextAttempts).toBe(0);
      } finally {
        try {
          for (const child of children.reverse()) {
            if (child.exitCode === null && child.signalCode === null) {
              await stopProcess(child, "SIGTERM");
            }
          }
        } finally {
          try {
            await route?.close();
          } finally {
            trap.stop(true);
          }
        }
      }
    },
    ROLL_GUARD_MS
  );

  test("WSS refuses an untrusted server certificate", async () => {
    const result = await probe(wssUrl, { trusted: false });
    expect(result.code).not.toBe(0);
    expect(result.stdout).not.toContain("delivered");
  }, 15_000);

  test("WSS refuses an untrusted certificate even when the environment disables TLS checks", async () => {
    const trusted = await probe(wssUrl, { insecureEnvironment: true });
    expect(trusted.code).toBe(0);
    expect(trusted.stdout).toContain("delivered");
    const result = await probe(wssUrl, { trusted: false, insecureEnvironment: true });
    expect(result.code).not.toBe(0);
    expect(result.stdout).not.toContain("delivered");
  }, 15_000);

  test("WSS refuses a different NATS identity", async () => {
    const otherSeed = new TextDecoder().decode(nkeys.createUser().getSeed());
    const result = await probe(wssUrl, { credential: otherSeed });
    expect(result.code).not.toBe(0);
    expect(result.stdout).not.toContain("delivered");
  }, 15_000);
});
