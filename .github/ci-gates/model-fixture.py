# The model_fixture filter's gate: what job model-fixture reads, the fast check of the fixture
# Quint model (tests/models/fixture/README.md gives its commands). Its Quint steps read the model's
# directory, its planted fault among it, and the script each of them calls,
# .github/scripts/quint-check.sh; its go commands are the replay test of the code path the model's
# README names, packages/envoy/modelreplay/fixturelock, and the outcomes step's build of spec-check.
job = "model-fixture"
replay = "Hold the Go lock to the fixture model"
GATE = gate("model_fixture", job, runs=[model_outcomes_run(job)], exact=[
    pinned_step(job, replay, ".",
                "go -C packages/envoy test -count=1 -run '^TestTheLockAgreesWithTheFixtureModel$' -v ./modelreplay/fixturelock",
                [(ENVOY, ["./modelreplay/fixturelock"], "go test -run of the replay of the fixture model's traces", {})]),
], reads=reads(
    ("tests/models/fixture/**", f"{at(job, 'Typecheck the fixture model')} and each check after it run Quint on the "
                                f"model, and {at(job, 'Catch the planted fault acquire-without-guard')} applies its fault"),
    (".github/scripts/quint-check.sh", f"{at(job, 'Typecheck the fixture model')} and each Quint check after it run "
                                       "it, so a change to it runs the checks that call it"),
) + setup_go(job, f"{ENVOY}/go.mod")
  + install_model_tools(job, step="Install the pinned Quint, its evaluator, the JRE and Apalache")
  + model_outcomes_reads(job))
