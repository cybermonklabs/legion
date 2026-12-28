import { expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const temp = temporaryDirectories("pod-fan-session-store");
const deploymentSource = new Bun.Glob(
  "**/{Dockerfile,*.{go,ts,js,mjs,cjs,sh,bash,py,json,yaml,yml,toml,Dockerfile,tpl,tmpl}}"
);
const unrelated =
  /(?:^|\/)(?:node_modules|\.git|\.jj|\.codegraph|bazel-[^/]+|docs|dist|test|tests|__tests__|testdata|fixtures|\.changes|session-front-door)(?:\/|$)|(?:\.test\.[^/]+|_test\.go)$/;
const actorOnly = /(?:^|\/)(?:agent-substrate|actor|actors)(?:[/.]|$)/;
const moduleVariable = /\bOMP_SESSION_STORAGE_MODULE\b/;
const moduleMode =
  /(?:\bOMP_SESSION_STORAGE\b|\bompsessions\.StorageVariable\b)["']?\s*(?:[=:,]\s*|[,\n]\s*["']?(?:value|Value)["']?\s*:\s*)["']?module["']?(?![\w-])/;
const namedValue =
  /\bOMP_SESSION_STORAGE["']?\s*,?\s*["']?(?:value|Value)["']?\s*:\s*["']?module\b/;

async function checkTree(root: string): Promise<string[]> {
  const offending: string[] = [];
  for await (const file of deploymentSource.scan({ cwd: root, dot: true })) {
    if (unrelated.test(file) || actorOnly.test(file)) continue;
    const body = await readFile(join(root, file), "utf8");
    if (moduleVariable.test(body) || moduleMode.test(body) || namedValue.test(body))
      offending.push(file);
  }
  return offending.sort();
}

test("pod and fan deployment sources do not select the actor storage module", async () => {
  const control = temp();
  await writeFile(
    join(control, "engineering-pod.yaml"),
    "env:\n  - name: OMP_SESSION_STORAGE\n    value: module\n"
  );
  await writeFile(
    join(control, "fan-launch.sh"),
    "export OMP_SESSION_STORAGE_MODULE=/opt/example.js\n"
  );
  await writeFile(
    join(control, "direct-pod.go"),
    'EnvVar{Name: "OMP_SESSION_STORAGE", Value: "sql"}\n'
  );
  await writeFile(
    join(control, "indirect-pod.go"),
    'EnvVar{Name: ompsessions.StorageVariable, Value: "module"}\n'
  );
  expect(await checkTree(control)).toEqual([
    "engineering-pod.yaml",
    "fan-launch.sh",
    "indirect-pod.go",
  ]);
  const root = resolve(import.meta.dir, "../../..");
  const baseline = await readFile(
    join(root, "packages/daemon/internal/ompsessions/ompsessions.go"),
    "utf8"
  );
  expect(baseline).toMatch(/\bStorageVariable\s*=\s*"OMP_SESSION_STORAGE"/);
  expect(await checkTree(root)).toEqual([]);
});
