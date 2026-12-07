# The check_biome_tree_test filter's gate: what job test reads.
GATE = harness("check_biome_tree_test", "Test the whole-tree Biome check",
        f"{SCRIPTS}/check-biome-tree.test.sh", [
    (f"{SCRIPTS}/check-biome-tree.sh", "the script under test"),
    (f"{SCRIPTS}/check-biome-tree-sleeps.ts", "the script under test runs it, and each fixture holds a copy"),
    (f"{SCRIPTS}/ts_comments.ts", "the policy script imports its comment walker, and each fixture holds a copy"),
    (".github/biome/no-test-sleep.grit", "each fixture holds a copy of the sleep rule's matcher, which its Biome runs"),
])
# Every case but the stand-in ones runs the real Biome, the one bun.lock pins: the test job's
# frozen install puts it under node_modules, and each fixture links that directory in. So the
# step reads the install too, and a Biome upgrade runs it. The policy script runs under the job's
# Bun and reads comments with the typescript package of the same install.
GATE = with_reads(GATE, bun_job("test"))
