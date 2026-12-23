import { join } from "node:path";

// Scratch proof only: preload this file in the first reader, never in the wrapper.
if (process.env.ROUTE_CAP_PROOF_KILL === "1") {
  console.error(`signal control: today-chunks sends itself SIGKILL (Bun ${Bun.version})`);
  process.kill(process.pid, "SIGKILL");
  throw new Error("SIGKILL did not terminate today-chunks");
}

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
for (const script of ["today-chunks", "bundle-budget"]) {
  const kill = script === "today-chunks";
  const { exitCode, signalCode } = Bun.spawnSync(
    [
      process.execPath,
      ...(kill ? ["--preload", import.meta.path] : []),
      `web/scripts/${script}.ts`,
      dist,
    ],
    {
      ...(kill ? { env: { ...process.env, ROUTE_CAP_PROOF_KILL: "1" } } : {}),
      stdout: "inherit",
      stderr: "inherit",
    }
  );
  if (kill && (exitCode !== null || signalCode !== "SIGKILL")) {
    throw new Error(`signal control did not fire: exit=${exitCode}, signal=${signalCode}`);
  }
  console.log(`${script} exit=${exitCode}${kill ? ` signal=${signalCode}` : ""}`);
  if (exitCode !== 0) status = exitCode ?? 1;
}
process.exit(status);
