import { createECDH, randomUUID } from "node:crypto";
import { mkdir } from "node:fs/promises";
import { createServer, request } from "node:http";
import { fileURLToPath } from "node:url";
import { test } from "@playwright/test";

import { sessionCookieName } from "./api";
import { type StackBus, stackBus } from "./harness-bus";
import { targetedListeners } from "./harness-listeners";
import { harnessPorts, stackValue, withoutHarnessPort } from "./harness-ports";
import { webDistOf } from "./harness-processes";
import { type Harness, startHarness } from "./harness-start";
import {
  announceWait,
  Supervisor,
  startCheck,
  startRefusal,
  watchOutput,
} from "./local-instance-support";
import { withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase, openPsql, type PsqlConnection, sqlAt } from "./psql";

const here = fileURLToPath(new URL("..", import.meta.url));
const fake = fileURLToPath(new URL("./fake-push.ts", import.meta.url));

interface CookieGate {
  readonly origin: string;
  readonly workerLoads: readonly boolean[];
  forwardTo(port: string): void;
  stop(): Promise<void>;
}

async function startCookieGate(): Promise<CookieGate> {
  let port: string | undefined;
  const workerLoads: boolean[] = [];
  const proxy = createServer((incoming, outgoing) => {
    const path = incoming.url ?? "/";
    const signedIn =
      incoming.headers.cookie
        ?.split(";")
        .some((cookie) => cookie.trimStart().startsWith(`${sessionCookieName}=`)) === true;
    if (path.split("?", 1)[0] === "/sw.js") {
      workerLoads.push(signedIn);
    }
    if (!signedIn && !path.startsWith("/auth/_dev/signin?")) {
      outgoing.writeHead(302, { location: "/needs-session-cookie" }).end();
      return;
    }
    if (!port) {
      outgoing.writeHead(503).end();
      return;
    }
    const upstream = request(
      {
        hostname: "127.0.0.1",
        port,
        path,
        method: incoming.method,
        headers: incoming.headers,
      },
      (answer) => {
        outgoing.writeHead(answer.statusCode ?? 502, answer.headers);
        answer.pipe(outgoing);
      }
    );
    upstream.on("error", () => {
      if (!outgoing.headersSent) outgoing.writeHead(502);
      outgoing.end();
    });
    outgoing.on("close", () => upstream.destroy());
    incoming.pipe(upstream);
  });
  const listening = Promise.withResolvers<void>();
  proxy.once("error", listening.reject);
  proxy.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  const bound = proxy.address();
  if (!bound || typeof bound === "string") throw new Error("The cookie gate has no TCP address");
  return {
    origin: `http://127.0.0.1:${bound.port}`,
    workerLoads,
    forwardTo: (target) => {
      port = target;
    },
    stop: () => {
      const closed = Promise.withResolvers<void>();
      proxy.close(() => closed.resolve());
      proxy.closeAllConnections();
      return closed.promise;
    },
  };
}

export interface PushRig {
  readonly origin: string;
  readonly push: string;
  sql(...statements: string[]): Promise<string>;
  readonly applicationServerKey: string;
  readonly cookieGate?: CookieGate;
  restart(webDist: string): Promise<void>;
  openDatabaseSession(): PsqlConnection;
  startStandby(): Promise<PushStandby>;
}

