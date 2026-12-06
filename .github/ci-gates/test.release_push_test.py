# The release_push_test filter's gate: what job test reads.
GATE = harness("release_push_test", "Test release scripts", f"{SCRIPTS}/release-push.test.sh", [
    (f"{SCRIPTS}/release-push.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/release-push.sh#)/gh-read.sh`: restart, release and release-section source it for that "
                              "helper, which their gh calls go through, and tag, restart and git-fetch for its gh_read, which "
                              "their git fetches go through; the stub gh answers the gh calls, and the git-fetch case's stand-in "
                              "GitHub the fetches"),
    (f"{SCRIPTS}/url-fetch.sh", "`.github/scripts/release-push.sh#url-fetch.sh`: leak_engine_fetch sources it and "
                                "fetches the scanner archive through its ci_tools_curl, and the leak engine cases "
                                "copy it beside their copy of the script"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "release-push.test.sh's git-fetch case starts it, and its git routes serve the repository "
                                       "that case fetches from"),
    (f"{SCRIPTS}/setup-fetch-stand-in.py", "`.github/scripts/release-push.test.sh#le_serve` starts it to serve the scanner archive "
                                           "the leak engine cases fetch"),
    (f"{SCRIPTS}/release-bump.sh", "`.github/scripts/release-push.sh#prev_version`: its `version` command runs it on the previous version, and the version cases read its refusals"),
    (NOTICES_LOOPS, "release-push.test.sh's go-release-notices.sh cases symlink it into a fixture and run it over an empty list, "
                    "and over legion targets with a stub go"),
    (RELEASE_BUILD_LEGION, "release-push.test.sh's go-release-notices.sh cases symlink it beside that script, which runs its "
                           "link mode for each legion target"),
    (".github/workflows/release.yaml", "release-push.test.sh's worker_image_release and legion archive check cases read "
                                       "those steps out of it and run them"),
    (".github/workflows/release-envoy-listener.yaml",
     "release-push.test.sh's Determine latest case reads release_publish's step out of it and runs its image read"),
    ("packages/pi-legion/.changie.yaml", "release-push.test.sh's fold-notes case for the shipped configuration copies it into its fixture"),
    (".github/private-names.toml", "`.github/scripts/release-push.sh#leak_guard` finds it beside itself and runs gitleaks "
                                   "with it, and `.github/scripts/release-push.test.sh#leak_rules_into` copies it into each "
                                   "fixture checkout"),
    (f"{SCRIPTS}/testdata/setup-fetch/**", "release-push.test.sh's registry-read and tag step cases replay captured buildx stderr fixtures"),
])
