# The priority_conflicts_test filter's gate: what job test reads.
GATE = harness("priority_conflicts_test", "Test the priority pull request conflict check (a fixture git origin; a stand-in gh)",
        f"{SCRIPTS}/priority-conflicts.test.sh", [
    (f"{SCRIPTS}/priority-conflicts.sh", "the script under test"),
    *ci_retry("`.github/scripts/priority-conflicts.sh#$script_dir/ci-retry.sh` sources it from its own directory for the ladder "
              "its label read and its fetch of the heads go through"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/priority-conflicts.sh#$script_dir/gh-read.sh` sources it for the wait for a rate limit "
                              "its composed reads run through"),
    (f"{SCRIPTS}/merge-group-entries.sh", "`.github/scripts/priority-conflicts.sh#$script_dir/merge-group-entries.sh` runs it for a merge group's pull requests"),
    (EDITED_MIGRATIONS_BASE, "`.github/scripts/merge-group-entries.sh#$script_dir/edited-migrations-base.sh` runs it for a merge group's range"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base script fetches main through it"),
])
