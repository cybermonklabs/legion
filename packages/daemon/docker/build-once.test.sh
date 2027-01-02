#!/usr/bin/env bash
# Builds the worker image once from this checkout and lists what it holds.
set -uo pipefail
export DOCKER_HOST=${LEGION_TEST_DOCKER_HOST:?}
export DOCKER_CONFIG=$TEST_TMPDIR/docker HOME=$TEST_TMPDIR/home
mkdir -p "$DOCKER_CONFIG/cli-plugins" "$HOME" "$TEST_TMPDIR/notices"
out=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
root=$(dirname "$(dirname "$(dirname "$(dirname "$(readlink -f "packages/daemon/docker/worker.Dockerfile")")")")")
echo "ROOT $root"; ls "$root" | head -n 5
tar -xf bazel/images/worker-notice-sources.tar -C "$TEST_TMPDIR/notices" || exit 2
curl -fsSL --retry 3 -o "$DOCKER_CONFIG/cli-plugins/docker-buildx" \
  https://github.com/docker/buildx/releases/download/v0.19.3/buildx-v0.19.3.linux-amd64 || exit 3
chmod +x "$DOCKER_CONFIG/cli-plugins/docker-buildx"
docker version --format 'server {{.Server.Version}}'; docker buildx version; docker info --format '{{.Driver}} {{.DockerRootDir}}'; df -h "$root" | tail -n 1
net=default
printf 'FROM docker.io/library/alpine:3.24.4\nRUN wget -q -O /dev/null https://dl.k8s.io/release/stable.txt\n' >"$TEST_TMPDIR/probe"
docker buildx build --progress plain -f "$TEST_TMPDIR/probe" "$TEST_TMPDIR/notices" >"$out/probe.log" 2>&1 || { net=host; tail -n 5 "$out/probe.log"; }
echo "NETWORK $net"
start=$SECONDS
docker buildx build --network "$net" --progress plain --provenance false --load -t worker:once \
  --build-context "worker-notice-sources=$TEST_TMPDIR/notices" -f "$root/packages/daemon/docker/worker.Dockerfile" \
  --build-arg LEGION_REVISION="$(sed -n 1p packages/daemon/docker/build-once.revision)" --build-arg LEGION_CONTRACT_ORDER= \
  --build-arg PI_DISPATCH_VERSION= "$root" >"$out/build.log" 2>&1
code=$?
echo "BUILD $code in $((SECONDS - start)) s"; grep -E 'ERROR|error:' "$out/build.log" | head -n 20; tail -n 45 "$out/build.log" | cut -c1-300
[ $code = 0 ] || exit 4
docker image inspect worker:once --format 'SIZE {{.Size}}'
docker run --rm --network none --entrypoint /bin/bash worker:once -c '
  fail=0
  echo "OPT-LEGION $(ls -m /opt/legion | tr "\n" " ")"; echo "BIN $(ls -m /opt/legion/bin | tr "\n" " ")"
  for plugin in pi-envoy pi-legion claude-envoy codex-envoy; do [ ! -e "/opt/legion/$plugin" ] || { echo "FAIL /opt/legion/$plugin is here"; fail=1; }; done
  found=$(find / -xdev \( -path /proc -o -path /sys \) -prune -o \( -name "pi-envoy*" -o -name "pi-legion*" -o -name "claude-envoy*" -o -name "codex-envoy*" -o -name "legion.js" -o -name "envoy.js" \) -print 2>/dev/null)
  echo "NAMES ${found:-none}"
  for role in architect planner implementer tester reviewer merger controller; do for host in omp claude codex; do
    skills=$(ls "/opt/legion/role-files/$role/$host/skills" | wc -l); agents=$(ls "/opt/legion/role-files/$role/$host/agents" 2>/dev/null | wc -l)
    echo "ROLE $role $host skills $skills agents $agents"
    for skill in using-dispatch asking-well dispatch-writing-specs plain-words envoy agent-secrets; do
      test -s "/opt/legion/role-files/$role/$host/skills/$skill/SKILL.md" || { echo "FAIL $role/$host has no $skill"; fail=1; }; done; done; done
  for program in dispatch envoy envoy-agent agent-secrets activate-role legion; do command -v "$program" || { echo "FAIL no $program"; fail=1; }; done
  HOME=/tmp dispatch --help >/tmp/d 2>&1; echo "dispatch --help $?"; envoy --help >/tmp/e 2>&1; echo "envoy --help $?"; legion version 2>&1 | head -n 3
  exit $fail'
checks=$?
echo "CHECKS $checks"
docker run --rm --entrypoint legion worker:once probe-image --claude-code-pin /opt/legion/claude-code --skip-agent-models >"$out/probe-image.log" 2>&1
echo "PROBE-IMAGE $?"; tail -n 25 "$out/probe-image.log" | cut -c1-400
exit $checks
