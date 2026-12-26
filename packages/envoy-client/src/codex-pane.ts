import { readFile } from "node:fs/promises";
import { isAbsolute } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { z } from "zod";
import { type BrokerSessionName, sessionName } from "./broker-credential";
import { hasErrnoCode } from "./errors";

export interface CodexPaneEnvironment {
  readonly LEGION_CODEX_PANE_RECEIPT?: string | undefined;
  readonly LEGION_GENERATION?: string | undefined;
}

const receipt = z.object({
  session: z.string().uuid(),
  generation: z.number().int().positive(),
  registrar: z.string().trim().min(1),
});

type PaneBroker =
  | { readonly error: string }
  | { readonly required: boolean; readonly env: Readonly<Record<string, string | undefined>> };

export async function codexPaneBroker(
  env: CodexPaneEnvironment,
  naming?: BrokerSessionName,
  wait?: AbortSignal
): Promise<PaneBroker> {
  const path = env.LEGION_CODEX_PANE_RECEIPT;
  if (path === undefined) return { required: false, env: {} };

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
    required: true,
    env: {
      AGENT_SECRETS_MACHINE_IDENTITY: "pane",
      AGENT_SECRETS_PANE_REGISTRAR: binding.registrar,
      CIPHER_TOKEN_FILE: undefined,
      DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
      DISPATCH_BROKER_TOKEN_FILE: undefined,
      DISPATCH_TOKEN_BROKER: "1",
      PERSON_SIGNIN_TRADE: "off",
    },
  };
}
