import { BLOCK_INDEX_OWED_RULE, type DispatchToolSpec } from "./shared";

export const dispatch_lenses = {
  name: "dispatch_lenses",
  order: 7100,
  example: { on: "dispatch://DSP-1/spec" },
  description:
    "Read the lenses invoked on one node, in the order they were invoked, and each chain of " +
    "triggered lenses they stand in. on is the dispatch:// address of any node you may see: an " +
    "issue, a document or a block of one, an ask, a comment or a message, or a lens " +
    "(dispatch://lens/<uuid>), a finding, a risk or a constraint; a node that does not exist " +
    "and one you may not see are both 404 NOT_FOUND, except for unpinned document-block addresses under this rule: " +
    `${BLOCK_INDEX_OWED_RULE}. Each lens comes whole: its ` +
    "dispatch://lens/<uuid> address, its kind with the words a person reads for it, the node " +
    "it stands on, who invoked it (a person or a session: under the deployment's shared agent " +
    "token the session the call named, and nobody where the write named only a workload or " +
    "envoy-dispatch premortem-convert wrote it), when, its verdict, its state, author where " +
    "it is yours alone, the lenses that triggered it and the lenses it triggered, its " +
    "findings in rank order, and its risks each with the checks that prevent it. Where on is " +
    "itself a lens, the result reads that lens too, so either end of a trigger reads the " +
    "other. A chain is the lenses joined by triggered_by, walked both ways, in the order they " +
    "were invoked; it lists at most 50 and names the lens where it stopped. A lens, a finding " +
    "or a risk you may not see is in no list and no chain. Invoke a lens with dispatch lens.",
  arguments: (z) => ({
    on: z
      .string({ min: 1 })
      .describe(
        "The dispatch:// address of the node whose lenses to read, such as dispatch://KEY-1/spec or dispatch://lens/<uuid>."
      ),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
