root=$(git rev-parse --show-toplevel)
cat >"$root/.measure/pg-stat.tsv" <<'TESTS'
./internal/dispatch/api	TestThePrioritiesReadAnswersAsTheWalkOnTheCorpus|TestThePrioritiesReadKeepsItsPlansWithAProjectNamed	30m
TESTS
export DATABASE_URL=postgres://postgres:ci@localhost:5433/postgres?sslmode=disable
LISTED_TESTS=.measure/pg-stat.tsv exec bash "$root/scripts/e2e/run-listed-go-tests.sh"
