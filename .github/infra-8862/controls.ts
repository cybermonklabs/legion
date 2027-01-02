import { readFileSync, writeFileSync } from "node:fs";

const [edit, tree] = process.argv.slice(2);
const edits: Record<string, { anchor: RegExp; becomes: string; says: string }> = {
  "no-round": {
    anchor: /\tif open == "" && !drift\.reasons\.OpensRound\(\)[^\n]*\{\n\t\treturn nil\n\t\}\n/g,
    becomes: '\tif open == "" {\n\t\treturn nil\n\t}\n',
    says: "the walk of this build opens no round",
  },
  "any-round": {
    anchor: /\tif open == "" && !awaited && !slices\.Contains\(drift\.reasons\.Kinds\(\), runtime\.DriftRepository\) \{\n/g,
    becomes: '\tif false && open == "" && !awaited && !slices.Contains(drift.reasons.Kinds(), runtime.DriftRepository) {\n',
    says: "a difference opens a round in this build also while no role waits for a new pod",
  },
};
const chosen = edits[edit ?? ""];
if (!chosen || !tree) throw new Error(`usage: controls.ts ${Object.keys(edits).join("|")} <tree>`);
const file = `${tree}/packages/daemon/internal/daemon/podupdate.go`;
const source = readFileSync(file, "utf8");
const found = source.match(chosen.anchor) ?? [];
if (found.length !== 1) throw new Error(`${file} holds the condition of ${edit} ${found.length} times, want once`);
writeFileSync(file, source.replace(chosen.anchor, () => chosen.becomes));
console.log(`   ${edit}: ${chosen.says}`);
