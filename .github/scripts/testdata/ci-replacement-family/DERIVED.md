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

## Generated filtered histories

`.github/scripts/ci-replacement-family.test.sh history-completeness` runs only the history-completeness cases.
The default harness also runs them.
The cases keep R2 and R3's existing validation records and artifacts, and generate later unrelated workflow dispatches from R2's run template in the temporary directory.
No captured payload changes and no new captured fixture is needed.

The stand-in filters `event`, `branch`, `head_sha`, `status` and inclusive `created` ranges or comparisons before counting.
It serves `per_page`-sized pages and at most 1000 matching runs per query, while `total_count` advertises the whole population.
An unpaginated `.total_count` probe is allowed.
Existing equal-time source rows keep their input order, preserving the original R0, R2, R3 family expectation.

The splittable history has the two older validated sources behind 1000 later unrelated dispatches, spread across two seconds.
A whole read must still download R2 and R3's results into their own source directories.
A short leaf advertises both sources and a later dispatch but omits R2 from served rows.
Its duplicate variant repeats the later dispatch, so raw row count agrees but distinct-ID count does not.
Temporary `history_omit_ids` and `history_duplicate_ids` fields apply these faults after filtering and counting, including within split windows.
The boundary case has exactly 1000 unrelated dispatches in one second; even all 1000 served rows cannot make that leaf complete.
Each incomplete history must fail the family read with exit 1, rather than accept only the visible source artifacts.
