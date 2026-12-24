import { randomBytes } from "node:crypto";
import { fileURLToPath } from "node:url";

import { usesFakeBroker } from "./harness-broker";
import { usesFakeEmbedder } from "./harness-embedder";
import { githubEventsRun } from "./harness-github-events";
import type { HarnessListenerKey } from "./harness-ports";
import { binaryB, harnessProcessCount } from "./harness-processes";
import { usesRealBroker } from "./harness-real-broker";
import { harnessSignIn, oidcSignIn } from "./harness-signin";

export interface HarnessListener {
  readonly key: HarnessListenerKey;
  readonly name: string;
  readonly id: string;
  readonly argv: readonly string[];
  readonly env?: Readonly<Record<string, string>>;
  readonly heldAhead?: { readonly keeperEnv: string; readonly portEnv: string };
  readonly report: RegExp;
  readonly health?: string;
  readonly bootMs: number;
  readonly deployed: boolean;
}

const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));

const serverBootMs = 600_000;
const listenerBootMs = 30_000;

const dispatchServer = {
  argv: ["bash", script("run-server.sh")],
  bootMs: serverBootMs,
  deployed: false,
  health: "/healthz",
  report: /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)(?:\s|$)/,
} as const;

const clientSecret = randomBytes(32).toString("base64url");

export const harnessSigningKey = randomBytes(32).toString("base64url");

const TEST_ENV_ENTRY = /^(DISPATCH_TEST_[A-Z0-9_]+)=(.*)$/;

/** Parses `DISPATCH_E2E_B_ENV`, a whitespace- or comma-separated list of `DISPATCH_TEST_*`
 *  settings passed to Dispatch B alone in two-process mode. Refuses any setting outside
 *  `DISPATCH_TEST_*` and refuses overriding `DISPATCH_TEST_HOOKS`, which `run-server.sh` pins to
 *  `1`. Comma values inside a setting (such as `DISPATCH_TEST_BACKLINK_HOLD_ISSUES=A-1,B-1`) are
 *  kept intact. */
export function parseProcessBEnv(raw: string | undefined): readonly string[] {
  const trimmed = raw?.trim() ?? "";
  if (trimmed === "") return [];
  const tokens = trimmed.split(/(?:\s+|,(?=[A-Z_][A-Z0-9_]*=))/u).filter((t) => t.length > 0);
  const entries: string[] = [];
  for (const token of tokens) {
    const match = TEST_ENV_ENTRY.exec(token);
    if (match === null) {
      throw new Error(
        `DISPATCH_E2E_B_ENV accepts only DISPATCH_TEST_*=value settings, got ${JSON.stringify(token)}`
      );
    }
    if (match[1] === "DISPATCH_TEST_HOOKS") {
      throw new Error(
        `DISPATCH_E2E_B_ENV may not override DISPATCH_TEST_HOOKS (run-server.sh sets DISPATCH_TEST_HOOKS=1): ${JSON.stringify(token)}`
      );
    }
    entries.push(token);
  }
  return entries;
}

export interface DispatchListenersOptions {
  readonly bEnv?: string | undefined;
  readonly binaryB?: string | undefined;
  readonly processCount: 1 | 2;
  readonly signIn?: "dev" | "oidc";
  readonly webDistB?: string | undefined;
}

export function dispatchListenersFor({
  bEnv,
  binaryB: binaryForB,
  processCount,
  signIn = harnessSignIn,
  webDistB,
}: DispatchListenersOptions): HarnessListener[] {
  if (processCount === 1) {
    return [{ ...dispatchServer, id: "dispatch", key: "dispatch", name: "the Dispatch server" }];
  }
  const sharedKey = harnessSigningKey;
  const bTestEnv = parseProcessBEnv(bEnv);
  const rumInputs = { DISPATCH_E2E_RUM_FIXTURE: signIn === "dev" && !binaryForB ? "1" : "0" };
  const heldAhead = {
    keeperEnv: "DISPATCH_E2E_LISTEN_FROM",
    portEnv: "DISPATCH_E2E_SERVER_PORT",
  } as const;
  const signInInputs: Record<string, string> =
    signIn === "oidc"
      ? {
          DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
          DISPATCH_E2E_SIGNIN_CLIENT_SECRET: clientSecret,
          DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
          DISPATCH_E2E_SIGNING_KEY: sharedKey,
        }
      : { DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: sharedKey };
  const inputs = (
    name: string,
    webDist: string | undefined,
    binary: string | undefined,
    serverTestEnv: readonly string[]
  ) => ({
    ...signInInputs,
    ...rumInputs,
    DISPATCH_E2E_PROCESS_NAME: name,
    DISPATCH_E2E_SERVER_TEST_ENV: serverTestEnv.join("\n"),
    ...(webDist ? { DISPATCH_E2E_SERVER_WEB_DIST: webDist } : {}),
    ...(binary ? { DISPATCH_E2E_SERVER_BIN: binary } : {}),
  });
  const dispatchA = {
    ...dispatchServer,
    env: {
      ...inputs("a", undefined, undefined, []),
      DISPATCH_E2E_MIGRATE_STEP: binaryForB === undefined ? "0" : "1",
    },
    health: binaryForB === undefined ? "/healthz" : "/readyz",
    heldAhead,
    id: "dispatch-a",
    key: "dispatchA",
    name: "Dispatch A",
  } as const;
  const dispatchB = {
    ...dispatchServer,
    env: { ...inputs("b", webDistB, binaryForB, bTestEnv), DISPATCH_E2E_MIGRATE_STEP: "0" },
    heldAhead,
    id: "dispatch-b",
    key: "dispatchB",
    name: "Dispatch B",
  } as const;
  return [
    {
      argv: ["bun", script("round-robin-proxy.ts")],
      bootMs: listenerBootMs,
      deployed: false,
      env: rumInputs,
      id: "round-robin-proxy",
      key: "dispatch",
      name: "the round-robin proxy",
      report: /^round-robin proxy on http:\/\/127\.0\.0\.1:(\d+) for /,
    },
    ...(binaryForB === undefined ? [dispatchA, dispatchB] : [dispatchB, dispatchA]),
  ];
}

