import { type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/writes.generated.ts";

export const kind: ContributionKind = {
  name: "write-kind",
  find: { call: "defineWriteKind", roots: ["web/src"] },
  fields: { name: "required" },
  idField: "name",
  render: (contributions) => [
    {
      body: [...new Set(contributions.map(({ file }) => file))]
        .sort()
        .map((file) => `import "${importPath(MODULE, file)}";`)
        .join("\n"),
      imports: [],
      module: MODULE,
    },
  ],
  sets: async (contributions) =>
    contributions.map((contribution) => `write-kind ${stringField(contribution, "name")}`),
};
