# A Go test declares every file of the repository it reads

A Go test that reads a tracked file its package's build does not hold names it in a `//ci:reads <glob> <test>` line at the top of its test file, whatever reads it: the test's own code, a program it starts (bash, bun, `go run`, git), or a walk whose filter runs at run time.
The changes job computes each job's filter from those lines, so a read no line names starts no job when the file changes.
check-ci-filters.sh's rule 29 finds the reads the test's source names.
Every Go job of CI finds the rest: go-test.sh runs each test binary in a cgroup under its bpftrace tracer (`.github/scripts/go-test-trace.sh`), and the job's upload of its go test events (`.github/actions/go-test-events-upload`) then fails naming each traced read the filters do not attribute to the package that made it, with the line to add.
A line in a gate file of `.github/ci-gates`, or in another package's test file, does not stand in for the test file's own.
[.github/ci-notes/ci.md#the-trace-of-each-go-test-binary](../../.github/ci-notes/ci.md#the-trace-of-each-go-test-binary) says what the trace sees and what it does not.
