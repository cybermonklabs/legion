import type { QueryClient } from "@tanstack/react-query";

export interface DraftStoreContribution {
  readonly id: string;
  readonly names: readonly string[];
  readonly signedIn?: (client: QueryClient, login: string | undefined) => void;
  readonly signedOut: (client: QueryClient, login: string) => void;
  readonly reload?: () => void;
  readonly reset?: () => void;
}

export function defineDraftStore(store: DraftStoreContribution): DraftStoreContribution {
  return store;
}
