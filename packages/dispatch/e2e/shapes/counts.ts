/** `bun run shapes:counts --shape <name> [--out <file>]`, in `packages/dispatch`: writes the
 *  resolved counts of one named shape of `e2e/shapes.ts` as JSON to `<file>`, or prints them with
 *  no `--out`, the same bytes either way. `dispatch-seed --counts` decodes that file, and
 *  `packages/envoy/cmd/dispatch-seed/testdata/counts-ci.json` and `counts-empty.json` are this
 *  command's output, which `e2e/__tests__/shapes.test.ts` holds byte for byte. A relative `<file>`
 *  is read from `packages/dispatch`, where `bun run` starts the command. A command line it cannot
 *  read, a shape it does not know among them, prints the usage and exits 2. */

import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

import { isShapeName, type ShapeName, shapeNames } from "../shape-names";
import { shapeCountsJson } from "../shapes";

const usage = `usage: bun run shapes:counts --shape <${shapeNames.join("|")}> [--out <file>]`;

/** The command line, or the usage and exit 2. `parseArgs` refuses an unknown flag, a flag whose
 *  value is missing and a positional argument. */
function readArguments(): { shape: ShapeName; out: string | undefined } {
  try {
    const { values } = parseArgs({
      options: { out: { type: "string" }, shape: { type: "string" } },
      strict: true,
    });
    const { out, shape } = values;
    if (shape === undefined || !isShapeName(shape) || out === "") throw new Error(usage);
    return { out, shape };
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

if (import.meta.main) {
  const { out, shape } = readArguments();
  const json = shapeCountsJson(shape);
  if (out === undefined) process.stdout.write(json);
  else writeFileSync(out, json);
}
