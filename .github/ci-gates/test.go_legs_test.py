# The go_legs_test filter's gate: what job test reads.
GATE = harness("go_legs_test", "Test the Go legs' package lists", f"{SCRIPTS}/go-legs.test.sh", [
    (f"{SCRIPTS}/go_legs.py", "the script under test, which go-legs.test.sh copies into each fixture tree"),
    (f"{SCRIPTS}/ci_filter_sources.py", "go_legs.py projects the job-owned leg placements through this existing AST-only reader"),
    (".github/ci-gates/*.py", "go_legs.py loads the LEG_ENTRIES placements from every gate file through "
                              "ci_filter_sources.py's load_gate_files, which each fixture tree runs over gate files "
                              "of its own"),
    (f"{SCRIPTS}/go_legs_groups.py", "the rebalancer the harness runs against that same fixture, so the file "
                                     "it writes and the file go_legs.py reads are tested together"),
])
