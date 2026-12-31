import { readFileSync } from "node:fs";
import { basename, join } from "node:path";
import type { BunPlugin } from "bun";
import { type Control, CONTROLS } from "../session-orders/controls";

type Edits = Control["edits"];

const ROUND_AND_ROUND: Edits = [
  ["call-bound.ts", "until > turn.now", "until > Infinity"],
  [
    "session-waits.ts",
    "const until = Math.max(Math.min(wait?.until ?? Infinity, pause.until), closedUntil);",
    "const until = now;",
  ],
];

/** Each program by its name: the library as it is, four faults that the search over all orders plants too, and one that sends calls round without a pause. */
const BUILDS: ReadonlyMap<string, Edits> = new Map([
  ["right", []],
  ...["156", "04", "67", "243"].map((number) => [number, control(number)] as const),
  ["round", ROUND_AND_ROUND],
]);

function control(number: string): Edits {
  const found = CONTROLS.find(({ name }) => name.startsWith(`${number} `));
  if (found === undefined) throw new Error(`no control has the number ${number}`);
  return found.edits;
}

function edited(edits: Edits): BunPlugin {
  const left = new Set(edits);
  return {
    name: "edited",
    setup(build) {
      build.onLoad({ filter: /\/src\/native\/[^/]+\.ts$/ }, ({ path }) => {
        let contents = readFileSync(path, "utf8");
        for (const edit of edits) {
          const [file, find, put] = edit;
          if (file !== basename(path)) continue;
          if (contents.split(find).length !== 2)
            throw new Error(`${file} has not exactly one place with ${JSON.stringify(find)}`);
          contents = contents.replace(find, () => put);
          left.delete(edit);
        }
        return { contents, loader: "ts" };
      });
      build.onEnd(() => {
        const [missed] = left;
        if (missed !== undefined) throw new Error(`no program loads ${missed[0]}`);
      });
    },
  };
}

const [outdir] = process.argv.slice(2);
if (outdir === undefined) throw new Error("usage: build.ts <directory>");

for (const [name, edits] of BUILDS)
  await Bun.build({
    entrypoints: [join(import.meta.dir, "program.ts")],
    outdir,
    naming: `${name}.js`,
    target: "bun",
    format: "esm",
    plugins: [edited(edits)],
  });
