# The find_pr_payload_test filter's gate: what job test reads.
GATE = harness("find_pr_payload_test", "Test the pull request payload both pr-title checks read (a stand-in gh)",
        f"{SCRIPTS}/find-pr-payload.test.sh", [
    (f"{SCRIPTS}/find-pr-payload.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/find-pr-payload.sh#$script_dir/gh-read.sh` sources it for its gh read"),
    (EDITED_MIGRATIONS_BASE, "the script under test runs it for a merge group's range"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base script fetches main and the group through it"),
])
