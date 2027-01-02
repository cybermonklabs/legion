import { constants } from "node:fs";
import { open, readFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { IDENTITY_KUBERNETES, IDENTITY_OIDC } from "@legion/cipher-client/environment";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import type { RequestCredential } from "./bearer";
import { type BrokerSessionName, sessionName } from "./broker-credential";
import { hasErrnoCode } from "./errors";

export interface CodexRoleEnvironment {
  readonly AGENT_SECRETS_KEY_DIR?: string | undefined;
  readonly AGENT_SECRETS_MACHINE_IDENTITY?: string | undefined;
  readonly AGENT_SECRETS_MACHINE_TOKEN_FILE?: string | undefined;
  readonly AGENT_SECRETS_URL?: string | undefined;
  readonly CODEX_HOME?: string | undefined;
  readonly DISPATCH_TOKEN_BROKER?: string | undefined;
  readonly LEGION_CODEX_PANE_RECEIPT?: string | undefined;
  readonly LEGION_CODEX_THREAD_FILE?: string | undefined;
  readonly LEGION_GENERATION?: string | undefined;
}

const receipt = /* @__PURE__ */ lazySchema("receipt", () =>
  z.object({
    session: z.string().uuid(),
    generation: z.number().int().positive(),
    registrar: z.string().trim().min(1),
  })
);

type CodexBroker =
  | { readonly error: string }
  | { readonly thread?: string; readonly env: Readonly<Record<string, string | undefined>> };

const brokerOnly = {
  CIPHER_TOKEN_FILE: undefined,
  DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
  DISPATCH_BROKER_TOKEN_FILE: undefined,
  DISPATCH_TOKEN_BROKER: "1",
  PERSON_SIGNIN_TRADE: "off",
} as const;

export async function codexRoleBroker(
  env: CodexRoleEnvironment,
  naming?: BrokerSessionName,
  wait?: AbortSignal
): Promise<CodexBroker> {
  const pane = env.LEGION_CODEX_PANE_RECEIPT;
  if (pane !== undefined) return codexPaneBroker(pane, env, naming, wait);
  const marker = env.LEGION_CODEX_THREAD_FILE;
  if (marker === undefined) return { env: {} };
  return codexPodBroker(marker, env, naming, wait);
}

async function codexPaneBroker(
  path: string,
  env: CodexRoleEnvironment,
  naming: BrokerSessionName | undefined,
  wait: AbortSignal | undefined
): Promise<CodexBroker> {
  const session = sessionName(naming);
  const generation = Number(env.LEGION_GENERATION);
  if (!isAbsolute(path) || session === "" || !Number.isSafeInteger(generation) || generation < 1) {
    return {
      error: "the Codex pane requires its own thread, generation and absolute broker receipt path",
    };
  }
  let binding: z.infer<typeof receipt>;
  for (;;) {
    try {
      binding = receipt.parse(JSON.parse(await readFile(path, "utf8")));
      if (wait === undefined || binding.generation >= generation) break;
    } catch (error) {
      if (wait === undefined || !hasErrnoCode(error, "ENOENT"))
        return { error: "the Codex pane's broker receipt is not ready" };
    }
    await delay(100, undefined, { signal: wait });
  }
  if (binding.session !== session || binding.generation !== generation) {
    return { error: "the broker receipt belongs to a different Codex thread or launch generation" };
  }
  return {
    thread: binding.session,
    env: {
      ...brokerOnly,
      AGENT_SECRETS_MACHINE_IDENTITY: "pane",
      AGENT_SECRETS_PANE_REGISTRAR: binding.registrar,
    },
  };
}

const nativeThread = /* @__PURE__ */ lazySchema("nativeThread", () => z.string().uuid());
const nativeMarker = /* @__PURE__ */ lazySchema("nativeMarker", () =>
  z.object({
    threadId: nativeThread,
    transcriptPath: z.string().refine(isAbsolute),
  })
);
const nativeReceipt = /* @__PURE__ */ lazySchema("nativeReceipt", () =>
  z.object({ threadId: nativeThread, claimToken: z.string().trim().min(1) })
);

export const CODEX_ROLE_IDENTITY_REFUSAL = `the Codex role requires a ${IDENTITY_KUBERNETES} or ${IDENTITY_OIDC} machine identity with its token file and key directory, and Dispatch broker settings`;

async function codexPodBroker(
  marker: string,
  env: CodexRoleEnvironment,
  naming: BrokerSessionName | undefined,
  wait: AbortSignal | undefined
): Promise<CodexBroker> {
  const thread = sessionName(naming);
  const home = env.CODEX_HOME ?? "";
  const generation = Number(env.LEGION_GENERATION);
  if (
    !nativeThread.safeParse(thread).success ||
    !Number.isSafeInteger(generation) ||
    generation < 1 ||
    !isAbsolute(home) ||
    marker !== join(home, `thread-${generation}.json`)
  ) {
    return {
      error: "the Codex role requires its native thread UUID and the bridge marker for this launch",
    };
  }
  const identity = env.AGENT_SECRETS_MACHINE_IDENTITY;
  if (
    env.DISPATCH_TOKEN_BROKER !== "1" ||
    (identity !== IDENTITY_KUBERNETES && identity !== IDENTITY_OIDC) ||
    (env.AGENT_SECRETS_URL ?? "").trim() === "" ||
    !isAbsolute(env.AGENT_SECRETS_MACHINE_TOKEN_FILE ?? "") ||
    !isAbsolute(env.AGENT_SECRETS_KEY_DIR ?? "")
  ) {
    return { error: CODEX_ROLE_IDENTITY_REFUSAL };
  }
  try {
    const started = nativeMarker.parse(await readPrivateBinding(marker, wait));
    if (started.threadId !== thread) {
      return { error: "the bridge marker names a different Codex thread" };
    }
    const bound = nativeReceipt.parse(await readPrivateBinding(`${marker}.role`, wait));
    if (bound.threadId !== thread) {
      return { error: "the role receipt names a different Codex thread" };
    }
  } catch {
    wait?.throwIfAborted();
    return { error: "the Codex bridge marker or role receipt is missing or invalid" };
  }
  return { thread, env: brokerOnly };
}

async function readPrivateBinding(path: string, wait: AbortSignal | undefined): Promise<unknown> {
  for (;;) {
    wait?.throwIfAborted();
    try {
      const file = await open(
        path,
        constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK
      );
      try {
        const info = await file.stat();
        if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.uid !== process.getuid?.()) {
          throw new Error("the Codex binding must be a private file owned by the worker");
        }
        return JSON.parse(await file.readFile("utf8"));
      } finally {
        await file.close();
      }
    } catch (error) {
      if (wait === undefined || !hasErrnoCode(error, "ENOENT")) throw error;
    }
    await delay(100, undefined, { signal: wait });
  }
}

export function bindCodexCredential(
  credential: RequestCredential,
  thread: string
): RequestCredential {
  return {
    ...credential,
    allowAnonymousFallback: false,
    async headers(method, url, acting, signal) {
      const named = acting?.trim();
      if (named !== undefined && named !== "" && named !== thread) {
        throw new Error("the broker credential cannot act for a different Codex thread");
      }
      return credential.headers(method, url, thread, signal);
    },
    stale: (_acting, headers) => credential.stale?.(thread, headers) ?? false,
  };
}
