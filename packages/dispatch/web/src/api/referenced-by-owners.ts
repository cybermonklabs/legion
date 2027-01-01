import type { QueryClient } from "@tanstack/react-query";

export const referencedByOwners = new WeakMap<QueryClient, { clear(): void }>();
