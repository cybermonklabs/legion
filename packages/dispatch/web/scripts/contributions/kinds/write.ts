import {
  type Contribution,
  type ContributionKind,
  type GeneratedPart,
  importPath,
  stringField,
} from "../kind";

const MODULE = "web/src/writes.generated.ts";

export function loadedWithTheShell(contributions: readonly Contribution[]): GeneratedPart[] {
  const files = [...new Set(contributions.map(({ file }) => file))].sort();
  return [
    {
      body: "",
      imports: files.map((file) => `import "${importPath(MODULE, file)}";`),
      module: MODULE,
    },
  ];
}

export const kind: ContributionKind = {
  name: "write-kind",
  find: { call: "defineWriteKind", roots: ["web/src"] },
  fields: { name: "required" },
  idField: "name",
  render: loadedWithTheShell,
  sets: async (contributions) =>
    contributions.map((contribution) => `write-kind ${stringField(contribution, "name")}`),
};
