# What `ci-replacement-family.test.sh` reads, and which of it is derived

Beside this note the directory holds one file, `gh`, the stand-in for GitHub's CLI; its header
gives each route it answers and how.

The harness captures nothing of its own. Every run object it serves is the captured run
47251097814, `../ci-replacement/run-47251097814.json` (fixture F-i of `../ci-replacement/README.md`,
byte for byte the file at `edbe0750`), with `id`, `event`, `head_sha`, `head_commit.id`,
`display_title` and the two actors' `login` changed by the harness at run time, into its own
temporary directory. No replacement run exists before INFRA-7800's producer side pull request
merges (Decision 42, option A), so each replacement's run name follows ci.yaml's run-name
contract, `CI replacement: run <run>, work <work>, attempt <n>, head <sha>`, with ` reconcile`
after it where that input is true, and is derived, not captured.

Every artifacts list is derived from the artifacts API's shape (`id`, `name`, `expired`,
`archive_download_url`, as `../ci-replacement/artifacts-47251097814-ci-filters.json` holds them),
every `shard-plan.json` from the planner's schema (`tools/bazelci/cmd/bazel-shards`'s package
doc), and every results artifact and browser row list artifact is a directory of one stand-in
file that names its run, which the script under test moves and never reads.
