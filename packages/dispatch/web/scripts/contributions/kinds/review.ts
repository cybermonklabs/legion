// A route's review: each `*.review.ts` file exports `contributions`, the ReviewRoute entries
// (e2e/review-kit.ts) of the routes whose module sits in its directory (ROUTES of
// web/src/route-data.ts). The kind writes e2e/review.generated.ts, which e2e/review-routes.ts
// alone imports, with the entries in the order of their route, then by name.

import { ROUTES } from "../../../src/route-data";
import { type Contribution, type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "e2e/review.generated.ts";

const KIT = "e2e/review-kit";

const LAYERS: Readonly<Record<string, true>> = { scan: true, shoot: true, "shoot-phone": true };

function routeOf(pattern: string): number {
  return ROUTES.findIndex((route) => (route.paths as readonly string[]).includes(pattern));
}

function layersOf(contribution: Contribution): readonly string[] | undefined {
  const layers = contribution.fields.layers;
  return Array.isArray(layers) && layers.every((layer) => typeof layer === "string")
    ? (layers as string[])
    : undefined;
}

function where(contribution: Contribution): string {
  return `${contribution.file}: ${String(contribution.fields.name)}`;
}

function aliases(files: readonly string[]): Map<string, string> {
  const names = new Map<string, string>();
  const taken = new Set<string>();
  for (const file of files) {
    const stem = (file.split("/").at(-1) ?? file).replace(/\.review\.ts$/, "");
    const base = `${stem.replace(/[^A-Za-z0-9]+([A-Za-z0-9])?/g, (_, next: string | undefined) => (next ?? "").toUpperCase())}Reviews`;
    let name = /^[A-Za-z]/.test(base) ? base : `review${base}`;
    for (let suffix = 2; taken.has(name); suffix += 1) name = `${base}${suffix}`;
    taken.add(name);
    names.set(file, name);
  }
  return names;
}

export const kind: ContributionKind = {
  name: "review",
  find: { roots: ["web/src"], suffix: ".review.ts" },
  fields: { kind: "required", layers: "optional", name: "required", pattern: "required" },
  idField: "name",
  order: (contribution) => routeOf(stringField(contribution, "pattern")),
  reads: ["web/src/route-data.ts"],
  refuseImport: ({ resolved, specifier, typeOnly }) =>
    resolved === KIT || (specifier === "@playwright/test" && typeOnly)
      ? undefined
      : "a review file imports only types from @playwright/test, and e2e/review-kit.ts, so a " +
        "spec that reads the review routes loads no seed, database or harness module with them",
  check: (contributions) => {
    const errors: string[] = [];
    for (const contribution of contributions) {
      const pattern = contribution.fields.pattern;
      if (typeof pattern !== "string" || routeOf(pattern) === -1) {
        errors.push(
          `${where(contribution)}: pattern ${JSON.stringify(pattern)} is no path of ROUTES (web/src/route-data.ts)`
        );
      }
      const reviewKind = contribution.fields.kind;
      const layers = layersOf(contribution);
      if (reviewKind === "reviewed") {
        if (
          layers === undefined ||
          layers.length === 0 ||
          layers.some((layer) => LAYERS[layer] !== true)
        ) {
          errors.push(
            `${where(contribution)}: a reviewed entry's layers are a literal list of scan, shoot and shoot-phone`
          );
        }
      } else if (reviewKind === "excluded") {
        if (contribution.fields.layers !== undefined) {
          errors.push(`${where(contribution)}: an excluded entry has no layers`);
        }
      } else {
        errors.push(`${where(contribution)}: kind is "reviewed" or "excluded"`);
      }
    }
    return errors;
  },
  render: (contributions) => {
    const files = [...new Set(contributions.map((contribution) => contribution.file))].sort();
    const alias = aliases(files);
    const exportOf = new Map(
      contributions.map((contribution) => [contribution.file, contribution.exportName])
    );
    const entries = contributions.map((contribution) => {
      const name = alias.get(contribution.file);
      return contribution.index === undefined ? `  ${name},` : `  ${name}[${contribution.index}],`;
    });
    const names = contributions.map((contribution) =>
      JSON.stringify(stringField(contribution, "name"))
    );
    return [
      {
        body:
          "export const reviewContributions: readonly ReviewRoute[] = [\n" +
          entries.map((entry) => `${entry}\n`).join("") +
          "];\n\n" +
          "// Each entry's name, so that a reader that names an entry fails the typecheck once it is renamed.\n" +
          `export type ReviewName =${names.length === 0 ? " never" : names.map((name) => `\n  | ${name}`).join("")};\n`,
        imports: [
          `import type { ReviewRoute } from "${importPath(MODULE, KIT)}";`,
          ...files.map(
            (file) =>
              `import { ${exportOf.get(file)} as ${alias.get(file)} } from "${importPath(MODULE, file)}";`
          ),
        ],
        module: MODULE,
      },
    ];
  },
  sets: async (contributions) =>
    contributions.map((contribution) => {
      const reviewKind = stringField(contribution, "kind");
      const layers = reviewKind === "reviewed" ? (layersOf(contribution) ?? []).join(",") : "-";
      return `review ${stringField(contribution, "name")} ${reviewKind} ${stringField(contribution, "pattern")} ${layers}`;
    }),
};
