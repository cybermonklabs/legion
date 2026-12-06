# The postgres_service_settings_test filter's gate: what job test reads.
GATE = harness("postgres_service_settings_test", "Test the Postgres service settings and their read-back",
               f"{SCRIPTS}/postgres-service-settings.test.sh", [
    (f"{SCRIPTS}/postgres-service-settings.sh", "the script under test"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the fixtures commit it beside the script, which fetches through it"),
    (f"{SCRIPTS}/gh-read.sh", "the fixtures commit it beside fetch-depth-if-shallow.sh, whose fetch goes through its gh_read"),
])
