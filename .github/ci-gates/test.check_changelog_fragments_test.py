GATE = harness("check_changelog_fragments_test", "Test changelog fragment warnings", f"{SCRIPTS}/check-changelog-fragments.test.sh", [
    (f"{SCRIPTS}/check-changelog-fragments.py", "the script under test"),
    (f"{SCRIPTS}/edited-migrations-base.sh", "the harness finds the merge commit's first parent with the CI script"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base script fetches the first parent into the shallow fixture checkout"),
    (f"{SCRIPTS}/gh-read.sh", "the harness copies it beside fetch-depth-if-shallow.sh, whose fetch goes through its gh_read"),
])
