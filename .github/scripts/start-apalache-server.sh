#!/usr/bin/env bash
# Starts the pinned Apalache server on localhost:8822 and waits until it answers, so that every
# transpile of a model job's Quint and TLC steps shares the one server: Quint uses a server that
# answers there and starts one of its own only where none does
# (.github/ci-notes/ci.md#what-model-fixture-runs).
#
#   .github/scripts/start-apalache-server.sh
#
# Who runs it: the step "Start the pinned Apalache server" of each job of
# .github/workflows/ci-job-models.yaml that runs TLC: model-fixture, the five plan-workflow witness
# jobs, and formal-models-deep's fixture-tlc part and exhaustive plan-workflow parts. The step runs
# it by its path behind $GITHUB_WORKSPACE, since a plan-workflow job's steps run from the model's
# directory. It reads QUINT_HOME and APALACHE_VERSION, which .github/actions/install-model-tools
# exports with java 'true' (tests/models/README.md, "Run a model"), and RUNNER_TEMP, where the
# server runs and writes its log, apalache-server.log.
#
# Exit status: 0 once the server answers on localhost:8822; 1 where the environment lacks one of
# those settings or an executable apalache-mc, which it names, or where the server does not answer
# within 120 s, after it prints the server's log.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

missing=()
for setting in QUINT_HOME APALACHE_VERSION; do [[ -n ${!setting-} ]] || missing+=("$setting"); done
[[ ${#missing[@]} -gt 0 || -x $QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc ]] ||
  missing=("an executable $QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc")
if [[ ${#missing[@]} -gt 0 ]]; then
  echo "::error::the Apalache server cannot start: the environment lacks ${missing[*]}; export what '.github/actions/install-model-tools/install.sh --java <tools dir>' prints (tests/models/README.md, \"Run a model\")"
  exit 1
fi
# exec makes the background job the server itself, so no shell keeps this script's output open after it exits.
(cd "$RUNNER_TEMP" && exec nohup "$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=8822 > "$RUNNER_TEMP/apalache-server.log" 2>&1 &)
for _ in $(seq 120); do
  if (: < /dev/tcp/localhost/8822) 2> /dev/null; then echo "the Apalache server answers on localhost:8822"; exit 0; fi
  sleep 1
done
cat "$RUNNER_TEMP/apalache-server.log"
echo "::error::the Apalache server did not answer on localhost:8822 within 120 s"
exit 1
