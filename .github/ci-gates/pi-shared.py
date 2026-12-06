# The pi_shared filter's gate: what job pi-shared reads.
GATE = gate("pi_shared", "pi-shared", reads=reads(
    ("packages/pi-shared/**", f"{at('pi-shared', 'Typecheck pi-shared')} and test in packages/pi-shared"),
    # envoy-client's sources, and cipher-client's with them, are the shared read below.
    ("packages/envoy-client/test/fake-dispatch.ts", "`packages/pi-shared/src/handoff-record.test.ts#fakeLatestHandoff`, imported from @legion/envoy-client/test/fake-dispatch"),
    (CONTRACTS_SRC, "pi-shared and envoy-client import @legion/contracts (contracts exports.bun -> src)"),
    (TEST_FIXTURES_SRC, "packages/pi-shared's src and test suites import @legion/test-fixtures"),
    (f"{FIX}/daemon-api/**", "`packages/pi-shared/src/daemon-client.test.ts#daemonFixture`, `packages/pi-shared/src/legion-claim-core.test.ts#daemonFixture`, `packages/pi-shared/src/legion-phase-ops.test.ts#daemonFixture`; "
                             "and `packages/contracts/src/daemon-contract.ts#lastReleased` reads released-contracts.json and `packages/contracts/src/daemon-contract.ts#entryFixtures` lists contracts/*.json "
                             "for `packages/contracts/src/daemon-contract.ts#daemonContract` of a manifest that names no contract, as `packages/pi-shared/src/daemon-client.test.ts#declaredSettings` takes this tree's contract"),
    ("packages/pi-legion/src/**", "`packages/pi-shared/src/daemon-client.test.ts#CONSUMER_SOURCES` and `packages/pi-shared/src/daemon-client.test.ts#consumerFiles` walks every .ts of it that is no test, holding LEGION_ANSWER_READS to the fields a read in it names"),
    ("packages/pi-legion/extensions/**", "`packages/pi-shared/src/daemon-client.test.ts#CONSUMER_SOURCES` and `packages/pi-shared/src/daemon-client.test.ts#consumerFiles` walks every .ts of it that is no test, as above"),
    ("packages/claude-envoy/src/**", "`packages/pi-shared/src/daemon-client.test.ts#CONSUMER_SOURCES` and `packages/pi-shared/src/daemon-client.test.ts#consumerFiles` walks every .ts of it that is no test, as above"),
    ("skills/**", "`packages/pi-shared/test/skills-partition.test.ts#skillDirectories`, `packages/pi-shared/test/skills-partition.test.ts#stageSkills` and `packages/pi-shared/test/skills-partition.test.ts#a staged skill is a copy of the repository's` reads every skills/ directory and stages both partitions"),
    ("scripts/pi-plugin-prepack.sh", "`packages/pi-shared/test/skills-guard.ts#PREPACK_SCRIPT` and `packages/pi-shared/test/skills-guard.ts#stageSkills` runs scripts/pi-plugin-prepack.sh --stage-skills"),
    (f"{DAEMON}/internal/prompts/**/*.md", "`packages/pi-shared/test/skills-partition.test.ts#every skill:// name a shipped skill or a daemon prompt uses is a skill some role can load` reads every .md under packages/daemon/internal/prompts"),
    (".github/workflows/release.yaml", "`packages/pi-shared/test/skills-partition.test.ts#workflow` parses it for the rows that hold its skill lists to the partitions"),
    ("packages/pi-legion/package.json", "`packages/pi-shared/test/community-packages.test.ts#manifest` reads pi-legion's pins and bundledDependencies; its install puts the packages "
                                        "`packages/pi-shared/test/community-packages.test.ts#every skill a row names is in the package each plugin installs` reads"),
    ("packages/claude-envoy/package.json", "`packages/pi-shared/test/community-packages.test.ts#manifest` reads claude-envoy's devDependencies pins, and its install puts the packages that row reads"),
    ("packages/*/agents/**", "`packages/pi-shared/test/community-packages.test.ts#PACKAGED_TEXT` lists the packaged trees and holds each to no copy of a community package's text"),
    ("packages/*/profiles/*/agents/**", "`packages/pi-shared/test/community-packages.test.ts#PACKAGED_TEXT` lists the packaged trees, a profile's agents among them, and holds each to no copy of a community package's text"),
    (f"{DAEMON}/internal/workspace/stale-git-lock-note.txt",
     "`packages/pi-shared/src/git-lock.test.ts#daemonNote` reads it and holds git-lock.ts's copy to it"),
) + envoy_client_dep("packages/pi-shared/tsconfig.json paths @legion/envoy-client/errors; src imports "
                     "@legion/envoy-client/* (exports.bun -> src)")
  + dispatch_api_types(at("pi-shared", "Typecheck pi-shared"))
  + install_jj("pi-shared") + bun_job("pi-shared") + bun_test_run("pi-shared", "Test pi-shared"))
GATE = with_reads(GATE, [
    Read('packages/envoy-client/test/**', "filter pi_shared held packages/envoy-client/test/** by hand before the filters were computed: it selected 10 file(s) no other read of this gate declares"),
    Read('packages/daemon/internal/prompts/**', "filter pi_shared held packages/daemon/internal/prompts/** by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
