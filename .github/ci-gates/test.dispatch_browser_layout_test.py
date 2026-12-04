# The dispatch_browser_layout_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_layout_test", "Test the browser suite's legs and report jobs as the workflows lay them out",
        f"{SCRIPTS}/dispatch-browser-layout.test.sh", [
    (".github/workflows/**", "the harness walks every workflow of the directory for the jobs that call "
                             "dispatch-browser.yaml and for the jobs a check of main's ruleset reaches, and "
                             "runs each case over a copy of the directory"),
    (".github/actions/**", "the harness reads the report action's steps and those of each local composite "
                           "action a job it walks uses, and runs each case over a copy of the directory"),
    ("packages/dispatch/e2e/tools/shard-weights.ts", "the harness holds the report action's upload name to "
                                                     "`packages/dispatch/e2e/tools/shard-weights.ts#artifactName`"),
])
