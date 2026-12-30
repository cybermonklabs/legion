import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { ENVOY_VISIBLE_ASCII_PATTERN } from "./envoy-native-records";
import { compareUtf8, isWellFormedText, isWholeNumber, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

export const ENVOY_CONTEXT_OWNER_MAX_BYTES = 64;
export const ENVOY_CONTEXT_OWNER_PATTERN = new RegExp(
  `^[a-z0-9-]{1,${ENVOY_CONTEXT_OWNER_MAX_BYTES}}$`
);

export function isContextOwner(value: unknown): value is string {
  return typeof value === "string" && ENVOY_CONTEXT_OWNER_PATTERN.test(value);
}

export const TOKEN_ANSWER_ON_BEHALF_OF_MAX_BYTES = 512;
export const ON_BEHALF_OF_RULE = `1 to ${TOKEN_ANSWER_ON_BEHALF_OF_MAX_BYTES} bytes of visible ASCII`;

export function isOnBehalfOf(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length <= TOKEN_ANSWER_ON_BEHALF_OF_MAX_BYTES &&
    ENVOY_VISIBLE_ASCII_PATTERN.test(value)
  );
}

/** The words of `member`. A program, and a session with no person behind it, has `full`. */
export const TOKEN_MEMBERS = ["full", "limited"] as const;
export type TokenMember = (typeof TOKEN_MEMBERS)[number];

/** A session with no owner has owner `""`, one with no binding has generation 0, and one whose rights
 *  have no `member` has member `""`. `on_behalf_of` is who stands behind the session: one opaque text,
 *  which a reader only compares. Every member is required, so a caller that holds one of them cannot
 *  leave it out. An error about a member names its rule and never its text, since `on_behalf_of` is
 *  personal data and errors are logged. */
export interface EnvoyContextAuthority {
  readonly scope: string;
  readonly read_only: boolean;
  readonly projects: readonly string[];
  readonly owner: string;
  readonly binding_generation: number;
  readonly on_behalf_of: string;
  readonly member: TokenMember | "";
}

export function contextId(sid: string, authority: EnvoyContextAuthority): string {
  refuseIllFormed(authority.projects);
  const unique = [...new Set(authority.projects)].sort(compareUtf8);
  return sha256Hex(
    contextText(sid, {
      scope: authority.scope,
      read_only: authority.read_only,
      projects: unique,
      owner: authority.owner,
      binding_generation: authority.binding_generation,
      on_behalf_of: authority.on_behalf_of,
      member: authority.member,
    })
  );
}

/** The JSON array that a context id hashes. `member` is its last element, and only an authority that
 *  has one gets that element. */
export function contextText(sid: string, authority: EnvoyContextAuthority): Uint8Array {
  const { scope, projects, owner, on_behalf_of, member } = authority;
  const generation = authority.binding_generation;
  refuseIllFormed([sid, scope, ...projects]);
  if (owner !== "" && !isContextOwner(owner)) {
    throw new Error("a context names an owner that is no session owner");
  }
  if (!isOnBehalfOf(on_behalf_of)) {
    throw new Error(`a context names an on_behalf_of that is not ${ON_BEHALF_OF_RULE}`);
  }
  if (member !== "" && !TOKEN_MEMBERS.includes(member)) {
    throw new Error(`a context names a member that is neither ${TOKEN_MEMBERS.join(" nor ")}`);
  }
  if (!isWholeNumber(generation, JSON_SEQUENCE_MAX)) {
    throw new Error(
      `a context names binding generation ${generation}, not 0 to ${JSON_SEQUENCE_MAX}`
    );
  }
  return textBytes(
    JSON.stringify([
      ENVOY_CONTEXT_DOMAIN,
      sid,
      scope,
      authority.read_only,
      projects,
      owner,
      generation,
      on_behalf_of,
      ...(member === "" ? [] : [member]),
    ])
  );
}

function refuseIllFormed(texts: readonly string[]): void {
  if (!texts.every(isWellFormedText)) {
    throw new Error("a context names text with no UTF-8 encoding");
  }
}
