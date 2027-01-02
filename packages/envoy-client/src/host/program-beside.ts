import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import { LoggableError, messageFor } from "../errors";
import { machineID } from "../machine";
import type { SubscribeAnswer, UnsubscribeAnswer } from "./follow-answers";
import type { SessionRegistry } from "./session-registry";

export const PROGRAM_SOCKET_VAR = "ENVOY_AGENT_SOCKET";

const TRY_AGAIN_MS = 250;
const TRIES = 40;

const SubscribedSchema = /* @__PURE__ */ lazySchema("SubscribedSchema", () =>
  z.object({
    added: z.array(z.string()),
    already: z.array(z.string()),
    refused: z.array(z.object({ topic: z.string(), reason: z.string() })),
    warnings: z.array(z.string()),
    registration_error: z.string().exactOptional(),
  })
);
const UnsubscribedSchema = /* @__PURE__ */ lazySchema("UnsubscribedSchema", () =>
  z.object({
    removed: z.array(z.string()),
    kept: z.array(z.string()),
    registration_error: z.string().exactOptional(),
  })
);
const TakenRoleSchema = /* @__PURE__ */ lazySchema("TakenRoleSchema", () =>
  z.object({ released: z.string().optional(), warnings: z.array(z.string()) })
);
const ProgramSessionSchema = /* @__PURE__ */ lazySchema("ProgramSessionSchema", () =>
  z.object({
    session: z.string(),
    machine_id: z.string(),
    dir: z.string(),
    topics: z.array(z.object({ topic: z.string(), source: z.enum(["registry", "live", "both"]) })),
    registration_error: z.string().exactOptional(),
  })
);
const ReceivedSchema = /* @__PURE__ */ lazySchema("ReceivedSchema", () =>
  z.object({ messages: z.array(z.record(z.string(), z.unknown())) })
);
const FaultSchema = /* @__PURE__ */ lazySchema("FaultSchema", () =>
  z.object({ error: z.string() })
);

type Received = z.infer<typeof ReceivedSchema>["messages"];

export interface ProgramBeside {
  readonly subscribe: (topics: readonly string[], signal?: AbortSignal) => Promise<SubscribeAnswer>;
  readonly unsubscribe: (
    topics: readonly string[] | undefined,
    signal?: AbortSignal
  ) => Promise<UnsubscribeAnswer>;
  readonly takeRole: (
    role: string,
    signal?: AbortSignal
  ) => Promise<z.infer<typeof TakenRoleSchema>>;
  readonly session: (signal?: AbortSignal) => Promise<z.infer<typeof ProgramSessionSchema>>;
  readonly inbox: (signal?: AbortSignal) => Promise<Received>;
}

export function programBesideAt(socket: string, mostTries = TRIES): ProgramBeside {
  const send = async (
    path: string,
    body: object | undefined,
    signal: AbortSignal | undefined
  ): Promise<{ readonly ok: boolean; readonly said: unknown }> => {
    if (socket === "") {
      throw new LoggableError(
        `Envoy's program beside the agent cannot be asked: ${PROGRAM_SOCKET_VAR} is not set`
      );
    }
    for (let tries = 1; ; tries += 1) {
      try {
        const response = await fetch(`http://envoy${path}`, {
          unix: socket,
          ...(signal === undefined ? {} : { signal }),
          ...(body === undefined ? {} : { method: "POST", body: JSON.stringify(body) }),
        });
        return { ok: response.ok, said: await response.json() };
      } catch (error) {
        signal?.throwIfAborted();
        if (tries >= mostTries) {
          throw new LoggableError(`Envoy's program does not answer: ${messageFor(error)}`);
        }
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, TRY_AGAIN_MS);
      await promise;
    }
  };
  const ask = async <T>(
    answer: { readonly parse: (said: unknown) => T },
    path: string,
    signal: AbortSignal | undefined,
    body?: object
  ): Promise<T> => {
    const { ok, said } = await send(path, body, signal);
    if (!ok) throw new LoggableError(FaultSchema.parse(said).error);
    return answer.parse(said);
  };
  return {
    subscribe: (topics, signal) => ask(SubscribedSchema, "/subscribe", signal, { topics }),
    unsubscribe: async (topics, signal) =>
      topics?.length === 0
        ? { removed: [], kept: [] }
        : await ask(UnsubscribedSchema, "/unsubscribe", signal, { topics }),
    takeRole: (role, signal) => ask(TakenRoleSchema, "/role", signal, { role }),
    session: (signal) => ask(ProgramSessionSchema, "/session", signal),
    inbox: async (signal) => (await ask(ReceivedSchema, "/inbox", signal)).messages,
  };
}

export function registryBeside(program: ProgramBeside, session: () => string): SessionRegistry {
  return {
    setRole: async () => ({ claimed: true, warnings: [] }),
    getRole: async (role) => ({
      role,
      holder: session(),
      last_seen: Date.now(),
      state: "live",
    }),
    unsubscribe: async ({ topics }) => {
      await program.unsubscribe(topics.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX)));
    },
    getInterest: async (sessionID) => ({
      session_id: sessionID,
      machine_id: machineID(),
      dir: "",
      topics: [],
    }),
    unregisterSession: async () => undefined,
  };
}
