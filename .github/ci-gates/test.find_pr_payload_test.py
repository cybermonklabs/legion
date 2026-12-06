# The find_pr_payload_test filter's gate: what job test reads.
GATE = harness("find_pr_payload_test", "Test the pull request payload both pr-title checks read (a stand-in gh)",
        f"{SCRIPTS}/find-pr-payload.test.sh", [
    (f"{SCRIPTS}/find-pr-payload.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/find-pr-payload.sh#$script_dir/gh-read.sh` sources it from its own directory for its gh read"),
    (f"{SCRIPTS}/merge-group-entries.sh", "`.github/scripts/find-pr-payload.sh#$script_dir/merge-group-entries.sh` runs it for a merge group's pull requests, "
                                          "and the harness's reader cases run it on its own"),
    (EDITED_MIGRATIONS_BASE, "`.github/scripts/merge-group-entries.sh#$script_dir/edited-migrations-base.sh` runs it for a merge group's range"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base script fetches main and the group through it"),
])
GATE = with_reads(GATE, reads(*ci_retry("find-pr-payload.sh sources it from its own directory for its read")))
