import { join } from "node:path";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST } = process.env;
if (!TEST_SRCDIR || !BUN_RUNNER_RUNFILE_ONLY_WEB_DIST) {
  throw new Error("route_budget_test requires the production build in its Bazel runfiles");
}
const dist = join(TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST);
const manifest = Bun.file(join(dist, ".vite", "manifest.json"));
console.log(
  `manifest sha256=${new Bun.CryptoHasher("sha256").update(await manifest.bytes()).digest("hex")}`
);

let status = 0;
for (const script of ["check-built-colours", "today-chunks", "bundle-budget"]) {
  const { exitCode } = Bun.spawnSync([process.execPath, `web/scripts/${script}.ts`, dist], {
    stdout: "inherit",
    stderr: "inherit",
  });
  console.log(`${script} exit=${exitCode}`);
  if (exitCode !== 0) status = exitCode ?? 1;
}
process.exit(status);
