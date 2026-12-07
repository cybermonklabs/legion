# The gh_read_test filter's gate: what job test reads.
GATE = harness("gh_read_test", "Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)",
        f"{SCRIPTS}/gh-read.test.sh", [
    (f"{SCRIPTS}/gh-read.sh", "the script under test"),
    *ci_retry("gh-read.test.sh's composed cases source it beside the code they drive, for the ladder "
              "gh_wait_reset runs"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "the stand-in GitHub gh-read.test.sh starts, which every case calls"),
    (f"{SCRIPTS}/testdata/gh-read/**", "`.github/scripts/gh-read.test.sh#run-list-bin` holds a stand-in gh that prints "
                                       "gh's captured `HTTP 404: ` line, read from this directory"),
    (f"{SCRIPTS}/testdata/permanent-answers/gh/**", "the loop over `.github/scripts/gh-read.test.sh#captures` reads "
                                                    "every file here: `.github/scripts/gh-read.test.sh#capture-bin` "
                                                    "holds a stand-in gh that prints each capture of a command gh-read.sh "
                                                    "does not trace, the real gh must print the words of each `gh api` "
                                                    "capture, and the stand-in GitHub answers with each `.stdout` body, "
                                                    "which the harness's other GraphQL cases read too"),
])
