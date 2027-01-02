import { readFileSync } from "node:fs";
import { roleClaimKey } from "@legion/contracts";
import {
  decodeRoleLeaseReadRequest,
  decodeRoleSendRequest,
  dispatchEndpointSubject,
  ENVOY_DISPATCH_ENDPOINTS,
  ENVOY_ROLE_HOLDERS_VERB,
  ENVOY_ROLE_SERVICE_PREFIX,
  encodeRoleHoldersAnswer,
  encodeRoleLeaseRead,
  encodeRoleSendAnswer,
} from "@legion/contracts/envoy-native";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import type { EnvoyStack } from "./envoy-stack";

const ANSWER_WITHIN_MS = 30_000;
const TRY_AGAIN_MS = 1_000;
const MACHINE_ID = "dispatch-of-the-stack";

const Holder = z.object({
  holder: z.string().min(1),
  holder_state: z.enum(["live", "unresponsive"]),
  holder_epoch: z.number().int().positive(),
  client_instance_id: z.string().min(1).optional(),
  last_seen: z.number().nullish(),
});

const Sent = z.object({
  topic: z.string(),
  source: z.string(),
  payload_summary: z.string(),
  payload: z.string().optional(),
  dedupe_key: z.string(),
  urgency: z.string().optional(),
  expects_reply: z.unknown(),
});

const Taken = z.object({
  event_id: z.string().min(1),
  holder: z.string().optional(),
  holder_epoch: z.number().int().positive().optional(),
});

/** What a Dispatch of this checkout asks Envoy on the stack's NATS. Each question about a session
 *  goes on to the stack's listener, where `hold` can keep it back. The stack's NATS takes no login,
 *  which a role service needs, so the questions and sends about a role go to the listener's own
 *  HTTP routes. */
export interface EnvoyForDispatch {
  /** The `ENVOY_MACHINE_ID` of a Dispatch that asks here. */
  readonly machineId: string;
  /** The body of each question about a session that the listener has answered. */
  readonly answered: readonly string[];
  stop(): Promise<void>;
}

export interface EnvoyForDispatchOptions {
  readonly envoy: EnvoyStack;
  /** The file of the token that the listener takes for Dispatch's, where it asks for one. */
  readonly tokenFile?: string;
  readonly hold?: (question: string) => Promise<void> | undefined;
}

export async function startEnvoyForDispatch({
  envoy,
  tokenFile,
  hold,
}: EnvoyForDispatchOptions): Promise<EnvoyForDispatch> {
  const connection = await connect({ servers: envoy.natsUrl, name: "envoy-for-dispatch" });
  const answered: string[] = [];

  const serve = (subject: string, answer: (body: string) => Promise<string>): void => {
    connection.subscribe(subject, {
      callback: (error, message) => {
        if (error !== null) return;
        answer(message.string()).then(
          (body) => message.respond(body),
          (failure: unknown) =>
            console.error(`${message.subject} got no answer: ${String(failure)}`)
        );
      },
    });
  };
  const listener = (route: string, init: RequestInit = {}): Promise<Response> =>
    fetch(`${envoy.envoyUrl}${route}`, {
      ...init,
      headers: {
        ...(tokenFile === undefined
          ? {}
          : { Authorization: `Bearer ${readFileSync(tokenFile, "utf8").trim()}` }),
        "Content-Type": "application/json",
      },
      signal: AbortSignal.timeout(ANSWER_WITHIN_MS),
    });

  for (const endpoint of ENVOY_DISPATCH_ENDPOINTS) {
    serve(dispatchEndpointSubject(endpoint, MACHINE_ID), async (question) => {
      await hold?.(question);
      const answer = await connection.request(
        dispatchEndpointSubject(endpoint, envoy.machineId),
        question,
        { timeout: ANSWER_WITHIN_MS }
      );
      answered.push(question);
      return answer.string();
    });
  }
  serve(`${ENVOY_ROLE_SERVICE_PREFIX}read.>`, async (body) => {
    const asked = decodeRoleLeaseReadRequest(body);
    if (asked === undefined) throw new TypeError(`not a role lease read request: ${body}`);
    const role = roleClaimKey(asked.project, asked.role);
    const response = await listener(`/v1/roles/${encodeURIComponent(role)}`);
    if (response.status === 404) return encodeRoleLeaseRead({ result: "no_lease" });
    if (!response.ok) {
      return encodeRoleLeaseRead({ result: "unavailable", retry_after_ms: TRY_AGAIN_MS });
    }
    const held = Holder.parse(await response.json());
    return encodeRoleLeaseRead({
      result: "lease",
      holder: {
        session: held.holder,
        client_instance_id: held.client_instance_id ?? `the-process-of-${held.holder}`,
        holder_state: held.holder_state,
        last_seen: held.last_seen ?? Date.now(),
        handed_back: false,
      },
      holder_epoch: BigInt(held.holder_epoch),
    });
  });
  serve(`${ENVOY_ROLE_SERVICE_PREFIX}${ENVOY_ROLE_HOLDERS_VERB}.>`, async () => {
    const group = { number: 1, side: "listener" } as const;
    return encodeRoleHoldersAnswer({
      result: "page",
      holders: [],
      groups: { small: group, rest: group },
      listener_serves_all: true,
      next: null,
    });
  });
  serve(`${ENVOY_ROLE_SERVICE_PREFIX}send.>`, async (body) => {
    const { publication_id, envelope, delivery_mode } = decodeRoleSendRequest(body);
    const sent = Sent.parse(JSON.parse(envelope));
    const connectedOnly = delivery_mode === "connected_only";
    const response = await listener("/v1/messages/publish", {
      method: "POST",
      body: JSON.stringify({
        topic: sent.topic,
        source: sent.source,
        message: sent.payload_summary,
        payload: sent.payload,
        dedupe_key: sent.dedupe_key,
        urgency: sent.urgency,
        expects_reply: sent.expects_reply,
        ...(connectedOnly ? { connected_only: true } : { keep: true }),
      }),
    });
    if (response.status === 404) {
      return encodeRoleSendAnswer({ publication_id, outcome: "refused", reason: "unclaimed" });
    }
    if (!response.ok) {
      console.error(
        `the listener refused a role send: ${response.status} ${await response.text()}`
      );
      return encodeRoleSendAnswer({
        publication_id,
        outcome: "unavailable",
        retry_after_ms: TRY_AGAIN_MS,
      });
    }
    const { event_id, holder, holder_epoch } = Taken.parse(await response.json());
    if (response.status === 202 || holder === undefined) {
      return encodeRoleSendAnswer({ publication_id, outcome: "stored", event_id });
    }
    return encodeRoleSendAnswer({
      publication_id,
      outcome: "delivered",
      event_id,
      holder: { session: holder, ...(holder_epoch === undefined ? {} : { holder_epoch }) },
    });
  });
  await connection.flush();
  return { machineId: MACHINE_ID, answered, stop: () => connection.drain() };
}
