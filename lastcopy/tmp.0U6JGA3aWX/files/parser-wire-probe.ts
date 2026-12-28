import { join } from "node:path";
import { strict as assert } from "node:assert";
import { readFileSync, writeFileSync } from "node:fs";
const [repo, envoy, commit, binary, source, productionMap] = Bun.argv.slice(2);
assert(repo && envoy && commit && binary && source);
// The caller chooses the checkout that supplies the real glue selector.
const { parserOverlay, selectParserBuild } = await import(join(repo, "packages/pi-legion/scripts/skill-scenarios/dispatch-blocks-glue.ts"));
const { BUILD_ENVIRONMENT, environmentOf } = await import(join(repo, "packages/pi-legion/scripts/skill-scenarios/dispatch-blocks-environment.ts"));
const { forms, declares } = selectParserBuild(envoy, commit);
const replacements = parserOverlay(envoy, forms);
if (productionMap) {
  const files: Record<string, string> = JSON.parse(readFileSync(productionMap, "utf8"));
  for (const [relative, source] of Object.entries(files)) replacements[join(envoy, relative)] = source;
}
const main = join(envoy, "cmd/dispatch-blocks/main.go");
assert(Object.hasOwn(replacements, main), "The expected Go parser overlay entry is missing");
replacements[main] = source;
const overlay = `${binary}.overlay.json`;
writeFileSync(overlay, JSON.stringify({Replace: replacements}));
const ld = [`-X main.builtFrom=${commit}`, ...Object.entries(declares).map(([name, value]) => `-X main.${name}=${value}`)].join(" ");
const built = Bun.spawnSync(["go", "-C", envoy, "build", "-overlay", overlay, "-trimpath", "-buildvcs=false", "-ldflags", ld, "-o", binary, "./cmd/dispatch-blocks"], {env: environmentOf(BUILD_ENVIRONMENT)});
assert.equal(built.exitCode, 0, built.stderr.toString());
const stamped = Bun.spawnSync([binary, "built"]);
assert.equal(stamped.exitCode, 0, stamped.stderr.toString());
assert.equal(JSON.parse(stamped.stdout.toString()).commit, commit);
const schema = Bun.spawnSync([binary, "schema"]);
assert.equal(schema.exitCode, 0, schema.stderr.toString());
const markdown = '# Plan\n\n:::plan_task{#task steps="implementer reviewer"}\nBuild the parser.\n:::\n';
const result = Bun.spawnSync([binary, "seed"], {
  stdin: new TextEncoder().encode(JSON.stringify({markdown, schema: JSON.parse(schema.stdout.toString())})),
});
assert.equal(result.exitCode, 0, result.stderr.toString());
const answer = JSON.parse(result.stdout.toString());
const heading = answer.text?.blocks.find((block: {type: string}) => block.type === "heading");
const task = answer.text?.blocks.find((block: {type: string}) => block.type === "plan_task");
assert(heading && task, result.stdout.toString());
assert.equal(Object.hasOwn(heading, "attributes"), false, JSON.stringify(heading));
assert(task.attributes.some((a: {name: string,value: string}) => a.name === "steps" && a.value === "implementer reviewer"), JSON.stringify(task));
console.log(`${commit}: parser built, untyped attributes omitted, typed attributes preserved`);
