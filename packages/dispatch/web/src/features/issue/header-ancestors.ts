import { useQuery, useQueryClient } from "@tanstack/react-query";

import { issueQuery } from "../../api/queries";

/** One ancestor of the issue, as a header's tree draws it: its key, and its title once the
 *  ancestor's own read has landed. */
export interface HeaderAncestor {
  readonly key: string;
  readonly title: string | undefined;
}

/**
 * The issue's ancestors, the root first and the parent last (the design's Part 2, 11.1 row 1:
 * "the project, then the issue's ancestors, then its key"). Each is read from its own issue
 * read, the read its page makes, so opening one costs no second read; until the walk lands, the
 * parent shows by its key alone, as it did before the chain was drawn. A parent this reader
 * cannot read ends the chain there, by its key, so a tree the reader sees part of still draws,
 * and a cycle in the stored parents stops at the first key seen twice.
 */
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
        try {
          const read = await client.fetchQuery({
            ...issueQuery(key),
            staleTime: Number.POSITIVE_INFINITY,
          });
          chain.unshift({ key, title: read.title });
          next = read.parent;
        } catch {
          chain.unshift({ key, title: undefined });
          next = null;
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

/** What a tree draws of `chain`: every ancestor where the tree is three levels or less, and
 *  deeper than that the root and the parent, with the ones between folded into "… N more", which
 *  opens the whole chain (the design's 11.1 row 1 and 11.3). `folded` stands after the first
 *  ancestor drawn. */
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

/** The control's words, which name how many ancestors it opens. */
export function foldedAncestorsLabel(folded: number): string {
  return `… ${folded} more`;
}
