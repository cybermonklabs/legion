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
  projects: readonly string[],
  owner: string,
  bindingGeneration: number
): string {
  if (!Number.isSafeInteger(bindingGeneration) || bindingGeneration < 0) {
    throw new RangeError("a binding generation is not an exact nonnegative JSON integer");
  }
  for (const text of [sid, scope, owner, ...projects]) {
    if (!isWellFormedText(text)) {
      throw new Error(`a context names text with no UTF-8 encoding: ${JSON.stringify(text)}`);
    }
  }
  const unique = [...new Set(projects)]
    .map((project) => ({ project, bytes: textBytes(project) }))
    .sort((left, right) => compareBytes(left.bytes, right.bytes))
    .map(({ project }) => project);
  return sha256Hex(
    textBytes(
      JSON.stringify([
        ENVOY_CONTEXT_DOMAIN,
        sid,
        scope,
        readOnly,
        unique,
        owner,
        bindingGeneration,
      ])
    )
  );
}
