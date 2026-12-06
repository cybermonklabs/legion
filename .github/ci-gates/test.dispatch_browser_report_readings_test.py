# The dispatch_browser_report_readings_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_report_readings_test", "Test the browser report's read of its run's jobs and its readings (a stand-in gh)",
        f"{SCRIPTS}/dispatch-browser-report-readings.test.sh", [
    (f"{SCRIPTS}/dispatch-browser-run-reads.sh", "the step \"Read this run's jobs\" runs its jobs mode, which "
                                                 "the harness runs through that step's run: line"),
    (f"{SCRIPTS}/gh-read.sh",
     "`.github/scripts/dispatch-browser-run-reads.sh#$script_dir/gh-read.sh` sources it, and the harness drives its "
     "retry ladder with a stand-in gh that refuses each attempt"),
    (f"{SCRIPTS}/dispatch-browser-reading-rows.sh", "reading one, which the harness runs through its run: line"),
    (f"{SCRIPTS}/dispatch-browser-reading-flake-rate.sh", "reading two, which the harness runs through its run: line"),
    (f"{SCRIPTS}/dispatch-browser-reading-leg-exits.sh", "reading three, which the harness runs through its run: line"),
    (f"{SCRIPTS}/dispatch-browser-reading-row-durations.sh", "reading four, which the harness runs through its run: line"),
    (CI, "the harness takes the run: line of the step \"Read this run's jobs\" from its dispatch-browser-report job"),
    (BROWSER_REPORT_ACTION, "the harness takes each reading's run: line from the report action"),
    (f"{SCRIPTS}/testdata/dispatch-browser-leg-check/**",
     "the captured jobs answer and Playwright blob reports the cases read"),
])
# Reading three's merge of a leg's blob and the merged report of R6 and R7 are the real
# `bunx playwright merge-reports`, the Playwright bun.lock pins, from the test job's frozen install
# under packages/dispatch, so the step reads the install too, and a Playwright upgrade runs it.
GATE = with_reads(GATE, bun_job("test"))
