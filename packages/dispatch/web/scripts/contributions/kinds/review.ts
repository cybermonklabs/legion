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
    const start = /^[A-Za-z]/.test(base) ? base : `review${base}`;
    let name = start;
    for (let suffix = 2; taken.has(name); suffix += 1) name = `${start}${suffix}`;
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
      const entry = contribution.index === undefined ? `${name}` : `${name}[${contribution.index}]`;
      const at =
        contribution.index === undefined
          ? contribution.file
          : `${contribution.file}: contributions[${contribution.index}]`;
      const read = Object.keys(kind.fields ?? {})
        .sort()
        .map((field) => {
          const value = contribution.fields[field];
          return `${field}: ${value === undefined ? "undefined" : JSON.stringify(value)}`;
        })
        .join(", ");
      return `  asRead(${entry}, ${JSON.stringify(at)}, { ${read} }),`;
    });
    const union = (names: readonly string[]) =>
      names.length === 0 ? " never" : names.map((name) => `\n  | ${JSON.stringify(name)}`).join("");
    const names = contributions.map((contribution) => stringField(contribution, "name"));
    const reviewed = contributions
      .filter((contribution) => contribution.fields.kind === "reviewed")
      .map((contribution) => stringField(contribution, "name"));
    return [
      {
        body:
          "// Each entry as the script read it. A file that changes an entry after its literal fails\n" +
          "// here as the index loads. The index holds a frozen copy with the literal's values, so a\n" +
          "// change to the file's object after that, as a callback runs, does not reach the index,\n" +
          "// and the index and `--print-sets` cannot disagree.\n" +
          "function asRead(\n" +
          "  entry: ReviewRoute,\n" +
          "  at: string,\n" +
          "  read: Readonly<Record<string, unknown>>\n" +
          "): ReviewRoute {\n" +
          "  // The descriptors, so that a getter (a lazy `ready`) runs when it is read, not here.\n" +
          "  const copy: Record<string, unknown> = Object.defineProperties(\n" +
          "    {},\n" +
          "    Object.getOwnPropertyDescriptors(entry)\n" +
          "  );\n" +
          "  for (const [field, value] of Object.entries(read)) {\n" +
          "    const now = copy[field];\n" +
          "    if (JSON.stringify(now) !== JSON.stringify(value)) {\n" +
          "      throw new Error(\n" +
          `        \`\${at}: \${field} is \${JSON.stringify(now)} as the file runs, not \${JSON.stringify(value)} as its literal reads\`\n` +
          "      );\n" +
          "    }\n" +
          "    if (Array.isArray(value)) {\n" +
          "      Object.defineProperty(copy, field, { enumerable: true, value: Object.freeze([...value]) });\n" +
          "    }\n" +
          "  }\n" +
          "  return Object.freeze(copy) as unknown as ReviewRoute;\n" +
          "}\n\n" +
          "export const reviewContributions: readonly ReviewRoute[] = [\n" +
          entries.map((entry) => `${entry}\n`).join("") +
          "];\n\n" +
          "// The names, so that a reader that names an entry fails the typecheck once it is renamed.\n" +
          `export type ReviewName =${union(names)};\n\n` +
          "// The names of the reviewed entries, so that a reader that needs one fails the typecheck\n" +
          "// once it is excluded.\n" +
          `export type ReviewedName =${union(reviewed)};\n`,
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
