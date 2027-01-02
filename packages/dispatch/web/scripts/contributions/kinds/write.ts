import { type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/writes.generated.ts";

export function loadedWithTheShell(name: string, call: string): ContributionKind {
  return {
    name,
    find: { call, roots: ["web/src"] },
    fields: { name: "required" },
    idField: "name",
    render: (contributions) => [
      {
        body: "",
        imports: [...new Set(contributions.map(({ file }) => file))]
          .sort()
          .map((file) => `import "${importPath(MODULE, file)}";`),
        module: MODULE,
      },
    ],
    sets: async (contributions) =>
      contributions.map((contribution) => `${name} ${stringField(contribution, "name")}`),
  };
}

export const kind = loadedWithTheShell("write-kind", "defineWriteKind");
