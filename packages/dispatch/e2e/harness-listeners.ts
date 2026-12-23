import { randomBytes } from "node:crypto";
import { fileURLToPath } from "node:url";

import { logFields } from "../scripts/dispatch-log-line";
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
  readonly report: (line: string) => number | undefined;
  readonly health?: string;
  readonly bootMs: number;
  readonly deployed: boolean;
}

const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));

const serverBootMs = 600_000;
const listenerBootMs = 30_000;

/** The report of a listener that prints, once it serves, a line `pattern` matches, whose one
 *  group is the port. */
export function printedPort(pattern: RegExp): (line: string) => number | undefined {
  return (line) => {
    const port = pattern.exec(line)?.[1];
    return port === undefined ? undefined : Number(port);
  };
}

/** The port the fields of a Dispatch server's listening line name, the line it writes once it
 *  serves: its message is `dispatch: listening` and its `addr` the address it serves on (a held
 *  socket's, or the one it bound). Undefined for the fields of any other line. */
export function listeningPort(
  fields: Readonly<Record<string, unknown>> | undefined
): number | undefined {
  if (fields?.message !== "dispatch: listening" || typeof fields.addr !== "string")
    return undefined;
  const port = /^127\.0\.0\.1:(\d+)$/.exec(fields.addr)?.[1];
  return port === undefined ? undefined : Number(port);
}

/** The port of a Dispatch server's listening line in either form, read by its fields
 *  (`logFields`): the slog text line this tree's server writes, or one JSON object of
 *  packages/envoy/internal/logging's NewCloudHandler, as a build that installs it writes it, which
 *  a two-process run's B runs where DISPATCH_E2E_BINARY_B names one. */
export function dispatchListening(line: string): number | undefined {
  return listeningPort(logFields(line));
}

const dispatchServer = {
  argv: ["bash", script("run-server.sh")],
  bootMs: serverBootMs,
  deployed: false,
  health: "/healthz",
  report: dispatchListening,
} as const;

const clientSecret = randomBytes(32).toString("base64url");

export const harnessSigningKey = randomBytes(32).toString("base64url");

function dispatchListeners(): HarnessListener[] {
  if (harnessProcessCount === 1) {
    return [{ ...dispatchServer, id: "dispatch", key: "dispatch", name: "the Dispatch server" }];
  }
  const sharedKey = harnessSigningKey;
  const webDistB = process.env.DISPATCH_E2E_WEB_DIST_B;
  const rumInputs = { DISPATCH_E2E_RUM_FIXTURE: harnessSignIn === "dev" && !binaryB ? "1" : "0" };
  const heldAhead = {
    keeperEnv: "DISPATCH_E2E_LISTEN_FROM",
    portEnv: "DISPATCH_E2E_SERVER_PORT",
  } as const;
  const signInInputs: Record<string, string> =
    harnessSignIn === "oidc"
      ? {
          DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
          DISPATCH_E2E_SIGNIN_CLIENT_SECRET: clientSecret,
          DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
          DISPATCH_E2E_SIGNING_KEY: sharedKey,
        }
      : { DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: sharedKey };
  const inputs = (name: string, webDist: string | undefined, binary: string | undefined) => ({
    ...signInInputs,
    ...rumInputs,
    DISPATCH_E2E_PROCESS_NAME: name,
    ...(webDist ? { DISPATCH_E2E_SERVER_WEB_DIST: webDist } : {}),
    ...(binary ? { DISPATCH_E2E_SERVER_BIN: binary } : {}),
  });
  const dispatchA = {
    ...dispatchServer,
    env: {
      ...inputs("a", undefined, undefined),
      DISPATCH_E2E_MIGRATE_STEP: binaryB === undefined ? "0" : "1",
    },
    health: binaryB === undefined ? "/healthz" : "/readyz",
    heldAhead,
    id: "dispatch-a",
    key: "dispatchA",
    name: "Dispatch A",
  } as const;
  const dispatchB = {
    ...dispatchServer,
    env: { ...inputs("b", webDistB, binaryB), DISPATCH_E2E_MIGRATE_STEP: "0" },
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
      report: printedPort(/^round-robin proxy on http:\/\/127\.0\.0\.1:(\d+) for /),
    },
    ...(binaryB === undefined ? [dispatchA, dispatchB] : [dispatchB, dispatchA]),
  ];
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
      report: printedPort(/issuer listening url=http:\/\/127\.0\.0\.1:(\d+)$/),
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
      report: printedPort(/^pg notify relay on 127\.0\.0\.1:(\d+)$/),
    },
    {
      argv: ["bash", script("run-github-listener.sh")],
      bootMs: listenerBootMs,
      deployed: false,
      health: "/healthz",
      id: "github-listener",
      key: "githubListener",
      name: "the real GitHub webhook listener",
      report: printedPort(/"msg":"envoy-listener listening".*?"addr":"127\.0\.0\.1:(\d+)"/),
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
      report: printedPort(/issuer listening url=http:\/\/127\.0\.0\.1:(\d+)$/),
    },
    {
      argv: ["bash", script("run-broker.sh"), "broker"],
      bootMs: serverBootMs,
      deployed: false,
      id: "real-broker",
      key: "realBroker",
      name: "the real secrets broker",
      report: printedPort(/"message":"broker listening","addr":"127\.0\.0\.1:(\d+)"/),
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
    report: printedPort(/^fake envoy listener on 127\.0\.0\.1:(\d+)$/),
  },
  {
    argv: ["bun", script("fake-github.ts")],
    bootMs: listenerBootMs,
    deployed: false,
    id: "fake-github",
    key: "fakeGithub",
    name: "the fake GitHub",
    report: printedPort(/^fake github listener on 127\.0\.0\.1:(\d+)$/),
  },
  {
    argv: ["bun", script("fake-model.ts")],
    bootMs: listenerBootMs,
    deployed: false,
    id: "fake-model",
    key: "fakeModel",
    name: "the stand-in model",
    report: printedPort(/^fake model listener on 127\.0\.0\.1:(\d+)$/),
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
          report: printedPort(/^fake broker listener on 127\.0\.0\.1:(\d+)$/),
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
          report: printedPort(/^fake embedder listener on 127\.0\.0\.1:(\d+)$/),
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
    report: printedPort(/^plain-HTTP proxy on http:\/\/dispatch-e2e\.test:(\d+) for /),
  },
];

export function targetedListeners(): readonly HarnessListener[] {
  return process.env.PLAYWRIGHT_BASE_URL
    ? harnessListeners.filter((listener) => listener.deployed)
    : harnessListeners;
}
