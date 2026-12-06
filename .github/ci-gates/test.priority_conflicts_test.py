# The priority_conflicts_test filter's gate: what job test reads.
GATE = harness("priority_conflicts_test", "Test the priority pull request conflict check (a fixture git origin; a stand-in gh)",
        f"{SCRIPTS}/priority-conflicts.test.sh", [
    (f"{SCRIPTS}/priority-conflicts.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/priority-conflicts.sh#$script_dir/gh-read.sh` sources it for its label read and its fetch"),
    (EDITED_MIGRATIONS_BASE, "the script under test runs it for a merge group's base"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base script fetches main through it"),
])
