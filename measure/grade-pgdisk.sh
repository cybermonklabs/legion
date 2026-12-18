#!/usr/bin/env bash
# The TestPGDisk tests of packages/daemon/internal/launcher, in a pod of the grade namespace (the
# Job's command clones this branch at its commit and runs this script as root). The grade shape
# gives the pod a user namespace of its own, so `unshare -Urm` works; this script adds the
# en_US.UTF-8 locale legion-testpg checks for, runs the tests as an unprivileged user (initdb
# refuses root), and keeps each cluster's server log, which the test removes with its directory, by
# a hard link taken while the test runs. The logs and the test log go to the build bucket.
# Never merged.
#
# Usage: measure/grade-pgdisk.sh <run id>
set -euo pipefail

run=$1
src=$(pwd)
out=/work/out
keep=/work/keep
mkdir -p "$out" "$keep"

apt-get install -y -q locales build-essential python3 util-linux > "$out/apt.log" 2>&1
sed -i 's/^# *en_US.UTF-8 UTF-8/en_US.UTF-8 UTF-8/' /etc/locale.gen
locale-gen > "$out/locale.log" 2>&1
locale -a | tee "$out/locales.txt"

useradd -m -u 1000 runner
chown -R runner: /work "$src"

cat > /work/run-as-runner.sh << 'EOF'
#!/usr/bin/env bash
set -euo pipefail
src=$1 out=$2 keep=$3
cd "$src"
bin=/work/measure-bin
mkdir -p "$bin"
curl -fsSL --retry 3 -o "$bin/bazel" \
  https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $bin/bazel" | sha256sum -c -
chmod 755 "$bin/bazel"
export PATH="$bin:$PATH"
{
  echo "commit $(git rev-parse HEAD)"
  echo "nproc $(nproc)"
  echo "unshare: $(unshare -Urm true 2>&1 && echo ok)"
  echo "started $(date -u +%FT%TZ)"
} | tee "$out/run.txt"

# The cluster logs: legion-testpg's server.log in each test's roles/testpg, linked under keep as soon
# as it appears, one link for each new file (a reset makes a new one).
(
  declare -A seen
  n=0
  while :; do
    while IFS= read -r f; do
      inode=$(stat -c %i "$f" 2> /dev/null) || continue
      [ -n "${seen[$inode]:-}" ] && continue
      seen[$inode]=1
      n=$((n + 1))
      ln "$f" "$keep/postgres-testpg-$n.log" 2> /dev/null || true
    done < <(find /work/bazel-root/*/execroot/_main/_tmp /tmp -maxdepth 7 -path '*/roles/testpg/server.log' 2> /dev/null)
    sleep 0.2
  done
) &
watcher=$!

bazel=(bazel --output_user_root=/work/bazel-root)
status=0
"${bazel[@]}" test --config=ci --nocache_test_results --nozip_undeclared_test_outputs --local_resources=cpu=4 \
  --test_arg='-test.run=^TestPGDisk' --test_arg=-test.v \
  //packages/daemon/internal/launcher:launcher_test 2>&1 | tee "$out/bazel.log" || status=${PIPESTATUS[0]}
sleep 1
kill "$watcher" 2> /dev/null || true
echo "ended $(date -u +%FT%TZ) bazel exit $status" | tee -a "$out/run.txt"
testlogs=$("${bazel[@]}" info --config=ci bazel-testlogs)
dest=$out/testlogs/packages/daemon/internal/launcher/launcher_test
mkdir -p "$dest/test.outputs"
cp "$testlogs/packages/daemon/internal/launcher/launcher_test/test.log" "$dest/test.log"
cp "$keep"/postgres-testpg-*.log "$dest/test.outputs/" 2> /dev/null || echo "no cluster log kept" | tee -a "$out/run.txt"
ls -la "$dest/test.outputs" | tee -a "$out/run.txt"
# read.py reads the test log through go tool test2json: the Go SDK Bazel fetched.
go=$(find "$("${bazel[@]}" info --config=ci output_base)/external" -maxdepth 3 -path '*go_sdk*/bin/go' -type f | head -1)
export PATH="$(dirname "$go"):$PATH"
python3 measure/seed_sql.py . "$out/seed-sql.json" > "$out/seed-sql.txt"
python3 measure/read.py "$out" "$out/reading.json" --shapes "$out/shapes.tsv" > "$out/reading.txt" 2>&1 || echo "reader exit $?" | tee -a "$out/run.txt"
echo "reader $(sha256sum measure/read.py)" | tee -a "$out/run.txt"
exit "$status"
EOF
chmod 755 /work/run-as-runner.sh
status=0
runuser -u runner -- /work/run-as-runner.sh "$src" "$out" "$keep" || status=$?

# The upload, as the pod's grade-jobs account, through the metadata server's token.
tar czf /work/artifacts.tar.gz -C /work out
token=$(curl -fsS -H 'Metadata-Flavor: Google' \
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token" |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["access_token"])')
curl -fsS --retry 3 -X POST --data-binary @/work/artifacts.tar.gz -H "Content-Type: application/gzip" -H @/dev/fd/3 \
  "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=out/infra-7830/$run/artifacts.tar.gz" 3<< EOF > /dev/null
Authorization: Bearer $token
EOF
echo "uploaded out/infra-7830/$run/artifacts.tar.gz $(sha256sum /work/artifacts.tar.gz | cut -d' ' -f1); test exit $status"
exit "$status"
