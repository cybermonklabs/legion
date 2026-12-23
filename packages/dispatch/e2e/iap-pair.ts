/** The isolated signed-IAP pair the account rows repeat their identity rows against: two Dispatch
 *  processes under `DISPATCH_IDENTITY=iap` behind the IAP fixture proxy (e2e/iap-fixture-proxy.ts),
 *  on a database of their own, beside the run's OIDC pair and apart from it.
 *
 *  Each process is the test-only IAP process entry `DISPATCH_E2E_IAP_SERVER_BIN` names: the
 *  cmd/dispatch test binary (`dispatch-iap-e2e` of
 *  `//packages/envoy:dispatch_e2e_verified_github_binaries` in the Bazel target, or
 *  `go test -c -tags testhooks ./cmd/dispatch` in a run outside Bazel) run in its
 *  IAP fixture role (packages/envoy/cmd/dispatch/iap_fixture_entry_test.go), which starts the real
 *  application with the proxy's key set as `bootConfig.IAPKeySetURL`. Production's issuer,
 *  audience, ES256 and expiry checks stay; nothing in a production build can name another key set.
 *  e2e/run-server.sh starts each process (`DISPATCH_E2E_IDENTITY=iap`), as it starts every server
 *  of the suite, and e2e/harness-start.ts starts the three in order, holding both processes'
 *  ports before the proxy starts, as it does for the OIDC pair.
 *
 *  The pair reads the stack's fake GitHub and fake Envoy and nothing else of the stack: by default
 *  its own database, its own signing key, no bus, and the stack's throwaway GitHub-link client
 *  secret, so the fake GitHub's one OAuth App takes its token requests. A row that starts the pair
 *  stops it, and its database is dropped. `{ database: "stack" }` starts it over the stack's own
 *  database instead, under the stack's signing key, for the one row whose point is a durable store
 *  two identity configurations share: the store the OIDC pair wrote, read by a process whose
 *  sign-in issuer is IAP's; that database is the stack's and is never dropped. With no
 *  `DISPATCH_E2E_IAP_SERVER_BIN` the start fails naming it: a run of the account spec without the
 *  fixture binary fails its IAP rows, never skips them. */
import { randomBytes } from "node:crypto";
import { mkdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { BrowserContext } from "@playwright/test";

import { jsonLogFields } from "../scripts/dispatch-log-line";
import { type HarnessListener, listeningPort, printedPort } from "./harness-listeners";
import { harnessPorts, stacksVariable, stackValue } from "./harness-ports";
import { type Harness, startHarness } from "./harness-start";
import { withDatabase } from "./pg-url";
import { dropDatabase, sqlAt } from "./psql";

/** The audience the proxy signs for and both processes require, the shape IAP signs for a load
 *  balancer's backend service, with the project number of the existing tests' made-up values. */
export const iapAudience = "/projects/123456789012/global/backendServices/9876543210";

/** A person the proxy signs in. */
export interface IapPerson {
  readonly sub: string;
  readonly email: string;
  readonly hd: string;
}

/** How an assertion is made wrong for a row that sends it to a process directly. */
export type IapForgery = "issuer" | "audience" | "expired" | "signature";

export interface IapPair {
  /** The proxy's origin, which both processes serve as their dashboard origin. */
  readonly origin: string;
  /** Each process's own origin, reached around the proxy. */
  readonly processes: { readonly a: string; readonly b: string };
  /** The pair's own database. */
  readonly databaseUrl: string;
  /** Replaces the people the proxy signs in, by the id a browser's cookie names. */
  setPeople(people: Readonly<Record<string, IapPerson>>): Promise<void>;
  /** Makes `context` a browser IAP signed in as the person `id` names, for the proxy's origin. */
  signInAs(context: BrowserContext, id: string): Promise<void>;
  /** An assertion for the person `id` names, made wrong by `forgery` when it is given. */
  mint(id: string, forgery?: IapForgery): Promise<string>;
  /** The directory each process copies its log into. */
  readonly logDir: string | undefined;
  stop(): Promise<void>;
}

const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));

/** Starts the pair; a failure stops what it started and drops a database of its own. */
export async function startIapPair(
  options: { readonly database?: "own" | "stack" } = {}
): Promise<IapPair> {
  const binary = (process.env.DISPATCH_E2E_IAP_SERVER_BIN ?? "").trim();
  if (binary === "") {
    throw new Error(
      "The signed-IAP account rows need DISPATCH_E2E_IAP_SERVER_BIN: the test-only IAP process " +
        "entry, `go test -c -tags testhooks -o <build>/dispatch-iap-e2e ./cmd/dispatch` from packages/envoy, built " +
        "remotely beside the server (packages/envoy/cmd/dispatch/iap_fixture_entry_test.go)."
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
  if (!shared) await sqlAt(server, [`create database ${name}`]);
  const database = shared ? stackDatabase : withDatabase(stackDatabase, name);
  const dropOwn = async () => {
    if (!shared) await dropDatabase(server, name);
  };
  const ports = harnessPorts();
  const logDir = stackValue(process.env, "DISPATCH_E2E_SERVER_LOG_DIR");
  const pairLogDir = logDir === undefined ? undefined : `${logDir}/iap`;
  // The pair's environment: the stack's fakes by their ports, its database and signing key, the
  // stack's GitHub-link client secret, and none of the OIDC pair's variables. The manifest is
  // emptied so the pair's ports are its own, not the stack's.
  const env: Record<string, string> = {
    [stacksVariable]: "",
    DATABASE_URL: database,
    DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET:
      stackValue(process.env, "DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET") ?? "",
    DISPATCH_E2E_IAP_AUDIENCE: iapAudience,
    DISPATCH_E2E_IAP_SERVER_BIN: binary,
    DISPATCH_E2E_IDENTITY: "iap",
    DISPATCH_E2E_NATS_URLS: "",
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
    bootMs: 600_000,
    deployed: false,
    health: "/healthz",
    heldAhead: { keeperEnv: "DISPATCH_E2E_LISTEN_FROM", portEnv: "DISPATCH_E2E_SERVER_PORT" },
    // The IAP entry is this tree's cmd/dispatch test binary, so its listening line is read through
    // jsonLogFields, the reader of this tree's own lines, which takes each form they are written in.
    report: (line: string) => listeningPort(jsonLogFields(line)),
  } as const;
  const listeners: HarnessListener[] = [
    {
      argv: ["bun", script("iap-fixture-proxy.ts")],
      bootMs: 30_000,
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
  if (pairLogDir !== undefined) mkdirSync(pairLogDir, { recursive: true });
  let harness: Harness | undefined;
  try {
    harness = await startHarness({ env, listeners });
  } catch (error) {
    await dropOwn();
    throw error;
  }
  const started = harness;
  const origin = `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT}`;
  const own = async (path: string, init: RequestInit = {}) => {
    const response = await fetch(`${origin}${path}`, init);
    if (!response.ok)
      throw new Error(`IAP fixture proxy ${path}: ${response.status} ${await response.text()}`);
    return response;
  };
  return {
    databaseUrl: database,
    logDir: pairLogDir,
    mint: async (id, forgery) => {
      const response = await own("/_iap/mint", {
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
      await own("/_iap/people", {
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
      await dropOwn();
    },
  };
}
