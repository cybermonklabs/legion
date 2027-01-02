import { parseRoleClaimKey, roleClaimKey } from "@legion/contracts";
import {
  decodeRoleLeaseReadRequest,
  decodeRoleSendRequest,
  encodeRoleHoldersAnswer,
  encodeRoleLeaseRead,
  encodeRoleSendAnswer,
  type RoleHeldBy,
  type RoleSendRequest,
} from "@legion/contracts/envoy-native";

export interface RoleHolding {
  readonly session: string;
  readonly epoch: bigint;
  readonly state: "live" | "unresponsive";
}

export interface RoleSend {
  readonly role: string;
  readonly message: string;
  readonly payload: string;
  readonly source: string;
  readonly source_event_id: string;
  readonly connected_only: boolean;
  readonly holder?: string;
}

export interface RoleFacts {
  readonly claimed: () => readonly string[];
  readonly holder: (role: string) => RoleHolding | undefined;
  readonly take: (send: RoleSend, publicationID: string) => string;
}

interface SentEnvelope {
  readonly payload?: string;
  readonly payload_summary: string;
  readonly source: string;
  readonly source_event_id: string;
}

function answered(text: string): Response {
  return new Response(text, { headers: { "Content-Type": "application/json" } });
}

function readLease(body: string, facts: RoleFacts): string {
  const asked = decodeRoleLeaseReadRequest(body);
  if (asked === undefined) throw new TypeError(`not a role lease read request: ${body}`);
  const held = facts.holder(roleClaimKey(asked.project, asked.role));
  if (held === undefined) return encodeRoleLeaseRead({ result: "no_lease" });
  return encodeRoleLeaseRead({
    holder: {
      client_instance_id: `the-process-of-${held.session}`,
      handed_back: false,
      holder_state: held.state,
      last_seen: Date.now(),
      session: held.session,
    },
    holder_epoch: held.epoch,
    result: "lease",
  });
}

function everyHolder(facts: RoleFacts): string {
  const service = { number: 1, side: "service" } as const;
  const holders = facts.claimed().flatMap((key): RoleHeldBy[] => {
    const held = facts.holder(key);
    if (held === undefined) return [];
    return [
      {
        ...parseRoleClaimKey(key),
        client_instance_id: `the-process-of-${held.session}`,
        holder_epoch: held.epoch,
        session: held.session,
      },
    ];
  });
  holders.sort(
    (a, b) =>
      Buffer.compare(Buffer.from(a.project), Buffer.from(b.project)) ||
      Buffer.compare(Buffer.from(a.role), Buffer.from(b.role))
  );
  return encodeRoleHoldersAnswer({
    groups: { rest: service, small: service },
    holders,
    listener_serves_all: false,
    next: null,
    result: "page",
  });
}

function send(request: RoleSendRequest, facts: RoleFacts): string {
  const { publication_id } = request;
  const role = roleClaimKey(request.project, request.role);
  const held = facts.holder(role);
  const live = held?.state === "live" ? held : undefined;
  const connected_only = request.delivery_mode === "connected_only";
  if (live === undefined && connected_only) {
    return encodeRoleSendAnswer({ outcome: "refused", publication_id, reason: "session_stopped" });
  }
  const envelope = JSON.parse(request.envelope) as SentEnvelope;
  const event_id = facts.take(
    {
      connected_only,
      message: envelope.payload_summary,
      payload: envelope.payload ?? "",
      role,
      source: envelope.source,
      source_event_id: envelope.source_event_id,
      ...(live === undefined ? {} : { holder: live.session }),
    },
    publication_id
  );
  if (live === undefined)
    return encodeRoleSendAnswer({ event_id, outcome: "stored", publication_id });
  return encodeRoleSendAnswer({
    event_id,
    holder: { holder_epoch: Number(live.epoch), session: live.session },
    outcome: "delivered",
    publication_id,
  });
}

export function answerForRoles(question: string, body: string, facts: RoleFacts): Response {
  switch (question) {
    case "role-read":
      return answered(readLease(body, facts));
    case "role-holders":
      return answered(everyHolder(facts));
    case "role-send":
      return answered(send(decodeRoleSendRequest(body), facts));
    default:
      return Response.json({ error: `no question ${question}` }, { status: 404 });
  }
}
