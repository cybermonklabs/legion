import { appendFileSync } from "node:fs"

// GitHub supplies the cache service variables to JavaScript actions, not run steps.
const { ACTIONS_RESULTS_URL, ACTIONS_RUNTIME_TOKEN, GITHUB_ENV } = process.env
if (!ACTIONS_RESULTS_URL || !ACTIONS_RUNTIME_TOKEN) {
  console.log("::error::Buildx needs ACTIONS_RESULTS_URL and ACTIONS_RUNTIME_TOKEN to read the worker image cache")
  process.exit(1)
}
console.log(`::add-mask::${ACTIONS_RUNTIME_TOKEN}`)
appendFileSync(GITHUB_ENV, `ACTIONS_RESULTS_URL=${ACTIONS_RESULTS_URL}\nACTIONS_RUNTIME_TOKEN=${ACTIONS_RUNTIME_TOKEN}\n`)