function dispatchListeners(): HarnessListener[] {
  return dispatchListenersFor({
    bEnv: process.env.DISPATCH_E2E_B_ENV,
    binaryB,
    processCount: harnessProcessCount,
    signIn: harnessSignIn,
    webDistB: process.env.DISPATCH_E2E_WEB_DIST_B,
  });
}

function signInIssuerListeners(): HarnessListener[] {
  if (harnessSignIn !== "oidc") return [];
  return [
    {
      argv: ["bash", script("run-signin-issuer.sh")],
      bootMs: serverBootMs,
      deployed: false,
      env: {
        DISPATCH_E2E_SIGNIN_AS: oidcSignIn.person,
        DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
        DISPATCH_E2E_SIGNIN_CLIENT_SECRET: clientSecret,
        DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
      },
      id: "signin-issuer",
      key: "signinIssuer",
      name: "the dev OIDC issuer",
      report: /issuer listening url=http:\/\/127\.0\.0\.1:(\d+)$/,
    },
  ];
}

function githubListenerListeners(): HarnessListener[] {
  if (!githubEventsRun) return [];
  return [
    {
      argv: ["bun", script("pg-notify-relay.ts")],
      bootMs: listenerBootMs,
      deployed: false,
      id: "pg-notify-relay",
      key: "pgRelay",
      name: "the Postgres notification relay",
      report: /^pg notify relay on 127\.0\.0\.1:(\d+)$/,
    },
    {
      argv: ["bash", script("run-github-listener.sh")],
      bootMs: listenerBootMs,
      deployed: false,
      health: "/healthz",
      id: "github-listener",
      key: "githubListener",
      name: "the real GitHub webhook listener",
      report: /"msg":"envoy-listener listening".*?"addr":"127\.0\.0\.1:(\d+)"/,
    },
  ];
}

function realBrokerListeners(): HarnessListener[] {
  if (!usesRealBroker) return [];
  return [
    {
      argv: ["bash", script("run-broker.sh"), "issuer"],
      bootMs: serverBootMs,
      deployed: false,
      id: "dev-oidc-issuer",
      key: "devIssuer",
      name: "the real broker's dev OIDC issuer",
      report: /issuer listening url=http:\/\/127\.0\.0\.1:(\d+)$/,
    },
    {
      argv: ["bash", script("run-broker.sh"), "broker"],
      bootMs: serverBootMs,
      deployed: false,
      id: "real-broker",
      key: "realBroker",
      name: "the real secrets broker",
      report: /"message":"broker listening","addr":"127\.0\.0\.1:(\d+)"/,
    },
  ];
}

export const harnessListeners: readonly HarnessListener[] = [
  {
    argv: ["bun", script("fake-envoy.ts")],
    bootMs: listenerBootMs,
    deployed: true,
    id: "fake-envoy",
    key: "fakeEnvoy",
    name: "the fake Envoy",
    report: /^fake envoy listener on 127\.0\.0\.1:(\d+)$/,
  },
  {
    argv: ["bun", script("fake-github.ts")],
    bootMs: listenerBootMs,
    deployed: false,
    id: "fake-github",
    key: "fakeGithub",
    name: "the fake GitHub",
    report: /^fake github listener on 127\.0\.0\.1:(\d+)$/,
  },
  {
    argv: ["bun", script("fake-model.ts")],
    bootMs: listenerBootMs,
    deployed: false,
    id: "fake-model",
    key: "fakeModel",
    name: "the stand-in model",
    report: /^fake model listener on 127\.0\.0\.1:(\d+)$/,
  },
  ...(usesFakeBroker
    ? [
        {
          argv: ["bun", script("fake-broker.ts")],
          bootMs: listenerBootMs,
          deployed: false,
          id: "fake-broker",
          key: "fakeBroker" as const,
          name: "the fake secrets broker",
          report: /^fake broker listener on 127\.0\.0\.1:(\d+)$/,
        },
      ]
    : []),
  ...(usesFakeEmbedder
    ? [
        {
          argv: ["bun", script("fake-embedder.ts")],
          bootMs: listenerBootMs,
          deployed: false,
          id: "fake-embedder",
          key: "fakeEmbedder" as const,
          name: "the fake embedder",
          report: /^fake embedder listener on 127\.0\.0\.1:(\d+)$/,
        },
      ]
    : []),
  ...signInIssuerListeners(),
  ...githubListenerListeners(),
  ...dispatchListeners(),
  ...realBrokerListeners(),
  {
    argv: ["bun", script("plain-http-proxy.ts")],
    bootMs: listenerBootMs,
    deployed: true,
    id: "plain-http-proxy",
    key: "plainHttp",
    name: "the plain-HTTP proxy",
    report: /^plain-HTTP proxy on http:\/\/dispatch-e2e\.test:(\d+) for /,
  },
];

export function targetedListeners(): readonly HarnessListener[] {
  return process.env.PLAYWRIGHT_BASE_URL
    ? harnessListeners.filter((listener) => listener.deployed)
    : harnessListeners;
}
