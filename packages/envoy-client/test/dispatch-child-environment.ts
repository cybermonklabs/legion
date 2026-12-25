import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";

export type DispatchIdentity = "header" | "cookie-dev-signin";

interface DispatchServerSettings {
  readonly path: string;
  readonly home: string;
  readonly databaseUrl: string;
  readonly token: string;
  readonly port: number;
  readonly webDist: string;
  readonly identity?: DispatchIdentity | undefined;
  /** The NATS the server publishes its events to (`NATS_URLS`); unset, NATS is off. */
  readonly nats?: string | undefined;
}

export function dispatchServerEnvironment(
  settings: DispatchServerSettings
): Record<string, string> {
  return {
    ...bunCacheOff,
    PATH: settings.path,
    HOME: settings.home,
    DATABASE_URL: settings.databaseUrl,
    DISPATCH_AGENT_TOKEN: settings.token,
    ...(settings.identity === "cookie-dev-signin"
      ? {
          DISPATCH_IDENTITY: "cookie",
          DISPATCH_DEV_SIGNIN: "1",
          DISPATCH_INSECURE_COOKIE: "1",
        }
      : {
          DISPATCH_IDENTITY: "header:X-Dispatch-User",
          DISPATCH_IDENTITY_HEADER_TRUSTED: "1",
        }),
    ...(settings.nats === undefined
      ? { DISPATCH_NATS_DISABLED: "1" }
      : { NATS_URLS: settings.nats }),
    DISPATCH_LISTEN_HOST: "127.0.0.1",
    DISPATCH_PORT: String(settings.port),
    DISPATCH_SERVER_URL: `http://127.0.0.1:${settings.port}`,
    DISPATCH_WEB_DIST: settings.webDist,
  };
}

interface DispatchCliSettings {
  readonly path: string | undefined;
  readonly state: string;
  readonly session: string;
  readonly url: string;
  readonly token: string;
}

export function dispatchCliEnvironment(
  settings: DispatchCliSettings
): Record<string, string | undefined> {
  return {
    ...bunCacheOff,
    PATH: settings.path,
    HOME: settings.state,
    DISPATCH_STATE_DIR: settings.state,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: settings.session,
    DISPATCH_URL: settings.url,
    DISPATCH_TOKEN: settings.token,
  };
}
