# The listener image this job builds and smokes is built from the repository root, so every
# file packages/envoy/docker/Dockerfile copies into that context is a file this job reads:
# each one below names the COPY line that reads it. Only those the job's go commands do not
# already reach are named, which is what keeps this list short - the module files, the whole
# of packages/envoy/internal and the RDS bundle are reads of the smoke and live tests
# themselves. check-image-trigger-paths.sh holds the filter to the image's inputs from the
# other side, proving the list complete; this gate proves no pattern of the filter is idle.
TEST_COMPILE_STEP = "Compile the smoke and live test binaries beside the image build"
TEST_COMPILE_SCRIPT = """\
lock="$RUNNER_TEMP/test-compile.lock"
log="$RUNNER_TEMP/test-compile.log"
status_file="$RUNNER_TEMP/test-compile.status"
exec 9>"$lock"
flock 9
# shellcheck disable=SC2016 # $1 is the inner bash's argument, expanded there
nohup bash -c '
  status=0
  (cd packages/envoy && go test -c -o /dev/null -tags smoke ./internal/smoke/) || status=$?
  (cd packages/envoy/infra && go test -c -o /dev/null -tags pulumilive ./host/) || status=$?
  printf "%s\\n" "$status" > "$1"
' _ "$status_file" </dev/null >"$log" 2>&1 9>&9 &"""
GATE = gate("envoy_smoke", "envoy-smoke", runs=[
    step_run("envoy-smoke", "Container smoke test (testcontainers)",
             "go test -tags smoke -v -timeout 5m ./internal/smoke/",
             ENVOY, ["./internal/smoke/"], tags="smoke"),
    step_run("envoy-smoke", "Live tests of envoy-infra's host:Listener",
             "go test -tags pulumilive -v -timeout 15m ./host/",
             INFRA, ["./host/"], tags="pulumilive"),
], exact=[
    pinned_step("envoy-smoke", TEST_COMPILE_STEP, ".", TEST_COMPILE_SCRIPT, [
        (ENVOY, ["./internal/smoke/"], "go test -c -o /dev/null -tags smoke ./internal/smoke/",
         {"tags": "smoke", "mode": "test"}),
        (INFRA, ["./host/"], "go test -c -o /dev/null -tags pulumilive ./host/",
         {"tags": "pulumilive", "mode": "test"}),
    ]),
    pinned_step("envoy-smoke", SCHEMA_STEP, INFRA, SCHEMA_SCRIPT, [
        (INFRA, ["./cmd/pulumi-resource-envoy-infra"], "go build ./cmd/pulumi-resource-envoy-infra", {"mode": "build"}),
    ]),
], reads=reads(
    (".github/actions/pull-test-images/**", at("envoy-smoke", "Pull test container images")),
    (f"{ENVOY}/internal/testnats/nats.go", f"{at('envoy-smoke', 'Pull test container images')}: const HubImage"),
    (".github/actions/install-pulumi/**", at("envoy-smoke", "./.github/actions/install-pulumi")),
    (".github/actions/install-docker-plugin/**",
     at("envoy-smoke", "Download the docker provider plugin the live tests install")),
    (".github/ci-tools.yaml", "`.github/actions/install-pulumi/action.yml#ci_tools_fetch pulumi-cli` installs the pulumi-cli row's "
                              "tarball, and `.github/actions/install-docker-plugin/action.yml#ci_tools_fetch pulumi-docker` downloads the "
                              "pulumi-docker row's"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-pulumi/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` and "
                                    "`.github/actions/install-docker-plugin/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` source it, and "
                                    "ci_tools_fetch reads each row's two sources"),
    (".github/scripts/repo-paths.sh",
     f"{at('envoy-smoke', SCHEMA_STEP)}: it derives the download URL the build stamps in"),
    (".github/scripts/disk_watch.py",
     f"{at('envoy-smoke', 'Start the machine watch over the live tests')} and "
     f"{at('envoy-smoke', 'Report what the live tests ran on')} run it"),
    (f"{ENVOY}/docker/Dockerfile", f"{at('envoy-smoke', SMOKE_IMAGE_STEP)} builds it (its `file:`), and "
                                   f"{at('envoy-smoke', BASE_IMAGES_STEP)} reads its FROM lines"),
    (".dockerignore", f"{at('envoy-smoke', SMOKE_IMAGE_STEP)} builds with `context: .`, so the root .dockerignore "
                      "decides which of the files below reach any COPY of that Dockerfile"),
    (".bun-version", "`packages/envoy/docker/Dockerfile#COPY .bun-version .bun-version`, and the RUN right after it holds the bun-deps stage's own Bun to it"),
    ("package.json", "`packages/envoy/docker/Dockerfile#COPY package.json bun.lock ./`"),
    ("bun.lock", "`packages/envoy/docker/Dockerfile#COPY package.json bun.lock ./`"),
    ("patches/**", "`packages/envoy/docker/Dockerfile#COPY patches patches`"),
    ("packages/cipher-client/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/cipher-client/package.json`"),
    ("packages/envoy-client/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/envoy-client/package.json`"),
    ("packages/pi-envoy/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/pi-envoy/package.json`"),
    ("packages/pi-legion/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/pi-legion/package.json`"),
    ("packages/pi-shared/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/pi-shared/package.json`"),
    ("packages/claude-envoy/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/claude-envoy/package.json`"),
    ("packages/test-fixtures/package.json", "`packages/envoy/docker/Dockerfile#COPY packages/test-fixtures/package.json`"),
    ("docs/site/package.json", "`packages/envoy/docker/Dockerfile#COPY docs/site/package.json` and `packages/envoy/docker/Dockerfile#RUN bun install --frozen-lockfile`, whose RUN reads every manifest above"),
    ("packages/contracts/**", "`packages/envoy/docker/Dockerfile#COPY packages/contracts/package.json`, `packages/envoy/docker/Dockerfile#COPY packages/contracts packages/contracts` and `packages/envoy/docker/Dockerfile#RUN bun run gen:go` copies the manifest and then the package, which it runs gen:go in"),
    ("packages/dispatch/**", "`packages/envoy/docker/Dockerfile#COPY packages/dispatch/package.json`, `packages/envoy/docker/Dockerfile#COPY packages/dispatch packages/dispatch` and `packages/envoy/docker/Dockerfile#RUN bun run build:web` copies the manifest and then the package, which it runs build:web in"),
    ("packages/proof-editor/**", "`packages/envoy/docker/Dockerfile#COPY packages/proof-editor/package.json`, `packages/envoy/docker/Dockerfile#COPY packages/proof-editor/proof-sdk-*.tgz` and `packages/envoy/docker/Dockerfile#COPY packages/proof-editor packages/proof-editor` copies the manifest, the upstream tarball and then the package, whose sources the SPA build bundles through `packages/proof-editor/package.json#exports`"),
    ("scripts/third-party-notices.ts", "`packages/envoy/docker/Dockerfile#COPY scripts/third-party-notices.ts`, which the SPA build writes its notices with"),
    ("scripts/go-third-party-notices.sh", "`packages/envoy/docker/Dockerfile#COPY scripts/go-third-party-notices.sh`, `packages/envoy/docker/Dockerfile#RUN go-third-party-notices.sh --install` and `packages/envoy/docker/Dockerfile#go-third-party-notices.sh /tmp/go-notices` copies it into the licenses and notices stages and runs it in each"),
    ("scripts/assemble-third-party-notices.sh", "`packages/envoy/docker/Dockerfile#scripts/assemble-third-party-notices.sh /usr/local/bin/` and `packages/envoy/docker/Dockerfile#assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES` copies it into the notices stage and runs it"),
    # The image's src stage copies the Envoy module whole
    # (`packages/envoy/docker/Dockerfile#COPY packages/envoy ./`), and the held-port image's build
    # copies it whole with the envoy-infra module under it
    # (`packages/envoy/infra/host/heldportwrapper/Dockerfile#COPY packages/envoy /src/packages/envoy`).
    # Each reads every file of it but what its
    # .dockerignore drops: test files, internal/integration, internal/smoke (the smoke step
    # compiles that one), deploy and the changelog fragments, and infra for the first. No go
    # command of this gate reaches most of those files, so rule 9 of check-ci-filters.sh reads
    # the filter's module pattern as matching unread files without these rows, while
    # check-image-trigger-paths.sh refuses the filter without it: the read is the image
    # builds', and this is where the two checks meet. listenerwire's envelope_generated.go is
    # among them, which the src stage then replaces with the gen stage's fresh generation
    # (`packages/envoy/docker/Dockerfile#COPY --from=gen /repo/packages/envoy/listenerwire`).
    *[(path, "`packages/envoy/docker/Dockerfile#COPY packages/envoy ./`, and "
             "`packages/envoy/infra/host/heldportwrapper/Dockerfile#COPY packages/envoy /src/packages/envoy`")
      for path in files_but_tests(ENVOY, suffix="", tree=True, skip=(".changes",))
      if not path.startswith(tuple(f"{ENVOY}/{d}/" for d in ("internal/integration", "internal/smoke", "deploy")))],
) + setup_go("envoy-smoke", f"{ENVOY}/go.mod") + install_gotestsum("envoy-smoke") + go_test_events("envoy-smoke"))
