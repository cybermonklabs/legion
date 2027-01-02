import { useQuery, useQueryClient } from "@tanstack/react-query";

import { hasAnswer, readState } from "../../api/page-error";
import { issueQuery } from "../../api/queries";

export interface HeaderAncestor {
  readonly key: string;
  readonly title: string | undefined;
}

export function useHeaderAncestors(
  issueKey: string,
  parent: string | null
): readonly HeaderAncestor[] {
  const client = useQueryClient();
  const walk = useQuery({
    enabled: parent !== null,
    queryFn: async (): Promise<readonly HeaderAncestor[]> => {
      const chain: HeaderAncestor[] = [];
      const seen = new Set<string>([issueKey]);
      let next = parent;
      while (next !== null && !seen.has(next)) {
        seen.add(next);
        const key = next;
        const query = issueQuery(key);
        try {
          const read = await client.fetchQuery({
            ...query,
            staleTime: Number.POSITIVE_INFINITY,
          });
          chain.unshift({ key, title: read.title });
          next = read.parent;
        } catch {
          const held = hasAnswer(readState(client, query.queryKey))
            ? client.getQueryData(query.queryKey)
            : undefined;
          chain.unshift({ key, title: held?.title });
          next = held?.parent ?? null;
        }
      }
      return chain;
    },
    queryKey: ["issue-tree-chain", issueKey, parent],
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (parent === null) return [];
  return walk.data ?? [{ key: parent, title: undefined }];
}

export function foldAncestors(
  chain: readonly HeaderAncestor[],
  open: boolean
): { readonly drawn: readonly HeaderAncestor[]; readonly folded: number } {
  const first = chain[0];
  const last = chain[chain.length - 1];
  if (open || chain.length < 3 || first === undefined || last === undefined) {
    return { drawn: chain, folded: 0 };
  }
  return { drawn: [first, last], folded: chain.length - 2 };
}

export function foldedAncestorsLabel(folded: number): string {
  return `… ${folded} more`;
}
