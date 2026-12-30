import type { QueryClient } from "@tanstack/react-query";

import type { ReferencedByReads } from "./referenced-by-pages";

export const referencedByOwners = new WeakMap<QueryClient, Map<string, ReferencedByReads>>();
