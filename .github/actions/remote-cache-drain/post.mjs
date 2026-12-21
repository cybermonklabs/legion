// At the job's end: wait a bounded time for the uploads the job's bazel-remote has queued, and
// print the job's remote cache hits (../setup-bazel/remote-cache.sh drain). The runner gives a
// JavaScript action's post step no shell template, so this step runs the drain under t-bash's
// text from ci-log-templates.txt, as a run: step with shell: bash runs. The drain succeeds at its
// bound and with no bazel-remote, so this step fails only when the drain cannot start or is
// called wrongly.
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const scripts = join(here, "..", "..", "scripts");
const helper = join(here, "..", "setup-bazel", "remote-cache.sh");

// This step's own error is outside any stop-commands block, so the writer escapes it.
function fail(error) {
  const message = `remote cache drain did not start: ${error.message ?? error}`;
  const writer = spawnSync("/bin/sh", [join(scripts, "ci-log-command"), "error"], {
    input: message,
    stdio: ["pipe", "inherit", "inherit"],
  });
  if (writer.status !== 0) {
    // JSON puts the message on one line that starts with a quote; the runner reads ##[ anywhere.
    console.error(JSON.stringify(message).replaceAll("[", "\\u005b"));
  }
  process.exitCode = 1;
}

try {
  // The runner splits a template at its first space and .NET splits the rest at spaces outside
  // double quotes, which for t-bash's form gives SHELL, -OPTIONS, PRELUDE and the script.
  const template = /^t-bash (\S+) (-\w+) "([^"\n]*)" \{0\}$/m.exec(
    readFileSync(join(scripts, "ci-log-templates.txt"), "utf8")
  );
  if (!template)
    throw new Error('ci-log-templates.txt has no line t-bash SHELL -OPTIONS "PRELUDE" {0}');
  const script = join(mkdtempSync(join(process.env.RUNNER_TEMP, "remote-cache-drain-")), "post.sh");
  writeFileSync(script, `#!/bin/bash\nexec bash '${helper.replaceAll("'", "'\\''")}' drain\n`, {
    mode: 0o600,
  });
  const drain = spawnSync(template[1], [template[2], template[3], script], { stdio: "inherit" });
  if (drain.error) throw drain.error;
  process.exitCode = drain.status ?? 1;
} catch (error) {
  fail(error);
}
