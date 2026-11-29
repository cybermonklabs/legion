import { hashKey, type MutationKey } from "@tanstack/react-query";

// The name the margin reads a composer's drafts under from outside the composer, apart from the
// composer's hook (`useKeptDrafts.ts`), so that the margin's provider
// (`features/margin/margin-context.tsx`) reads the name without importing the whole hook, and the
// composer's draft model with it (dispatch://INFRA-1109, R13).

/** The name of the composer that sends under `mutationKey` (`KeptUnder.composerName`): its send's
 *  own name, which is what it keeps the reader's drafts under (`keptNames`). The margin keeps and
 *  reads a compose's drafts under it from outside the composer (`giveWay`, `useMarginSheet`). */
export function composerNameOf(mutationKey: MutationKey): string {
  return hashKey(mutationKey);
}
