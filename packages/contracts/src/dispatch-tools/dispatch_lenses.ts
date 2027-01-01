import { BLOCK_INDEX_OWED_READ_RULE, type DispatchToolSpec } from "./shared";

export function dispatch_lenses() {
  return {
    name: "dispatch_lenses",
    order: 7100,
    example: { on: "dispatch://DSP-1/spec" },
    description:
      "Read a node's visible lenses and their trigger chains, in the order the lenses were recorded. " +
      "Use a Dispatch address for an issue, document, block, ask, comment, message, lens, finding, risk or constraint. " +
      "If the target is a lens, include that lens. A trigger chain follows links in both directions. " +
      "Each chain lists up to 50 addresses. If the walk stops at the limit, it names the first omitted lens. " +
      "Each lens shows its address, kind, target, author, verdict when present, and state. " +
      "It includes its triggers, ranked findings and risks with their checks. Private entries say `for you alone`. " +
      "The command omits entries you cannot see. If NOT_FOUND names the target, check its address and your access. " +
      `\n\nFor unpinned document block addresses: ${BLOCK_INDEX_OWED_READ_RULE}.`,
    arguments: (z) => ({
      on: z
        .string({ min: 1 })
        .describe(
          "The dispatch:// address of the node whose lenses to read, such as dispatch://KEY-1/spec or dispatch://lens/<uuid>."
        ),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
