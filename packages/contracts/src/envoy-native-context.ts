import { isWellFormedText, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

function compareBytes(a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < a.length && i < b.length; i++) {
    const difference = (a[i] as number) - (b[i] as number);
    if (difference !== 0) return difference;
  }
  return a.length - b.length;
}

export function contextId(
  sid: string,
  scope: string,
  readOnly: boolean,
  projects: readonly string[]
): string {
  refuseIllFormed([sid, scope, ...projects]);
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
