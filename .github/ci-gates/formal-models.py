# The model manifest supplies the job's model inputs and Go test packages.
import runpy

job = "formal-models"
command = "tests/models/models.py"
models = targets(MODELS_MANIFEST, "models")
model_run = at(job, "Run the formal models")
fixture_run = at(job, "Run the fixture simulation as in a pod")
nats_start = "Start the pinned NATS server"
nats_wait = "Wait for the pinned NATS server"
replacements_of = runpy.run_path(command)["go_module_replacements"]
modules = sorted({test["module"] for model in models for test in model.get("go_tests", [])})

# `go run module@version` builds an external package, independent of this tree's Go sources.
# Pin the start and wait scripts without a local Go closure. The daemon module file supplies the version.
nats_start_script = """\
module=github.com/nats-io/nats-server/v2
module_json=$(go mod edit -json packages/daemon/go.mod)
version=$(jq -er --arg module "$module" '.Require[] | select(.Path == $module) | .Version' <<< "$module_json")
nohup go run "$module@$version" -a 127.0.0.1 -js -p 14222 -m 18222 -sd "$RUNNER_TEMP/nats" </dev/null > "$RUNNER_TEMP/nats.log" 2>&1 &
printf '%s\\n' "$!" > "$RUNNER_TEMP/nats.pid"
"""
nats_wait_script = """\
pid=$(<"$RUNNER_TEMP/nats.pid")
for ((attempt = 0; attempt < 120; attempt++)); do
  if curl --fail --silent --max-time 1 http://127.0.0.1:18222/healthz >/dev/null; then
    exit 0
  fi
  kill -0 "$pid" 2>/dev/null || break
  sleep 1
done
cat "$RUNNER_TEMP/nats.log"
echo "::error::The pinned NATS server did not become ready"
exit 1"""


def tree_or_file(path):
    return f"{path}/**" if Path(path).is_dir() else path


GATE = gate("formal_models", job, runs=[
    script_run(command, "argv = ['go', 'test', '-json', '-count=1', '-run', pattern]",
               f"{model_run}; {fixture_run} uses the same command but skips the Go stage",
               test["module"], [test["package"]], env={"GOWORK": "off", "GOOS": "linux", "GOARCH": "arm64"})
    for model in models for test in model.get("go_tests", [])
], exact=[
    pinned_step(job, nats_start, ".", nats_start_script, []),
    pinned_step(job, nats_wait, ".", nats_wait_script, []),
], reads=reads(
    (MODELS_MANIFEST, f"{model_run} reads the model manifest"),
    (command, model_run),
    ("tests/models/models_test.py", at(job, "Test the models command")),
    (".github/actions/install-model-tools/**", at(job, "./.github/actions/install-model-tools")),
    (".github/actions/install-elan/**", at(job, "./.github/actions/install-elan")),
    (".github/scripts/edited-migrations-base.sh", f"{model_run} finds the router's base commit through it"),
    (".github/scripts/fetch-depth-if-shallow.sh", "`.github/scripts/edited-migrations-base.sh` uses it to fetch the base commit"),
    (f"{DAEMON}/go.mod", f"{at(job, nats_start)} reads the nats-server version"),
    (".github/workflows/formal-models-deep.yaml", "the scheduled caller selects this job's deeper bounds"),
    (".github/ci-tools.yaml",
     "`.github/actions/install-model-tools/install.sh#ci_tools_fetch` reads the pinned model tool rows; "
     "`.github/actions/install-elan/install.sh#ci_tools_fetch` reads elan or elan-aarch64"),
    (".github/scripts/ci-tools.sh",
     "`.github/actions/install-model-tools/install.sh#ci_tools_fetch` uses the shared fetch helper; "
     "`.github/actions/install-elan/install.sh#source` sources it to fetch the pinned elan tarball"),
    (f"{ENVOY}/internal/cipher/proxyrules/lean/lean-toolchain",
     f"{at(job, 'elan-cache')}: the cache key hashes the Lean toolchain pin"),
) + reads(*(
    (tree_or_file(path), f"{model_run} reads model {model['id']}'s {kind} from the manifest")
    for model in models
    for kind, paths in (
        ("directory", [model["dir"]]),
        ("modelled code", model["code"]),
        ("fault patch", [fault["patch"] for fault in model["faults"]]),
        ("input", [item["path"] for item in model["inputs"]]),
        ("axioms script", [model["lean"]["axioms_script"]] if model["kind"] == "lean" else []),
    )
    for path in paths
)) + reads(*(
    (f"{path}/**", f"{model_run} copies {module}'s local Go replacement")
    for module in modules for path in sorted(replacements_of(Path.cwd(), module))
)) + service_settings_reads(job)
   + setup_go(job, f"{DAEMON}/go.mod") + go_test_events(job))
