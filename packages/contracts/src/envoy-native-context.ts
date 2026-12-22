import { isWellFormedText, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

/** The first member of the array a context id hashes, which names the rule and its version. */
export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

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
 * text `JSON.stringify` writes for `["envoy-context-v1", sid, scope, read_only, projects]`, with
 * `projects` each once and in the order of their UTF-8 bytes. `scope` and `readOnly` come from the
 * token answer. Text that has no UTF-8 encoding (a lone surrogate) is refused. The UTF-8 bytes are
 * written by `textBytes`, never TextEncoder, which Bun writes wrongly for a long text. The Go twin
 * is `native.ContextID`, and `fixtures/envoy-native/context.json` holds both to the same ids.
 */
export function contextId(
  sid: string,
  scope: string,
  readOnly: boolean,
  projects: readonly string[]
): string {
  refuseIllFormed([sid, scope, ...projects]);
  // Each project is encoded once, and the sort orders the encodings.
  const unique = [...new Set(projects)]
    .map((project) => ({ project, bytes: textBytes(project) }))
    .sort((left, right) => compareBytes(left.bytes, right.bytes))
    .map(({ project }) => project);
  return sha256Hex(contextText(sid, scope, readOnly, unique));
}

/** The UTF-8 text `contextId` hashes, with `projects` in the order given, which a context's
 *  authority parts hold. Text that has no UTF-8 encoding is refused. The Go twin is
 *  `native.ContextText`. */
export function contextText(
  sid: string,
  scope: string,
  readOnly: boolean,
  projects: readonly string[]
): Uint8Array {
  refuseIllFormed([sid, scope, ...projects]);
  return textBytes(JSON.stringify([ENVOY_CONTEXT_DOMAIN, sid, scope, readOnly, projects]));
}

function refuseIllFormed(texts: readonly string[]): void {
  for (const text of texts) {
    if (!isWellFormedText(text)) {
      throw new Error(`a context names text with no UTF-8 encoding: ${JSON.stringify(text)}`);
    }
  }
}
