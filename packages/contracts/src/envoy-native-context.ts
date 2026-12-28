import { compareBytes, isWellFormedText, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";

export const ENVOY_CONTEXT_DOMAIN = "envoy-context-v1" as const;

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
  const unique = [...new Set(projects)]
    .map((project) => ({ project, bytes: textBytes(project) }))
    .sort((left, right) => compareBytes(left.bytes, right.bytes))
    .map(({ project }) => project);
  return sha256Hex(textBytes(JSON.stringify([ENVOY_CONTEXT_DOMAIN, sid, scope, readOnly, unique])));
}
