import { randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { BrowserContext } from "@playwright/test";

import { jsonLogFields } from "../scripts/dispatch-log-line";
import { stackBus } from "./harness-bus";
import { type HarnessListener, listeningPort, printedPort } from "./harness-listeners";
import { harnessPorts, stacksVariable, stackValue } from "./harness-ports";
import { type Harness, startHarness } from "./harness-start";
import { withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase } from "./psql";

export const iapAudience = "/projects/123456789012/global/backendServices/9876543210";

export interface IapPerson {
  readonly sub: string;
  readonly email: string;
  readonly hd: string;
}

export type IapForgery = "issuer" | "audience" | "expired" | "signature";

export interface IapPair {
  readonly origin: string;
  readonly processes: { readonly a: string; readonly b: string };
  readonly databaseUrl: string;
  setPeople(people: Readonly<Record<string, IapPerson>>): Promise<void>;
  signInAs(context: BrowserContext, id: string): Promise<void>;
  mint(id: string, forgery?: IapForgery): Promise<string>;
  readonly logDir: string | undefined;
  stop(): Promise<void>;
}

const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));

async function startOwnStores(server: string, database: string, logDir: string | undefined) {
  await createServerDatabase(server, database);
  const dir = mkdtempSync(join(tmpdir(), "dispatch-iap-bus-"));
  const discard = async () => {
    rmSync(dir, { force: true, recursive: true });
    await dropDatabase(server, database);
  };
  try {
    const bus = await stackBus({ dir }).start(0, logDir);
    return {
      busUrl: bus.url,
      stop: async () => {
        await bus.stop();
        await discard();
      },
    };
  } catch (error) {
    await discard();
    throw error;
  }
}

export async function startIapPair(
  options: { readonly database?: "own" | "stack" } = {}
): Promise<IapPair> {
  const binary = (process.env.DISPATCH_E2E_IAP_SERVER_BIN ?? "").trim();
  if (binary === "") {
    throw new Error(
      "The signed-IAP account rows need DISPATCH_E2E_IAP_SERVER_BIN: the test-only IAP process " +
        "entry, `go test -c $(scripts/nats-server-stamp.sh) -tags testhooks -o <build>/dispatch-iap-e2e ./cmd/dispatchd` " +
        "from packages/envoy, built remotely beside the server (packages/envoy/cmd/dispatchd/iap_fixture_entry_test.go)."
    );
  }
  const stackDatabase = stackValue(process.env, "DATABASE_URL") ?? "";
  if (stackDatabase === "") throw new Error("the signed-IAP pair needs the stack's DATABASE_URL");
  const shared = options.database === "stack";
  const signingKey = shared
    ? (stackValue(process.env, "DISPATCH_E2E_SIGNING_KEY") ?? "")
    : randomBytes(32).toString("base64url");
  if (signingKey === "") {
    throw new Error(
      "a pair over the stack's database needs the stack's DISPATCH_E2E_SIGNING_KEY (e2e/harness-pool.ts)"
    );
  }
  const server = withDatabase(stackDatabase, "postgres");
  const name = shared ? "" : `dispatch_iap_${process.pid}_${randomBytes(3).toString("hex")}`;
  const database = shared ? stackDatabase : withDatabase(stackDatabase, name);
  const ports = harnessPorts();
  const logDir = stackValue(process.env, "DISPATCH_E2E_SERVER_LOG_DIR");
  const pairLogDir = logDir === undefined ? undefined : `${logDir}/iap`;
  if (pairLogDir !== undefined) mkdirSync(pairLogDir, { recursive: true });
  const own = shared ? undefined : await startOwnStores(server, name, pairLogDir);
  const env: Record<string, string> = {
    [stacksVariable]: "",
    DATABASE_URL: database,
    DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET:
      stackValue(process.env, "DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET") ?? "",
    DISPATCH_E2E_IAP_AUDIENCE: iapAudience,
    DISPATCH_E2E_IAP_SERVER_BIN: binary,
    DISPATCH_E2E_IDENTITY: "iap",
    DISPATCH_E2E_NATS_URLS: own?.busUrl ?? stackValue(process.env, "DISPATCH_E2E_NATS_URLS") ?? "",
    DISPATCH_E2E_PORT: "",
    DISPATCH_E2E_PORT_A: "",
    DISPATCH_E2E_PORT_B: "",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_SIGNIN: "",
    DISPATCH_E2E_PG_RELAY_PORT: "",
    DISPATCH_E2E_SIGNING_KEY: signingKey,
    DISPATCH_E2E_STACK_COUNT: "1",
    FAKE_BROKER_PORT: String(ports.fakeBroker.port || ""),
    FAKE_ENVOY_PORT: String(ports.fakeEnvoy.port),
    FAKE_GITHUB_PORT: String(ports.fakeGithub.port),
    FAKE_MODEL_PORT: String(ports.fakeModel.port || ""),
    ...(pairLogDir === undefined ? {} : { DISPATCH_E2E_SERVER_LOG_DIR: pairLogDir }),
  };
  const pairServer = {
    argv: ["bash", script("run-server.sh")],
    deployed: false,
    health: "/healthz",
    heldAhead: { keeperEnv: "DISPATCH_E2E_LISTEN_FROM", portEnv: "DISPATCH_E2E_SERVER_PORT" },
    report: (line: string) => listeningPort(jsonLogFields(line)),
  } as const;
  const listeners: HarnessListener[] = [
    {
      argv: ["bun", script("iap-fixture-proxy.ts")],
      deployed: false,
      env: { IAP_E2E_AUDIENCE: iapAudience },
      id: "iap-fixture-proxy",
      key: "dispatch",
      name: "the IAP fixture proxy",
      report: printedPort(/^iap fixture proxy on http:\/\/127\.0\.0\.1:(\d+)$/),
    },
    {
      ...pairServer,
      env: { DISPATCH_E2E_PROCESS_NAME: "iap-a" },
      id: "iap-a",
      key: "dispatchA",
      name: "IAP Dispatch A",
    },
    {
      ...pairServer,
      env: { DISPATCH_E2E_PROCESS_NAME: "iap-b" },
      id: "iap-b",
      key: "dispatchB",
      name: "IAP Dispatch B",
    },
  ];
  let harness: Harness | undefined;
  try {
    harness = await startHarness({ env, listeners });
  } catch (error) {
    await own?.stop();
    throw error;
  }
  const started = harness;
  const origin = `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT}`;
  const proxied = async (path: string, init: RequestInit = {}) => {
    const response = await fetch(`${origin}${path}`, init);
    if (!response.ok)
      throw new Error(`IAP fixture proxy ${path}: ${response.status} ${await response.text()}`);
    return response;
  };
  return {
    databaseUrl: database,
    logDir: pairLogDir,
    mint: async (id, forgery) => {
      const response = await proxied("/_iap/mint", {
        body: JSON.stringify({ forgery, person: id }),
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      return ((await response.json()) as { assertion: string }).assertion;
    },
    origin,
    processes: {
      a: `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT_A}`,
      b: `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT_B}`,
    },
    setPeople: async (people) => {
      await proxied("/_iap/people", {
        body: JSON.stringify(people),
        headers: { "Content-Type": "application/json" },
        method: "PUT",
      });
    },
    signInAs: async (context, id) => {
      await context.addCookies([
        { domain: "127.0.0.1", name: "iap_e2e_person", path: "/", sameSite: "Lax", value: id },
      ]);
    },
    stop: async () => {
      await started.stop();
      await own?.stop();
    },
  };
}
