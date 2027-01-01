import {
  type CanonicalScope,
  decodeRoleRequestAuthority,
  ROLE_AUTHORITY_HEADER,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { Connection, Frame } from "./types";

const text = new TextDecoder();

export function readable<T, Input>(decode: (body: Input) => T, body: Input): T | undefined {
  try {
    return decode(body);
  } catch {
    return undefined;
  }
}

export function requestIdOf(body: Uint8Array): string | undefined {
  const value = readable((body) => JSON.parse(text.decode(body)) as unknown, body);
  if (value === null || typeof value !== "object" || !("request_id" in value)) return undefined;
  const { request_id } = value;
  return typeof request_id === "string" && /^[a-f0-9]{32}$/.test(request_id)
    ? request_id
    : undefined;
}

export function scopeOf(
  { headers }: Frame,
  { session, context }: Connection
): CanonicalScope | undefined {
  const values = headers.filter(([name]) => name === ROLE_AUTHORITY_HEADER);
  if (values.length !== 1) return undefined;
  const authority = readable(decodeRoleRequestAuthority, values[0]?.[1] ?? "");
  if (authority === undefined || !("scope" in authority)) return undefined;
  return tokenAnswerContextId(authority.scope, session) === context ? authority.scope : undefined;
}
