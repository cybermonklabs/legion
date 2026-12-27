import type { BrokerOperation } from "@legion/cipher-client/token-client";
import { holdSecret } from "@legion/contracts/held-secrets";
import {
  type CommandMode,
  type EnvoyConfigEnvironment,
  fileValue,
  httpUrl,
  nonEmpty,
} from "./envoy-config";
import { readSecretFile, sendable } from "./secret-file";

export interface FileBearer {
  readonly token: string;
  readonly field: string;
  readonly path: string;
  readonly server: string;
  readonly checkout: boolean;
}

export type BearerSource =
  | { readonly kind: "variable"; readonly token: string }
  | ({ readonly kind: "file" } & FileBearer)
  | { readonly kind: "none" };

export type BearerSection = "DISPATCH" | "ENVOY";

export type AuthScheme = "Bearer" | "DPoP";

/**
 * `signal` bounds a caller's wait. `operation` also owns settlement of shared broker work it
 * releases last. Aborting requests cooperative shutdown; awaiting that settlement retains custody
 * of local setup and cryptographic work that cannot be interrupted.
 */
export interface RequestCredential {
  readonly scheme: AuthScheme;
  readonly allowAnonymousFallback?: false;
  headers(
    method: string,
    url: string,
    session?: string,
    signal?: AbortSignal,
    operation?: BrokerOperation
  ): Readonly<Record<string, string>> | Promise<Readonly<Record<string, string>>>;
  stale?(session?: string, presented?: Readonly<Record<string, string>>): void;
  identity?(presented: Readonly<Record<string, string>>): string | undefined;
  approveRoute?(
    signal?: AbortSignal,
    operation?: BrokerOperation
  ): Promise<ApproveRoute | undefined>;
  secret(): string;
}

export interface ApproveRoute {
  readonly placeholder: string;
  readonly proxyPassword: string;
  readonly proxyUrl: string;
  readonly caCertificate: string;
  readonly hosts: readonly string[];
}

export function credentialDeadline(deadline: AbortSignal, deadlineMs: number): AbortSignal {
  const reserveMs = Math.min(1_000, deadlineMs / 2);
  return AbortSignal.any([deadline, AbortSignal.timeout(Math.ceil(deadlineMs - reserveMs))]);
}

export function bearerCredential(token: string): RequestCredential {
  holdSecret(token);
  return {
    scheme: "Bearer",
    headers: () => ({ Authorization: `Bearer ${token}` }),
    secret: () => token,
  };
}

/** `credential`, with each of its headers made under `operation`. */
export function underOperation(
  credential: RequestCredential,
  operation: BrokerOperation
): RequestCredential {
  return {
    ...credential,
    headers: (method, url, session, signal) =>
      credential.headers(method, url, session, signal, operation),
  };
}

export async function bearerSource(
  env: EnvoyConfigEnvironment,
  section: BearerSection,
  written: () => FileBearer | undefined
): Promise<BearerSource> {
  const pointer = nonEmpty(env[`${section}_TOKEN_FILE`]);
  if (pointer !== undefined) {
    return { kind: "variable", token: await readSecretFile(`${section}_TOKEN_FILE`, pointer) };
  }
  const plain = nonEmpty(env[`${section}_TOKEN`]);
  if (plain !== undefined) {
    if (!sendable(plain)) {
      throw new Error(`${section}_TOKEN holds whitespace or a control character`);
    }
    return { kind: "variable", token: plain };
  }
  const bearer = written();
  return bearer === undefined ? { kind: "none" } : { kind: "file", ...bearer };
}

export async function fileBearer(
  bearer: FileBearer,
  url: string,
  section: BearerSection,
  env: EnvoyConfigEnvironment,
  commands: CommandMode | (() => CommandMode) = "run"
): Promise<string> {
  const named = httpUrl(url)?.origin;
  const paired = httpUrl(bearer.server)?.origin;
  if (named !== paired) {
    throw new Error(
      `${section}_URL names ${named}, but ${bearer.path}'s ${bearer.field} is for ${paired}; set ${section}_TOKEN or ${section}_TOKEN_FILE for it`
    );
  }
  if (bearer.checkout && bearer.token.startsWith("!")) {
    throw new Error(
      `${bearer.path}: ${bearer.field} is a command, which a checkout's envoy.json cannot run`
    );
  }
  if (bearer.token === "") {
    throw new Error(`${bearer.field} in ${bearer.path} must be a non-empty bearer token`);
  }
  return fileValue(bearer.token, bearer.field, bearer.path, env, commands);
}
