import { isWellFormedText } from "./envoy-native-subjects";
import { sha256Hex } from "./sha256";

/** The first member of the array a context id hashes, which names the rule and its version. */
export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

const utf8 = new TextEncoder();

/** Orders two strings by their UTF-8 bytes, which is the order of their code points: not the
 *  order of their UTF-16 units, which `sort` uses, nor any locale's. */
function compareUTF8(left: string, right: string): number {
  const a = utf8.encode(left);
  const b = utf8.encode(right);
  for (let i = 0; i < a.length && i < b.length; i++) {
    const difference = (a[i] ?? 0) - (b[i] ?? 0);
    if (difference !== 0) return difference;
  }
  return a.length - b.length;
}

/**
 * The id of a session's authorization context: lowercase hexadecimal SHA-256 of the UTF-8 JSON
 * text `JSON.stringify` writes for `["envoy-context-v1", sid, scope, read_only, projects]`, with
 * `projects` each once and in the order of their UTF-8 bytes. `scope` and `readOnly` come from the
 * token answer. Text that has no UTF-8 encoding (a lone surrogate) is refused. The Go twin is
 * `native.ContextID`, and `fixtures/envoy-native/context.json` holds both to the same ids.
 */
export function contextId(
  sid: string,
  scope: string,
  readOnly: boolean,
  projects: readonly string[]
): string {
  for (const text of [sid, scope, ...projects]) {
    if (!isWellFormedText(text)) {
      throw new Error(`a context names text with no UTF-8 encoding: ${JSON.stringify(text)}`);
    }
  }
  const unique = [...new Set(projects)].sort(compareUTF8);
  return sha256Hex(
    utf8.encode(JSON.stringify([ENVOY_CONTEXT_DOMAIN, sid, scope, readOnly, unique]))
  );
}
