import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { isWellFormedText, isWholeNumber, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

export const ENVOY_CONTEXT_OWNER_MAX_BYTES = 64;
export const ENVOY_CONTEXT_OWNER_PATTERN = new RegExp(
  `^[a-z0-9-]{1,${ENVOY_CONTEXT_OWNER_MAX_BYTES}}$`
);

export function isContextOwner(value: unknown): value is string {
  return typeof value === "string" && ENVOY_CONTEXT_OWNER_PATTERN.test(value);
}

/** A session with no owner has owner `""`, and one with no binding has generation 0. Every member
 *  is required, so a caller that holds an owner or a generation cannot leave it out. */
export interface EnvoyContextAuthority {
  readonly scope: string;
  readonly read_only: boolean;
  readonly projects: readonly string[];
  readonly owner: string;
  readonly binding_generation: number;
}

function compareBytes(a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < a.length && i < b.length; i++) {
    const difference = (a[i] as number) - (b[i] as number);
    if (difference !== 0) return difference;
  }
  return a.length - b.length;
}

export function contextId(sid: string, authority: EnvoyContextAuthority): string {
  refuseIllFormed(authority.projects);
  const unique = [...new Set(authority.projects)]
    .map((project) => ({ project, bytes: textBytes(project) }))
    .sort((left, right) => compareBytes(left.bytes, right.bytes))
    .map(({ project }) => project);
  // Each member is read by name: a spread copies own properties only, and leaves out a getter's.
  return sha256Hex(
    contextText(sid, {
      scope: authority.scope,
      read_only: authority.read_only,
      projects: unique,
      owner: authority.owner,
      binding_generation: authority.binding_generation,
    })
  );
}

export function contextText(sid: string, authority: EnvoyContextAuthority): Uint8Array {
  const { scope, projects, owner } = authority;
  const generation = authority.binding_generation;
  refuseIllFormed([sid, scope, ...projects]);
  if (owner !== "" && !isContextOwner(owner)) {
    throw new Error(`a context names an owner that is no session owner: ${JSON.stringify(owner)}`);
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
    ])
  );
}

function refuseIllFormed(texts: readonly string[]): void {
  for (const text of texts) {
    if (!isWellFormedText(text)) {
      throw new Error(`a context names text with no UTF-8 encoding: ${JSON.stringify(text)}`);
    }
  }
}
