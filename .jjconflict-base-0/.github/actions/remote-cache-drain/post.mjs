// At the job's end: wait a bounded time for the uploads the job's bazel-remote has queued, and
// print the job's remote cache hits (../setup-bazel/remote-cache.sh drain). The drain succeeds at
// its bound and with no bazel-remote, so this step fails only when the drain cannot start or is
// called wrongly.
import { spawnSync } from "node:child_process";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const helper = join(here, "..", "setup-bazel", "remote-cache.sh");
const drain = spawnSync("bash", [helper, "drain"], { stdio: "inherit" });
if (drain.error) {
  console.error(`::error::remote cache drain did not start: ${drain.error.message}`);
  process.exitCode = 1;
} else {
  process.exitCode = drain.status ?? 1;
}
