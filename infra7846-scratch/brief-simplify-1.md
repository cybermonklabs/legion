# Simplify pass, part 1: `step-limits.py`, `workflow_paths.py` and their tests and gates

Three reviewers read the whole change. Their reports are at `agent://SimplifyReuse`, `agent://SimplifyQuality` and `agent://SimplifyEfficiency`; this brief lists what to apply in part 1. Each item names the reviewer's numbering (R = reuse, Q = quality, E = efficiency): read the item there for its lines and evidence, check it against the code (a reviewer can be wrong: skip an item you find false, and say so), and apply it.

Files in scope: `.github/scripts/step-limits.py`, `.github/scripts/step-limits.test.sh`, `.github/scripts/workflow_paths.py`, `.github/scripts/test-lib.sh` (only to add `has_text`), `.github/ci-gates/test.step_limits_test.py`, the fixtures under `.github/scripts/testdata/step-limits/` where a case needs one.

The 7-day reading runs from a frozen copy of an earlier `step-limits.py` into `$TMPDIR/step-limits-2026-12-04T17:00:00Z`: do not change `read`'s request keys, its cache file names or its journal and state layout, because `limits` must read that cache. Never write into it.

## Defects to fix

1. Q1: a step whose fetch calls sit in a heredoc body that feeds an interpreter (`python3 <<'PY'` in `check-ci-images.sh`) is classed `work`. Read such bodies (an interpreter heredoc), keep skipping data heredocs (`cat <<EOF`). Show `list` classes `ci-job-ci-images.yaml`'s `check-ci-images.sh package` step `in` afterwards, with a case.
2. Q2/R6: `check` treats a step with no `timeout-minutes` as having no limit even when it runs a bounded command; `list` may keep printing the bound. Case.
3. Q3: `e2e.yaml`'s legs come from `e2e-scripts.json` through the same transform as `select-e2e-proofs.sh` (apt joined with spaces, `proof` the script's name without `.sh`), and the leg filter evaluates a step's `if:` with `&&`, `!=`, `==` and `contains(matrix.<k>, '<s>')`. Case on the real `e2e.yaml`: the `Install tmux` step's smallest applicable job limit is that of the tmux legs.
4. Q8/E4: the unmatched check and the `# unmatched` notes read every pool, the 30-day pools included; a step whose only records are unmatched gets an `unmatched` row and exit 1. Case.
5. Q9 and D1: `BOUNDS` rows for every step that calls `ci_tools_curl`'s ladder through `ci_tools_fetch` (each `install-*` action, `install-elan` and `install-model-tools` through their `install.sh`, `ci-tools-proof.sh stage`, `setup-bun`'s npm fallback): for each fetch the step makes, the ladder of each source it can try, 130 s of new attempts plus one last attempt of the row's `max_time` in `.github/ci-tools.yaml` (as the `install-omp` row is sized), case "other work". Read each action to count its fetches and sources. Where a step's primary is an action with its own retry (`setup-bun`'s `oven-sh/setup-bun`: 3 attempts, random 10-20 s waits, a 3-minute idle per attempt), add that bound too and say how you sized it. Add `match_bound` patterns for them. The `install-zsh` and `install-tmux` rows stay as W7 set them.
6. E3: `bounded_limit`'s smaller-bounds search keeps a second attempt: a minimum per row (90 s for `install-frozen-bun.sh`'s B, the proved bound; for a ladder row, one attempt's `--max-time` plus a second attempt) below which the step is named for the architect instead. Case.
7. E5: keep every continue-on-error success sample and sort once in `longest`, reading logs longest first and stopping at the first kept sample, so the number of log reads does not grow. Case.
8. Q16: `ActionsReader.rest`'s reason for a 200 that is no JSON.
9. Q17: `classify_fetch_line` classes a clone local only by its source operand (the first positional operand after `clone`, option values skipped). Case: `git clone "$remote" /tmp/dir` is a network read.
10. Q18: `retries` scans the non-test `.sh`, `.bash` and `.py` files under `.github/actions` as it does `.github/scripts`.
11. Q19/R7/R16: the heredoc start does not match a here-string (`<<<`) or a `<<NAME` inside quotes; one regex, shared by `workflow_paths.py` and `step-limits.py`. Case.
12. R11: `_parse_int` returns `None` for a value of 0 or less.
13. Q20/R2: the weak assertions: "names Pull test container images of job $job" matches the FAIL line of the pull step itself; "classes as lockfile-only" matches the class column; "fails on crane blob" / "oras pull" match `^FAIL:unmapped`; "check-pr-text.sh sources gh-read.sh" tests what its title says or is retitled; add a `fetches` run on the working tree asserting no `FAIL:unmapped`. Keep the bounded-formula cases that pass explicit numbers (180, 2 × 22, 90): they test the formula on purpose.
14. Q6/R1/E8: `test.step_limits_test.py` names `.github/workflows/**`, `.github/actions/**`, `.github/e2e-scripts.json` and the scripts the real-tree rows read (`ci-tools-proof.sh`, `release-push.sh`, `check-pr-text.sh`, `.github/ci-tools.yaml`), each with its reason.

## Simplifications that keep behaviour

- R18/Q/E6: `NETWORK_CLIENTS_RE` built from `NETWORK_CLIENTS`.
- The dead code Q and E list in `step-limits.py`: the unused `scalar` import, `StepRecord.reached_scripts` and `_classify_local_action`'s unread third return, the unreachable `actions/cache/save` write row and the always-true `ACTION_SELF_RETRIES` test, the `CI_TOOLS_PROOF_FULL_LADDER` row, `_WRAPPED_EXPR_RE` and `_MATRIX_FIELD_RE` duplicates, `_compile_jobs`' copy of `_continues_on_error`, `STEP_KINDS` as a dict, the redundant `NETWORK_CLIENTS_RE.search`, the `gh_read\(\)` alternative, the constant `TEST_COMMAND_RE.search("docker pull …")`, `find_reached_scripts`' never-passed `file_ext` branch.
- R14: `expand_reached_scripts` calls `find_reached_scripts`; E16: test the suffix before reading, resolve the root once, use `script_acq` in `_classify_local_action`.
- R17: `_fold` → `workflow_paths.one_line`. R20: one helper for the `action.yml`/`action.yaml` lookup.
- R25: `has_text` into `test-lib.sh` beside `contains`, used by `step-limits.test.sh` (leave the other two harnesses' copies, which are outside this change).
- Plan vocabulary in shipped text: "(D11)", "W5-W8", "INFRA-7846 …" reasons in `ALIASES` → name the rule itself ("no job's limit rises"), and cite the dispatch comment once where a source is needed (dispatch://INFRA-7846/comment/76a6c445-1d5e-44ad-8ed5-eba2c07d3b27).
- E11-E15: `_Pool.visit` creates a `_Samples` only on a miss; `orphans` only for the 7-day pool; `_in_spans` through a set of covered lines; read and compose each YAML file once in `fetches`, `bun-installs` and `retries`; `repository_scripts` and the reach closure computed once in `bun-installs`.
- E18: the repeated `limits_of` runs and caches in `step-limits.test.sh` reused, `calc` batched (a few seconds; apply if simple).

Not to apply: R15 (one reach engine for `check-workflow-files.sh` too: it widens rule 6, not behaviour-neutral) and E17 (blob text cache): list them in your report as reported, not applied.

## Acceptance

- `.github/scripts/step-limits.test.sh` passes, each new case among its `case:` lines; `.github/scripts/workflow_paths.test.sh` and `.github/scripts/check-workflow-files.test.sh` pass.
- `python3 .github/scripts/step-limits.py list`, `check`, `fetches`, `bun-installs`, `retries`, `pairs` run at the working tree; paste each last line, and the `list` line of the `check-ci-images.sh package` step and of `e2e.yaml`'s `Install tmux` step.
- The shared context's checks pass.
- A report of each item applied, skipped (with the reason) or reported.
