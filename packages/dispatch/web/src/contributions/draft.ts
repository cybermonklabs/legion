// A draft store: the drafts a feature keeps for the signed-in person in the tab's storage. A
// module that makes a store (`createDraftStore` or `draftStore` of features/writes/draft-store.ts)
// declares it as a top-level `export const` whose value is a `defineDraftStore({ … })` call, with
// `id` and `names` as literals. web/scripts/contributions/kinds/draft.ts finds each call, fails on
// a store name that two stores give, writes DRAFT_STORE_NAMES into ids.generated.ts and
// DRAFT_STORES into drafts.generated.ts. AuthGate (app.tsx) tells every store of each sign-in and
// sign-out, so a sign-out or a change of login clears every store.

import type { QueryClient } from "@tanstack/react-query";

export interface DraftStoreContribution {
  /** The store's name in the index. */
  readonly id: string;
  /** The store names it keeps tab entries under (DRAFT_STORE_NAMES); none is another store's. */
  readonly names: readonly string[];
  /** The tab's person is `login`, or none: drop every draft of another person. */
  readonly signedIn: (client: QueryClient, login: string | undefined) => void;
  /** `login` signed out: drop that person's drafts, in the tab and in its storage. */
  readonly signedOut: (client: QueryClient, login: string) => void;
  /** Read the tab's storage again, as a reload does; for a store kept in a module. */
  readonly reload?: () => void;
  /** Forget every draft and read nothing again, as a new page does; for a store kept in a module. */
  readonly reset?: () => void;
}

/** Declares a feature's draft store for the index; the value is the store unchanged. */
export function defineDraftStore<const S extends DraftStoreContribution>(store: S): S {
  return store;
}
