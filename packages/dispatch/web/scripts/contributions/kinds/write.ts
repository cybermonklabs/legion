// A write kind: a top-level `export const` whose value is a `defineWriteKind({ … })` call
// (features/writes/write-store.ts), with its `name` as a literal. The kind writes
// web/src/writes.generated.ts, which imports each kind's module and exports WRITE_KINDS. app.tsx
// imports it before any page's code, so each kind is registered with the write store before a
// reload's kept writes resume, on any page. A `defineWriteKind` call anywhere else fails the run.
// WRITE_KINDS has the declared type AnyWriteKind: the type of a kind's record may be a name that
// its module does not export, which a declaration of the inferred type could not name.

import { type Contribution, type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/writes.generated.ts";

const STORE = "web/src/features/writes/write-store";

function aliases(contributions: readonly Contribution[]): Map<Contribution, string> {
  const names = new Map<Contribution, string>();
  const taken = new Set<string>();
  for (const contribution of contributions) {
    let name = contribution.exportName;
    for (let suffix = 2; taken.has(name); suffix += 1) name = `${contribution.exportName}${suffix}`;
    taken.add(name);
    names.set(contribution, name);
  }
  return names;
}

export const kind: ContributionKind = {
  name: "write-kind",
  find: { call: "defineWriteKind", roots: ["web/src"] },
  fields: { name: "required" },
  idField: "name",
  check: (contributions) =>
    contributions.flatMap((contribution) =>
      stringField(contribution, "name").trim() === ""
        ? [`${contribution.file}: ${contribution.exportName}: name is empty`]
        : []
    ),
  render: (contributions) => {
    const alias = aliases(contributions);
    return [
      {
        body:
          "export const WRITE_KINDS: readonly AnyWriteKind[] = [\n" +
          contributions.map((contribution) => `  ${alias.get(contribution)},\n`).join("") +
          "];\n",
        imports: [
          `import type { AnyWriteKind } from "${importPath(MODULE, STORE)}";`,
          ...contributions.map((contribution) => {
            const name = alias.get(contribution);
            const imported =
              name === contribution.exportName ? name : `${contribution.exportName} as ${name}`;
            return `import { ${imported} } from "${importPath(MODULE, contribution.file)}";`;
          }),
        ],
        module: MODULE,
      },
    ];
  },
  sets: async (contributions) =>
    contributions.map((contribution) => `write-kind ${stringField(contribution, "name")}`),
};
