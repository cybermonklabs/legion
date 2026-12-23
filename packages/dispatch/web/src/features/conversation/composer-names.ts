import { hashKey, type MutationKey } from "@tanstack/react-query";

export function composerNameOf(mutationKey: MutationKey): string {
  return hashKey(mutationKey);
}
