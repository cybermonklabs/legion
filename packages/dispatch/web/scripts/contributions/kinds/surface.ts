// The reading surfaces are INFRA-6472's list, DISPATCH_READING_SURFACES of @legion/contracts, not
// contribution files. This kind reads no file, and adds a line to `--print-sets` for each row, so a
// change that moves a surface's mount shows whether the set of surfaces stayed the same.

import type { ContributionKind } from "../kind";

export const kind: ContributionKind = {
  name: "surface",
  sets: async () => {
    // Loaded here, not at the top: rendering reads no surface, and the index renders at install,
    // where a failed gen-api.ts has removed the generated modules that @legion/contracts imports.
    const { DISPATCH_READING_SURFACES } = await import("@legion/contracts");
    return DISPATCH_READING_SURFACES.map((row) => `surface ${row.surface}`);
  },
};
