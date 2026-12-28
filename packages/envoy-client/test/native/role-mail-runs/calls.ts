import {
  decodeRoleCatchupAnswer,
  decodeRoleCatchupRequest,
  decodeRoleClaimAnswer,
  decodeRoleClaimRequest,
  decodeRoleEndAnswer,
  decodeRoleLeaseRead,
  decodeRoleLeaseReadRequest,
  decodeRoleReceiptRequest,
  decodeRoleRefuseRequest,
  decodeRoleReleaseRequest,
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
  type RoleClaimMode,
  type RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import type { Letter, Runs } from "./data";

export type Verb = RoleRequest["verb"];

/** One request of the library, read once. `key` is the same for each try of one call. */
export interface Call {
  readonly verb: Verb;
  readonly l: Letter;
  readonly key: string;
  readonly body: string;
  readonly epoch: bigint;
  readonly copy: string;
  readonly seq: bigint;
  readonly after: bigint;
  readonly reason?: string;
  readonly claims?: RoleClaimMode;
  readonly releases?: RoleReleaseMode;
  readonly ifEpoch?: bigint;
  readonly process?: string;
  readonly previous?: string;
}

export function keyOf(verb: Verb, l: Letter, copy = ""): string {
  return `${verb} ${l} ${copy}`;
}

/** Throws where the request cannot be read or names no role of the file. */
export function readCall(names: Runs["world"]["roles"], verb: Verb, body: string): Call {
  const of = (
    name: { readonly role: string; readonly project: string } | undefined,
    rest: Partial<Call> = {}
  ): Call => {
    const l = (["a", "b"] as const).find(
      (x) => names[x].role === name?.role && names[x].project === name.project
    );
    if (l === undefined) throw new Error("no such role");
    const { copy = "" } = rest;
    return {
      verb,
      l,
      key: keyOf(verb, l, copy),
      body,
      epoch: 0n,
      copy,
      seq: 0n,
      after: 0n,
      ...rest,
    };
  };
  switch (verb) {
    case "claim": {
      const request = decodeRoleClaimRequest(body);
      return of(request, {
        claims: request.mode,
        ifEpoch: request.if_epoch,
        process: request.client_instance_id,
        previous: request.previous_session_id,
      });
    }
    case "read":
      return of(decodeRoleLeaseReadRequest(body));
    case "catchup": {
      const request = decodeRoleCatchupRequest(body);
      return of(request, { epoch: request.holder_epoch, after: request.after });
    }
    case "release": {
      const request = decodeRoleReleaseRequest(body);
      return of(request, { epoch: request.holder_epoch, releases: request.mode });
    }
    case "receipt": {
      const request = decodeRoleReceiptRequest(body);
      return of(request, { epoch: request.holder_epoch, copy: request.copy, seq: request.seq });
    }
    case "refuse": {
      const request = decodeRoleRefuseRequest(body);
      return of(request, {
        epoch: request.holder_epoch,
        copy: request.copy,
        seq: request.seq,
        reason: request.reason.kind,
      });
    }
  }
}

export function decodeAnswer(verb: Verb, raw: string): RoleAnswer | undefined {
  try {
    if (verb === "claim") return decodeRoleClaimAnswer(raw);
    if (verb === "read") return decodeRoleLeaseRead(raw);
    return verb === "catchup" ? decodeRoleCatchupAnswer(raw) : decodeRoleEndAnswer(raw);
  } catch {
    return undefined;
  }
}

/** The answer to `call`, or undefined where it says nothing that can be read. */
export function readAnswer({ verb, after }: Call, raw: string): RoleAnswer | undefined {
  const answer = decodeAnswer(verb, raw);
  const isStuck = answer?.result === "page" && answer.more && answer.next <= after;
  return isStuck ? undefined : answer;
}

export function asksWho(verb: Verb): boolean {
  return verb === "claim" || verb === "read" || verb === "release";
}

export function unavailable(verb: Verb, retry: number): string {
  const answer = { result: "unavailable", retry_after_ms: retry } as const;
  if (verb === "claim") return encodeRoleClaimAnswer(answer);
  if (verb === "read") return encodeRoleLeaseRead(answer);
  return verb === "catchup" ? encodeRoleCatchupAnswer(answer) : encodeRoleEndAnswer(answer);
}

export function unreadable({ after }: Call): string {
  if (after === 0n) return '{"protocol":1,"result":"a_later_word"}';
  return encodeRoleCatchupAnswer({
    result: "page",
    next: after,
    more: true,
    gap_at: null,
    copies: [],
  });
}
