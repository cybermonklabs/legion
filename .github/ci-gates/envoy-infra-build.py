# The envoy-infra module's format check, its vets as linux and as darwin compile it, its unit
# tests under the race detector and the paired proof of its quoted GCP test fixtures: the half of
# the old envoy-infra-go job a pull request runs (ci-job-envoy-infra-go.yaml's envoy-infra-build
# job).
QUOTED_PATH_STEP = "Prove quoted GCP test callers"
QUOTED_PATH_SCRIPT = f"{INFRA}/scripts/quoted-path-control.sh"
# The one go test line of the script, which every sample runs from the module: the head's samples
# as written, the base's with -overlay mapping gcp/data_disk_test.go and
# gcp/tailnet_service_test.go to their blobs at the base commit the script's table pins. Those
# blobs sit outside this tree and import nothing the package's head test build does not, so the
# head closure of ./gcp under -race is what every sample reads.
QUOTED_PATH_GO_TEST = 'go test "${overlay[@]}" -timeout=90s -json -p=1 -race -count=1 -v -run "$pattern" ./gcp'
GATE = gate("envoy_infra_build", "envoy-infra-build", runs=[
    step_run("envoy-infra-build", "Vet envoy-infra, its live-test tags included", "go vet -tags pulumilive,natslive ./...", INFRA, ["./..."],
             tags="pulumilive,natslive", mode="vet"),
    script_run(QUOTED_PATH_SCRIPT, QUOTED_PATH_GO_TEST, f"run by {at('envoy-infra-build', QUOTED_PATH_STEP)}", INFRA, ["./gcp"],
               race=True),
], exact=[
    # The module but the text checks, which the text-check job runs: the step runs
    # INFRA_RACE_UNIT_SCRIPT, which lists the packages, drops that one and runs go test -race
    # over the rest, and is pinned whole as the other two lanes' plain steps are; the script's
    # pattern is held to INFRA_PLAIN_PATTERN above. The vet step above still compiles the text
    # checks, and must: vetting them keeps them compiling, and a vet run reads none of the
    # files a test of theirs reads.
    pinned_step("envoy-infra-build", INFRA_PLAIN_STEP, INFRA, INFRA_PLAIN_SCRIPT, [
        (INFRA, packages_kept(INFRA, INFRA_PLAIN_PATTERN),
         f"{INFRA_RACE_UNIT_SCRIPT}'s go test -count=1 -race over the packages its EXCLUDE keeps",
         {"race": True}),
    ]),
    darwin_vet("envoy-infra-build", INFRA_DARWIN_VET, INFRA),
], reads=reads(
    (f"{INFRA}/**", f"{at('envoy-infra-build', 'Check Go formatting')}: gofmt -l . in packages/envoy/infra reads every .go file under it"),
    (QUOTED_PATH_SCRIPT, f"{at('envoy-infra-build', QUOTED_PATH_STEP)} runs it"),
    (f"{INFRA}/scripts/quoted-path-control.tsv", f"{QUOTED_PATH_SCRIPT}, which {at('envoy-infra-build', QUOTED_PATH_STEP)} runs, "
                                                 "reads its frozen table from it"),
    (f"{INFRA}/scripts/quoted-path-control.jq", f"{QUOTED_PATH_SCRIPT}, which {at('envoy-infra-build', QUOTED_PATH_STEP)} runs, "
                                                "reads each sample with it"),
    (FETCH_DEPTH_IF_SHALLOW, f"{QUOTED_PATH_SCRIPT}, which {at('envoy-infra-build', QUOTED_PATH_STEP)} runs, fetches the "
                             "pinned base commit through it"),
) + setup_go("envoy-infra-build", f"{INFRA}/go.mod") + darwin_vet_reads("envoy-infra-build", INFRA_DARWIN_VET, INFRA)
  + install_gotestsum("envoy-infra-build") + go_test_events("envoy-infra-build"))
