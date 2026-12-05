# Three red jobs of CI at head f71ee8fe (run 47531117051), fixed at their cause

Pull request cybermonklabs/legion#7157 (INFRA-7846). Each failure below is this change's. Fix each at its cause; weaken no check. The logs are under `/legion/scratch/tmp/ci-f71.Fysv78/` (`<job id>.log`).

## 1. `lint / lint`, step "Check every Bun install reads .bun-version" (job 145711895668)

`.github/scripts/check-bun-version.sh` walks the whole tree (`walk()`, skipping `SKIP_DIRS`) and refuses a direct `oven-sh/setup-bun` call. It now finds one in a captured fixture: `.github/scripts/testdata/step-limits/heads/f8b63c4310df60a77c2e707868c0753ba52c17a5/.github/actions/setup-bun/action.yml:103: oven-sh/setup-bun@… is called directly`. That file is a verbatim copy of a past revision that `step-limits.test.sh` reads, never a workflow or action a job runs.

Fix: the check reads no file under a test-data directory. Read how `SKIP_DIRS` is built and how the other checks of this repository leave fixtures out (for example `.github/scripts/workflow_paths.py#_SKIP_SCRIPT_DIRS`, `testdata` among them); skip a directory named `testdata` (and say why in the comment beside `SKIP_DIRS`). Add a case to `.github/scripts/check-bun-version.test.sh` (if it exists; else the harness that covers `check-bun-version.sh`): a direct `oven-sh/setup-bun` call under a `testdata/` directory passes, and the same call in a real `.github/actions/<name>/action.yml` still fails. Then run the check on the working tree: `.github/scripts/check-bun-version.sh` exits 0.

Lint's step 42 "Keep the bun test reports" failed only because no report was written after step 3 failed; confirm that from the log (its `if:` and the upload's `if-no-files-found`), and change nothing there if so.

## 2. `test / test`, harness `.github/scripts/ci-router-outputs.test.sh` (job 145711895713)

Its case "a generation step that starts before the base step is handed no merge base" (around line 812) holds a literal copy of `ci.yaml#changes`'s step "Find the commit this run's change is measured against" with `timeout-minutes: 3` and no `env:`. This change made that step `timeout-minutes: 2` with `env: STEP_TIMEOUT_MINUTES: 2`, so `copy_with` finds the text 0 times and the harness exits 1.

Fix: the case reads the step's text from `ci.yaml` itself (from its `# why: .github/ci-notes/ci.md#the-commit-a-change-is-measured-against` line to the line before the next step at the same indent), so a later limit change does not break it; keep the case's meaning (the base step moved after the generation step hands the generation no base). If the harness has other literal copies of `ci.yaml` steps whose `timeout-minutes` this change moved, treat them the same way. Run `.github/scripts/ci-router-outputs.test.sh` whole: exit 0.

## 3. `tool-fallback / tool-fallback`, step "Read what the stand-in curl measured of every fetch" (job 145714816069)

`.github/scripts/ci-tools-proof.sh`'s stand-in curl (`write_stand_in`, around line 898-1013) logs, per fetch, `seconds= decision= host= exit= full-ladder=`, with `exit` the real curl's exit status, and `ladder-report` (around line 1680-1760) fails a fetch that was `shortened` and exited 0 as "shortened and then served the bytes". That held while `ci_tools_curl` ran `curl -f`, which exits 22 on an HTTP error. This change removed `--fail` (R1: a 4xx is one request); `ci_tools_curl` now reads `%{http_code}` from `-w` and returns 22 itself, so the real curl exits 0 on the 4xx answer an arranged refusal gets. At f71ee8fe four shortened fetches to `127.0.0.1` exited 0 this way (`127.0.0.1: shortened, curl exit 0`), where main's scheduled run 47447270607 (job 145448802317) logged the same fetches `shortened, curl exit 22`.

Fix: the stand-in records the HTTP status of the final answer as a field of its own (for example `http=<code>`, `000` where curl got none), read without changing what the caller's curl prints to stdout or stderr (the probe verb parses those), for example by appending `--dump-header <file of its own>` after the caller's arguments only where the caller passed none, or by another way you check works with each caller (`ci_tools_curl`, `ci_tools__curl_held`, the probe); `ladder-report` reads a shortened fetch as served only when curl exited 0 and the status is 2xx (or 3xx where the caller follows none, if that is what served means for `ci_tools__curl_held`; decide from the code and say why). Update the line format's comment, `ladder-report`'s regex and its message, and `.github/scripts/ci-tools-proof.test.sh`: a case where a shortened fetch gets a 404 with curl exit 0 is a refusal, and a case where a shortened fetch gets a 200 still fails as served. Keep the rig's other rules as they are.

## Scope and checks

Files in scope: the three scripts and their harnesses, their gates under `.github/ci-gates/` if a new fixture needs naming. Do not touch `.github/workflows/browser-image.yaml`, `.github/docker/**` or `.github/ci-images.yaml` (the browser image's recipe; the implementer moves its row separately).

Run by name, with `PATH=/usr/local/bin:/usr/bin:$PATH`: `.github/scripts/check-bun-version.sh`, its harness, `.github/scripts/ci-router-outputs.test.sh`, `.github/scripts/ci-tools-proof.test.sh`, `.github/scripts/ci-tools.test.sh`, `uvx --from shellcheck-py@0.11.0.1 shellcheck --severity=warning` on each shell file you changed, `python3 .github/scripts/ci_citations.py`, `.github/scripts/check-workflow-files.sh`, `.github/scripts/check-ci-filters.sh`. Report each command's last line, and each fix with the line it changed.
