import { afterEach } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  type DeviceLoginBrokerOptions,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { HEADER_DPOP_HOLDER } from "@legion/cipher-client/wire";
import {
  cipherTokenResponse,
  unregisteredPodResponse,
} from "@legion/test-fixtures/cipher-exchange";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { forgetBrokerClients } from "../broker-credential";
import type { DispatchEnvironment } from "../dispatch-config";
import { readEnvoyConfig } from "../envoy-config";
import type { EnvoyEnvironment } from "../envoy-settings";

interface Stoppable {
  stop: (closeActive?: boolean) => void;
}

function standInScope(prefix: string) {
  afterEach(forgetBrokerClients);
  const servers: Stoppable[] = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop(true);
  });
  const tempDir = temporaryDirectories(prefix);
  return { servers, tempDir };
}

export interface Trade {
  readonly form: URLSearchParams;
  readonly proof: Record<string, unknown>;
  readonly holder: string;
  readonly token: string;
}

export interface Asked {
  readonly authorization: string;
  readonly proof: string;
}

export function brokerStandIns(prefix: string) {
  const { servers, tempDir } = standInScope(prefix);

  async function noFile(env: DispatchEnvironment) {
    return readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, { cwd: tempDir() });
  }

  function stubBroker(seconds: number): { url: string; trades: Trade[] } {
    const trades: Trade[] = [];
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const parts = (request.headers.get("DPoP") ?? "").split(".");
        const token = fixtureSecret("broker");
        trades.push({
          form: new URLSearchParams(await request.text()),
          proof: JSON.parse(Buffer.from(parts[1] ?? "", "base64url").toString("utf8")),
          holder: request.headers.get(HEADER_DPOP_HOLDER) ?? "",
          token,
        });
        return Response.json({
          access_token: token,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: seconds,
          credential_id: "cred-1",
        });
      },
    });
    servers.push(server);
    return { url: `http://127.0.0.1:${server.port}`, trades };
  }

  function stubDispatch(): { url: string; asked: Asked[] } {
    const asked: Asked[] = [];
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: (request) => {
        asked.push({
          authorization: request.headers.get("Authorization") ?? "",
          proof: request.headers.get("DPoP") ?? "",
        });
        return Response.json([]);
      },
    });
    servers.push(server);
    return { url: `http://127.0.0.1:${server.port}`, asked };
  }

  const projectedToken = fixtureSecret("proj");

  function projectedFile(): string {
    const file = path.join(tempDir(), "token");
    writeFileSync(file, `${projectedToken}\n`);
    return file;
  }

  function podEnvironment(brokerUrl: string, dispatchUrl: string): DispatchEnvironment {
    return {
      HOME: tempDir(),
      DISPATCH_URL: dispatchUrl,
      ENVOY_URL: dispatchUrl,
      AGENT_SECRETS_URL: brokerUrl,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projectedFile(),
    };
  }

  return { servers, tempDir, noFile, stubBroker, stubDispatch, podEnvironment, projectedToken };
}

export interface Minted {
  readonly value: string;
  readonly session: string;
  readonly jkt: string;
  readonly expiresAt: number;
}

export function natsBrokerStandIns(prefix: string) {
  const { servers, tempDir } = standInScope(prefix);

  function stubBroker(lifeSeconds: number) {
    const minted: Minted[] = [];
    const state = {
      down: false,
      held: false,
      unregistered: false,
      minted,
      revoked: new Set<string>(),
      trades: 0,
      seconds: lifeSeconds,
      badProofs: 0,
      pathProblem: "",
      listDiffers: "",
    };
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const form = new URLSearchParams(await request.text());
        if (new URL(request.url).pathname === "/v1/oauth/introspect") {
          const held = minted.find((one) => one.value === form.get("token"));
          const now = Date.now();
          if (held === undefined || held.expiresAt <= now || state.revoked.has(held.value))
            return Response.json({ active: false });
          return Response.json({
            active: true,
            session: held.session,
            person: "ada@example.com",
            client_id: "dispatch-token-exchange",
            project_scope: "person",
            jkt: held.jkt,
            exp: Math.floor(held.expiresAt / 1000),
            valid_for: Math.min(8, Math.floor((held.expiresAt - now) / 1000)),
          });
        }
        state.trades += 1;
        if (state.down) return new Response("the broker is away", { status: 503 });
        if (state.held) {
          return Response.json(
            {
              error: "membership_held",
              error_description:
                "ada@example.com's credentials are held by Dispatch; they work again when ada@example.com signs in to Dispatch, or when Dispatch can confirm ada@example.com with Google again",
            },
            { status: 400 }
          );
        }
        if (state.unregistered) return unregisteredPodResponse(form.get("session") ?? "");
        let header: { readonly jwk: JsonWebKey };
        try {
          header = JSON.parse(
            Buffer.from(
              (request.headers.get("DPoP") ?? "").split(".")[0] ?? "",
              "base64url"
            ).toString()
          ) as { readonly jwk: JsonWebKey };
        } catch {
          state.badProofs += 1;
          return Response.json(
            { error: "invalid_dpop_proof", error_description: "the request carries no DPoP proof" },
            { status: 400 }
          );
        }
        const value = fixtureSecret("access");
        minted.push({
          value,
          session: form.get("session") ?? "",
          jkt: await thumbprintOf(header.jwk),
          expiresAt: Date.now() + state.seconds * 1000,
        });
        return cipherTokenResponse(value, state.seconds, {
          ...(state.pathProblem === "" ? {} : { envoy_path_problem: state.pathProblem }),
          ...(state.listDiffers === "" ? {} : { envoy_list_differs: state.listDiffers }),
        });
      },
    });
    servers.push(server);
    return { url: `http://127.0.0.1:${server.port}`, state };
  }

  function projectedFile(): string {
    const file = path.join(tempDir(), "token");
    writeFileSync(file, `${fixtureSecret("proj")}\n`);
    return file;
  }

  function podEnvironment(brokerUrl: string): EnvoyEnvironment {
    return {
      HOME: tempDir(),
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
      AGENT_SECRETS_URL: brokerUrl,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projectedFile(),
    };
  }

  return { servers, tempDir, stubBroker, podEnvironment };
}

export function deviceLoginStandIns(prefix: string) {
  const { servers, tempDir } = standInScope(prefix);

  function broker(options: DeviceLoginBrokerOptions = {}) {
    const stub = stubDeviceLoginBroker(options);
    servers.push(stub);
    return stub;
  }

  function loginFile(brokerUrl: string, fields: Record<string, unknown> = {}) {
    return writeDeviceLoginFile(
      path.join(tempDir(), "legion", "device-login.json"),
      brokerUrl,
      fields
    );
  }

  function laptopEnvironment(
    brokerUrl: string,
    dispatchUrl: string,
    file: string
  ): DispatchEnvironment {
    return {
      HOME: tempDir(),
      DISPATCH_URL: dispatchUrl,
      ENVOY_URL: dispatchUrl,
      AGENT_SECRETS_URL: brokerUrl,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
    };
  }

  return { servers, tempDir, broker, loginFile, laptopEnvironment };
}
