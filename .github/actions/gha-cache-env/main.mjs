import { appendFileSync, mkdtempSync, writeFileSync } from "node:fs"
import { join } from "node:path"

// GitHub supplies the cache service variables to JavaScript actions, not run steps.
const { ACTIONS_RESULTS_URL, ACTIONS_RUNTIME_TOKEN, GITHUB_ENV, RUNNER_TEMP } = process.env
if (!ACTIONS_RESULTS_URL || !ACTIONS_RUNTIME_TOKEN) {
  console.log("::error::Buildx needs ACTIONS_RESULTS_URL and ACTIONS_RUNTIME_TOKEN to read the worker image cache")
  process.exit(1)
}
console.log(`::add-mask::${ACTIONS_RUNTIME_TOKEN}`)
// Bazel includes its client environment in uploaded build events. Pass only a path to Bazel.
const file = join(mkdtempSync(join(RUNNER_TEMP, "worker-image-cache-")), "env")
writeFileSync(file, `${ACTIONS_RESULTS_URL}\n${ACTIONS_RUNTIME_TOKEN}\n`, { flag: "wx", mode: 0o600 })
appendFileSync(GITHUB_ENV, `WORKER_IMAGE_CACHE_ENV=${file}\n`)
