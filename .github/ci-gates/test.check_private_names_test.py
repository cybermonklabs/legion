# The check_private_names_test filter's gate: what job test reads.
GATE = harness("check_private_names_test", "Test the private-name check", f"{SCRIPTS}/check-private-names.test.sh", [
    (f"{SCRIPTS}/check-private-names-test-lib.sh", "`.github/scripts/check-private-names.test.sh#pwd)/check-private-names-test-lib.sh` sources it for its fixtures and its runs of the check"),
    (TEST_LIB, "`.github/scripts/check-private-names-test-lib.sh#$script_dir/test-lib.sh`: the lib sources it for check/is/summary, which that function and the harnesses call"),
    (f"{SCRIPTS}/check-private-names.sh", "the script under test"),
    (f"{SCRIPTS}/check-pr-text.sh", "`.github/scripts/check-private-names-test-lib.sh#run_pr_text` runs it too: the pull request's text is the guard's other surface"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/check-pr-text.sh#$script_dir/gh-read.sh`: it sources it for that helper, which every gh read goes through"),
    (f"{SCRIPTS}/testdata/pr-text-receipts/**", "`.github/scripts/check-private-names.test.sh#receipts_dir`: the texts each receipt case runs the script over, with the digest its receipt must hold, which a reader of the receipts hashes too"),
], lib=False)
