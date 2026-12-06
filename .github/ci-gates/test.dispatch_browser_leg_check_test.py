# The dispatch_browser_leg_check_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_leg_check_test", "Test the browser legs' own check and their comparison of row ids (a stand-in gh)",
        f"{SCRIPTS}/dispatch-browser-leg-check.test.sh", [
    (f"{SCRIPTS}/dispatch-browser-leg-check.sh", "the script under test"),
    (f"{SCRIPTS}/dispatch-browser-run-reads.sh",
     "`.github/scripts/dispatch-browser-leg-check.sh#$script_dir/dispatch-browser-run-reads.sh` runs its jobs and "
     "artifacts modes, and the harness copies it into each case's root"),
    (f"{SCRIPTS}/gh-read.sh",
     "`.github/scripts/dispatch-browser-run-reads.sh#$script_dir/gh-read.sh` sources it, and the harness drives its "
     "retry ladder with a stand-in gh that refuses a case's reads"),
    (f"{SCRIPTS}/dispatch-browser-fetch-artifact.sh",
     "`.github/scripts/dispatch-browser-leg-check.sh#$script_dir/dispatch-browser-fetch-artifact.sh` downloads "
     "each rows artifact through it, which the harness stands in for to record each name it is handed"),
    (f"{SCRIPTS}/dispatch-browser-shard-suite.sh", "the B rows run it under a stand-in bunx and hold that a "
                                                   "failed row fails the leg"),
    (f"{SCRIPTS}/dispatch-browser-alone-suite.sh", "the B rows run it under a stand-in bunx and hold that a "
                                                   "failed row fails the leg"),
    (f"{SCRIPTS}/dispatch-browser-visual-suite.sh", "the B rows run it under a stand-in e2e/visual-run.sh and "
                                                    "hold that a failed row fails the leg"),
    (BROWSER_SITE, "the rows mode reads the shard job's matrix from it, and the harness copies it into each "
                   "case's root"),
    ("packages/dispatch/e2e/tools/leg-rows.ts",
     "`.github/scripts/dispatch-browser-leg-check.sh#$workspace/packages/dispatch/e2e/tools/leg-rows.ts` runs it "
     "over the shard legs' lists, this tree's, in every rows case"),
    ("packages/dispatch/e2e/leg-rows.ts",
     "`packages/dispatch/e2e/tools/leg-rows.ts#legRowFaults` is imported from it, the rule each rows case's "
     "comparison holds the lists to"),
    (f"{SCRIPTS}/testdata/dispatch-browser-leg-check/**",
     "the captured jobs, artifacts and Playwright blob reports the cases read"),
])
# The own cases run the real `bunx playwright merge-reports` over a leg's blob, the Playwright
# bun.lock pins, from the test job's frozen install under packages/dispatch, so the step reads
# the install too, and a Playwright upgrade runs it.
GATE = with_reads(GATE, bun_job("test"))
