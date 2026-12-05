# The model manifest supplies the job's model inputs and Go test packages.
job = "formal-models"
manifest = "tests/models/manifest.json"
command = "tests/models/models.py"
models = targets(manifest, "models")
model_run = at(job, "Run the formal models")
fixture_run = at(job, "Run the fixture simulation as in a pod")


def tree_or_file(path):
    return f"{path}/**" if Path(path).is_dir() else path


GATE = gate("formal_models", job, runs=[
    script_run(command, "argv = ['go', 'test', '-json', '-count=1', '-run', pattern]",
               f"{model_run}; {fixture_run} uses the same command but skips the Go stage",
               test["module"], [test["package"]], env={"GOWORK": "off", "GOOS": "linux", "GOARCH": "arm64"})
    for model in models for test in model.get("go_tests", [])
], reads=reads(
    (manifest, f"{model_run} reads the model manifest"),
    (command, model_run),
    ("tests/models/models_test.py", at(job, "Test the models command")),
    (".github/actions/install-model-tools/**", at(job, "./.github/actions/install-model-tools")),
    (".github/actions/install-elan/**", at(job, "./.github/actions/install-elan")),
    (".github/scripts/edited-migrations-base.sh", f"{model_run} finds the router's base commit through it"),
    (".github/scripts/fetch-depth-if-shallow.sh", "`.github/scripts/edited-migrations-base.sh` uses it to fetch the base commit"),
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
)) + setup_go(job, f"{ENVOY}/go.mod") + go_test_events(job))