interface PushStandby {
  readonly origin: string;
  readonly primaryPID: number;
  readonly standbyPID: number;
  crashPrimary(): Promise<void>;
}
export const pushTest = test.extend<{
  rig: PushRig;
  requireSessionCookie: boolean;
  withStandby: boolean;
}>({
  requireSessionCookie: [false, { option: true }],
  withStandby: [false, { option: true }],
  rig: [
    async ({ requireSessionCookie, withStandby }, use, info) => {
      const stack = stackValue(process.env, "DATABASE_URL");
      if (stack === undefined) throw new Error("The stack names no DATABASE_URL");
      const name = `push_${randomUUID().replaceAll("-", "_")}`;
      const database = withDatabase(stack, name);
      const listener = targetedListeners().find((row) => row.key === "dispatch");
      if (listener === undefined) throw new Error("The push test needs a local Dispatch server");
      const supervisor = new Supervisor();
      let server: Harness | undefined;
      let standby: Harness | undefined;
      let cookieGate: CookieGate | undefined;
      let bus: StackBus | undefined;
      let queries: PsqlConnection | undefined;
      await createServerDatabase(stack, name);
      try {
        if (requireSessionCookie) cookieGate = await startCookieGate();
        await mkdir(info.outputDir, { recursive: true });
        if (withStandby) {
          bus = await stackBus({ dir: info.outputPath("bus") }).start(0, info.outputDir);
        }
        let pushPort: string | undefined;
        const watched = watchOutput(
          supervisor.startPiped("the fake push service", ["bun", fake], here, process.env),
          info.outputPath("push-service.log"),
          (line) => {
            pushPort ??= /^fake push listening on 127\.0\.0\.1:(\d+)$/.exec(line)?.[1];
          }
        );
        const check = startCheck(watched, supervisor, "the fake push service", (reason) =>
          startRefusal(watched, `the fake push service ${reason}`)
        );
        if (pushPort === undefined) {
          const waited = announceWait("e2e/push-rig.ts", "the fake push service reports its port");
          try {
            while (pushPort === undefined) await check("reported its port");
          } finally {
            waited();
          }
        }
        const push = `http://127.0.0.1:${pushPort}`;
        const vapid = createECDH("prime256v1");
        const publicKey = vapid.generateKeys();
        const privateKey = vapid.getPrivateKey();
        const scalar = Buffer.alloc(32);
        privateKey.copy(scalar, scalar.length - privateKey.length);
        const ports = harnessPorts();
        const env = {
          ...withoutHarnessPort("dispatch"),
          DATABASE_URL: database,
          DISPATCH_E2E_SIGNIN: "",
          DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: randomUUID(),
          DISPATCH_E2E_PUSH_VAPID_KEY: scalar.toString("base64url"),
          DISPATCH_E2E_PUSH_ENDPOINT_ORIGINS: push,
          ...(bus ? { DISPATCH_E2E_NATS_URLS: bus.url } : {}),
          ...(cookieGate ? { DISPATCH_E2E_SERVER_URL: cookieGate.origin } : {}),
          ...(ports.fakeBroker.port ? { FAKE_BROKER_PORT: String(ports.fakeBroker.port) } : {}),
          ...(ports.fakeEnvoy.port ? { FAKE_ENVOY_PORT: String(ports.fakeEnvoy.port) } : {}),
          ...(ports.fakeGithub.port ? { FAKE_GITHUB_PORT: String(ports.fakeGithub.port) } : {}),
          ...(ports.fakeModel.port ? { FAKE_MODEL_PORT: String(ports.fakeModel.port) } : {}),
        };
        const start = (webDist: string, logDir = info.outputDir) =>
          startHarness({
            env: {
              ...env,
              DISPATCH_E2E_SERVER_WEB_DIST: webDist,
            },
            listeners: [cookieGate ? { ...listener, health: undefined } : listener],
            logDir,
          });
        server = await start(webDistOf("a"));
        queries = openPsql(database);
        if ((await queries.query("select current_database()")) !== name) {
          throw new Error(`The push fixture did not connect to ${name}`);
        }
        const limits = ["show statement_timeout"];
        const [own, stacks] = [await queries.query(...limits), await sqlAt(stack, limits)];
        if (own !== stacks) {
          throw new Error(
            `${name} has the statement_timeout ${own}, and the stack's database ${stacks}`
          );
        }
        const port = server.env.DISPATCH_E2E_PORT;
        cookieGate?.forwardTo(port);
        await use({
          origin: cookieGate?.origin ?? `http://127.0.0.1:${port}`,
          push,
          sql: queries.query,
          applicationServerKey: publicKey.toString("base64url"),
          cookieGate,
          openDatabaseSession: () => openPsql(database),
          startStandby: async () => {
            if (!server || cookieGate || standby || !bus)
              throw new Error("A standby needs one direct server and the option withStandby");
            const primary = server.processes.find(
              ({ listener }) => listener.key === "dispatch"
            )?.child;
            standby = await start(webDistOf("a"), info.outputPath("standby"));
            const peer = standby.processes.find(
              ({ listener }) => listener.key === "dispatch"
            )?.child;
            if (!primary?.pid || !peer?.pid)
              throw new Error("The fixture did not launch two processes");
            return {
              origin: `http://127.0.0.1:${standby.env.DISPATCH_E2E_PORT}`,
              primaryPID: primary.pid,
              standbyPID: peer.pid,
              crashPrimary: async () => {
                const exit = Promise.withResolvers<NodeJS.Signals | null>();
                primary.once("exit", (_code, signal) => exit.resolve(signal));
                if (!primary.kill("SIGKILL") || (await exit.promise) !== "SIGKILL") {
                  throw new Error("The primary Dispatch process did not crash");
                }
              },
            };
          },
          restart: async (webDist) => {
            if (!cookieGate) throw new Error("Restarting requires a stable front door");
            await server?.stop();
            server = await start(webDist);
            cookieGate.forwardTo(server.env.DISPATCH_E2E_PORT);
          },
        });
      } finally {
        queries?.close();
        await cookieGate?.stop();
        await server?.stop();
        await standby?.stop();
        await bus?.stop();
        await supervisor.stop();
        await dropDatabase(stack, name);
      }
    },
    { timeout: 600_000 },
  ],
});
