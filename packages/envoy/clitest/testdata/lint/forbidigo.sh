#!/usr/bin/env bash
# INFRA-9032 R7: golangci-lint with the forbidigo rule of the root .golangci.yml over serverentry
# and the clitest fixture programs, with and without -tags testhooks. The negative control runs
# first: the rule must report each of the three environment reads in lint/forbidden, or the clean
# result on the other packages proves nothing. Run it from packages/envoy.
set -euo pipefail

config=${FORBIDIGO_CONFIG:-../../.golangci.yml}
export CGO_ENABLED=0
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOLANGCI_LINT_CACHE=$TEST_TMPDIR/golangci-lint
fi

forbidden=clitest/testdata/lint/forbidden
clean=(
  serverentry
  clitest/testdata/baseline
  clitest/testdata/cmd/good
  clitest/testdata/cmd/mutant
  clitest/testdata/cmd/normal
  clitest/testdata/cmd/planted
  clitest/testdata/command
  clitest/testdata/environment
  clitest/testdata/server/good
  clitest/testdata/serverfixture
)
want=(
  "$forbidden/getenv.go:11:"
  "$forbidden/getenv.go:12:"
  "$forbidden/renamed.go:10:"
)

for dir in "$forbidden" "${clean[@]}"; do
  for tags in "" testhooks; do
    listed=$(go list -tags "$tags" "./$dir")
    if [ "$(grep -c . <<<"$listed" || true)" -ne 1 ]; then
      echo "UNKNOWN: go list ./$dir, tags \"$tags\", named no one package ($listed), so the lint would read nothing there" >&2
      exit 1
    fi
  done
done

status=0
for tags in "" testhooks; do
  tagged=()
  [ -z "$tags" ] || tagged=(--build-tags "$tags")
  echo "negative control: golangci-lint run --enable-only forbidigo, build tags \"$tags\", ./$forbidden"
  set +e
  found=$(golangci-lint run --config "$config" --enable-only forbidigo "${tagged[@]}" --allow-parallel-runners "./$forbidden" 2>&1)
  code=$?
  set -e
  printf '%s\n' "$found"
  if [ "$code" -eq 0 ]; then
    echo "the rule reported nothing in ./$forbidden, so it is not shown to catch a read: UNKNOWN" >&2
    status=1
  fi
  for line in "${want[@]}"; do
    if ! grep -F "$line" <<<"$found" | grep -q '(forbidigo)'; then
      echo "the rule did not report $line: UNKNOWN" >&2
      status=1
    fi
  done
  echo "golangci-lint run --enable-only forbidigo, build tags \"$tags\", ${#clean[@]} packages"
  golangci-lint run --config "$config" --enable-only forbidigo "${tagged[@]}" \
    --allow-parallel-runners "${clean[@]/#/./}" || status=1
done
exit "$status"
