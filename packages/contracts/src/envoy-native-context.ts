import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { isWellFormedText, isWholeNumber, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

/** The first member of the array a context id hashes, which names the rule and its version. */
export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

/** The most bytes a session's owner holds, which a context id binds. */
export const ENVOY_CONTEXT_OWNER_MAX_BYTES = 64;
/** A session's owner: 1 to ENVOY_CONTEXT_OWNER_MAX_BYTES bytes of lowercase ASCII letters, digits
 *  and `-`. */
export const ENVOY_CONTEXT_OWNER_PATTERN = new RegExp(
  `^[a-z0-9-]{1,${ENVOY_CONTEXT_OWNER_MAX_BYTES}}$`
);

/** Whether `value` is a session's owner (ENVOY_CONTEXT_OWNER_PATTERN). The Go twin is
 *  `native.ValidContextOwner`. */
export function isContextOwner(value: unknown): value is string {
  return typeof value === "string" && ENVOY_CONTEXT_OWNER_PATTERN.test(value);
}

/**
 * What a context id binds beside its session: the scope, `read_only` and projects of the token
 * answer, the session's owner (`""` where it has none) and its binding generation (0 where it has
 * no binding). Every member is required, so a caller that holds an owner or a generation cannot
 * leave it out. The Go twin is `native.ContextAuthority`.
 */
export interface EnvoyContextAuthority {
  readonly scope: string;
  readonly read_only: boolean;
  readonly projects: readonly string[];
  readonly owner: string;
  readonly binding_generation: number;
}

/** Orders two byte strings bytewise: for UTF-8, the order of the code points, which is neither the
 *  order of their UTF-16 units, which `sort` uses, nor any locale's. */
function compareBytes(a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < a.length && i < b.length; i++) {
    const difference = (a[i] as number) - (b[i] as number);
    if (difference !== 0) return difference;
  }
  return a.length - b.length;
}

/**
 * The id of a session's authorization context: lowercase hexadecimal SHA-256 of the UTF-8 JSON
 * text `JSON.stringify` writes for
 * `["envoy-context-v1", sid, scope, read_only, projects, owner, binding_generation]`, with
 * `projects` each once and in the order of their UTF-8 bytes. Every member but `sid` comes from the
 * token answer. It refuses what `contextText` refuses. The UTF-8 bytes are written by `textBytes`,
 * never TextEncoder, which Bun writes wrongly for a long text. The Go twin is `native.ContextID`,
 * and `fixtures/envoy-native/context.json` holds both to the same ids.
 */
export function contextId(sid: string, authority: EnvoyContextAuthority): string {
  refuseIllFormed(authority.projects);
  // Each project is encoded once, and the sort orders the encodings.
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

/** The UTF-8 text `contextId` hashes, with `projects` in the order given, which a context's
 *  authority parts hold. It refuses text that has no UTF-8 encoding, an owner that is neither `""`
 *  nor `isContextOwner`'s, and a binding generation that is not a whole number from 0 to
 *  JSON_SEQUENCE_MAX. The Go twin is `native.ContextText`. */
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
