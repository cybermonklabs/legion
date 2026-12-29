# Merger role routing

The role probe starts a fresh Oh My Pi turn with Legion’s built-in merger prompt and the repository’s merger instructions.
Fixture tools supply GitHub checks and rules, Dispatch issue comments, and Envoy’s train role.
The probe scores the recorded calls, including when the merger must leave a continuous integration (CI) result with the bot or write a failure note on the issue.

Run from the repository root with Python 3, Git and an installed `omp` binary.
Set `MERGER_PROBE_MODEL_TOKEN_COMMAND` to the absolute path of an executable that provides the model credential.
Set `OPENAI_BASE_URL` for an `openai/<id>` model or `ANTHROPIC_BASE_URL` for an `anthropic/<id>` model.
For example, with the corresponding environment already set, run:

```sh
python3 -B scripts/e2e/merger-role/probe.py all \
  --worktree "$PWD" --rev HEAD --model "$MODEL" \
  --omp "$(command -v omp)" --out "$(mktemp -d)"
```

Replace `all` with `cutover-timeout` to drive a clean 20-minute timeout.
The cases for a 60-minute timeout, a failed rerun and a timeout with an earlier failed build action or target must each produce a failure note.
The output directory keeps the loaded role, the fixture, the tool calls and the verdict for each turn.

Run the scorer’s unit tests independently with:

```sh
python3 -B -m unittest discover -s scripts/e2e/merger-role -p test_probe.py
```
