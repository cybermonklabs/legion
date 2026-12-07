# The formal_models_deep filter's gate: what job formal-models-deep reads, every model's deep parts
# (the "Deep parts" of tests/models/fixture/README.md and of
# packages/envoy/internal/cipher/proxyrules/lean/README.md give their commands). The job runs on the
# daily schedule and on a deep dispatch, never on a change, so this gate selects no run of it; it
# holds the job's go commands, the deep fuzz run of FuzzAirlock and the outcomes step's build of
# spec-check, to the closures they compile.
job = "formal-models-deep"
simulate = "Hold the fixture's hold properties in the simulator at a new seed"
tlc = "Hold the fixture's hold properties in TLC"
fuzz = "Fuzz the comparison for 1800 seconds"
GATE = gate("formal_models_deep", job, runs=[model_outcomes_run(job)], exact=[
    pinned_step(job, fuzz, ".", "\n".join((
        'test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }',
        'echo "model airlock at $(git rev-parse HEAD): FuzzAirlock for 1800 s, from the committed seeds and the restored corpus"',
        "go -C packages/envoy test -run '^$' -fuzz '^FuzzAirlock$' -fuzztime 1800s ./internal/cipher/proxyrules",
    )), [(ENVOY, ["./internal/cipher/proxyrules"], "go test -fuzz of FuzzAirlock for its deep fuzz time", {})]),
], reads=reads(
    ("tests/models/fixture/**", f"{at(job, simulate)} and {at(job, tlc)} run Quint on the model"),
    (".github/scripts/quint-check.sh", f"{at(job, simulate)} and {at(job, tlc)} run it"),
    (f"{ENVOY}/internal/cipher/proxyrules/lean/**", f"{at(job, 'Build the airlock model')} builds the model with the "
                                                    f"toolchain its lean-toolchain names, which {at(job, 'elan-cache')} hashes"),
    (".github/actions/install-elan/**", at(job, "./.github/actions/install-elan")),
) + setup_go(job, f"{ENVOY}/go.mod")
  + install_model_tools(job, step="Install the pinned Quint and its evaluator, and for TLC the JRE and Apalache")
  + model_outcomes_reads(job))
