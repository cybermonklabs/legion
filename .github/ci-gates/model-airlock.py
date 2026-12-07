# The model_airlock filter's gate: what job model-airlock reads, the fast check of the Lean model of
# the airlock (packages/envoy/internal/cipher/proxyrules/lean/README.md gives its commands). Its
# Lean steps read the model's directory, the axioms script and the mutants; its go commands are the
# comparison of the code paths the model's README names, airlock.go and internal/fold, which the
# proxyrules package's test closure holds, and the outcomes step's build of spec-check.
job = "model-airlock"
model = f"{ENVOY}/internal/cipher/proxyrules/lean"
comparison = "go -C packages/envoy test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' ./internal/cipher/proxyrules"
guard = 'test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }'
go_mutants = guard + r"""
failed=0
for patch in packages/envoy/internal/cipher/proxyrules/testdata/mutants/*.patch; do
  name=$(basename "$patch" .patch)
  case $(sed -n 's/^# caught-by: //p' "$patch") in
    comparison) ;;
    "lake build Airlock."*) continue ;;
    *) echo "::error::$name: its patch has no '# caught-by: lake build Airlock.<theorem>' or '# caught-by: comparison' line"; failed=1; continue ;;
  esac
  start=$SECONDS
  git apply "$patch"
  trap 'git apply -R "$patch"' EXIT
  go -C packages/envoy test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' ./internal/cipher/proxyrules > "$RUNNER_TEMP/$name.log" 2>&1 && passed=yes || passed=
  git apply -R "$patch"
  trap - EXIT
  failing=$(sed -n 's/^--- FAIL: \(FuzzAirlock\|TestModelAgreesOnHostShapes\|TestTheModelRefusesAHostlessEntry\) .*/\1/p' "$RUNNER_TEMP/$name.log" | sort -u | paste -sd ' ')
  if [[ -z $passed && -n $failing ]]; then
    echo "$name: caught by the comparison, $failing failed ($((SECONDS - start)) s)"
  else
    echo "::error::$name: not caught by the comparison; go test ${passed:+passed}${passed:-failed with no test of the comparison failing}: $(tail -n 3 "$RUNNER_TEMP/$name.log" | tr '\n' ' ') ($((SECONDS - start)) s)"
    failed=1
  fi
done
exit "$failed"
"""
proxyrules = (ENVOY, ["./internal/cipher/proxyrules"])
GATE = gate("model_airlock", job, runs=[model_outcomes_run(job)], exact=[
    pinned_step(job, "Compare the Go airlock with the model", ".", f"{guard}\n{comparison}",
                [(*proxyrules, "go test -run of the three tests that compare the Go airlock with the model", {})]),
    pinned_step(job, "Fuzz the comparison for two minutes", ".",
                f"{guard}\ngo -C packages/envoy test -run '^$' -fuzz '^FuzzAirlock$' -fuzztime 120s ./internal/cipher/proxyrules",
                [(*proxyrules, "go test -fuzz of FuzzAirlock", {})]),
    pinned_step(job, "Catch each Go mutant with the comparison", ".", go_mutants,
                [(*proxyrules, "go test -run of the comparison with each Go mutant applied", {})]),
], reads=reads(
    (f"{model}/**", f"{at(job, 'Build the airlock model')} builds the model with the toolchain its lean-toolchain "
                    f"names, which {at(job, 'elan-cache')} hashes"),
    (f"{ENVOY}/scripts/airlock-lean-axioms.sh", at(job, "Hold the theorems to Lean's three axioms")),
    (f"{ENVOY}/internal/cipher/proxyrules/testdata/mutants/**",
     f"{at(job, 'Catch each Go mutant with the comparison')} and {at(job, 'Catch each Lean mutant with lake build')} "
     f"apply each patch"),
    (".github/actions/install-elan/**", at(job, "./.github/actions/install-elan")),
    (".github/ci-tools.yaml", "`.github/actions/install-elan/install.sh#ci_tools_fetch` installs the tarball of the elan row, or "
                              "of elan-aarch64 on an arm64 runner"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-elan/install.sh#source` sources it, and ci_tools_fetch "
                                    "reads that row's two sources"),
) + setup_go(job, f"{ENVOY}/go.mod") + model_outcomes_reads(job))
