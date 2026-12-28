#!/usr/bin/env bash
# What Bazel does when a stored step names an output that the bucket no longer holds, with and without
# bazel-remote's --disable_grpc_ac_deps_check. Everything runs against an S3 server on this machine.
set -uo pipefail
work=$RUNNER_TEMP/lost
repo=$GITHUB_WORKSPACE
mkdir -p "$work/ws"
export USE_BAZEL_VERSION; USE_BAZEL_VERSION=$(<"$repo/.bazelversion")
curl -fsSL -o "$work/bazel-remote" https://github.com/buchgr/bazel-remote/releases/download/v2.6.4/bazel-remote-2.6.4-linux-amd64
echo "6a6b64666c2238ec6b49b7b29f5e41e4149de09417a0028897c9bffe40376876  $work/bazel-remote" | sha256sum -c - || exit 1
chmod +x "$work/bazel-remote"
sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=0

cd "$work/ws"
cat > MODULE.bazel <<'EOF'
bazel_dep(name = "rules_go", version = "0.65.0")
go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")
go_sdk.download(version = "1.25.5")
EOF
cat > BUILD.bazel <<'EOF'
load("@rules_go//go:def.bzl", "go_library", "go_test")
go_library(name = "low", srcs = ["low.go"], importpath = "example.com/low")
go_library(name = "high", srcs = ["high.go"], importpath = "example.com/high", deps = [":low"])
go_test(name = "reads_test", size = "small", srcs = ["reads_test.go"], data = ["data.txt"], deps = [":low"])
go_test(name = "stored_test", size = "small", srcs = ["stored_test.go"], deps = [":low"])
EOF
printf 'package low\n\nfunc Answer() int { return 42 }\n' > low.go
printf 'package high\n\nimport "example.com/low"\n\nfunc Twice() int { return 2 * low.Answer() }\n' > high.go
printf 'package reads\n\nimport (\n\t"os"\n\t"testing"\n\n\t"example.com/low"\n)\n\nfunc TestReads(t *testing.T) {\n\tif b, err := os.ReadFile("data.txt"); err != nil || len(b) == 0 || low.Answer() != 42 {\n\t\tt.Fatal(string(b), err)\n\t}\n}\n' > reads_test.go
printf 'package stored\n\nimport (\n\t"testing"\n\n\t"example.com/low"\n)\n\nfunc TestStored(t *testing.T) {\n\tif low.Answer() != 42 {\n\t\tt.Fatal()\n\t}\n}\n' > stored_test.go
echo one > data.txt
{
  echo 'common --repository_cache='"$work/repository-cache"
  grep -E '^(build|test):ci ' "$repo/.bazelrc" | grep -v -E 'config=|run_under|lockfile_mode'
  sed -n '/echo "common --remote_cache/,/>> "\$HOME/p' "$repo/.github/actions/setup-bazel/remote-cache.sh" | sed -n 's/^ *echo "\(.*\)"$/\1/p' | sed 's/\$grpc/127.0.0.1:9092/'
} > .bazelrc
cat .bazelrc
flags=(--config=ci --remote_download_minimal --nobuild_runfile_links --jobs=8)

s3() { # <data directory>
  docker rm -f s3 >/dev/null 2>&1
  docker run -d --name s3 --user "$(id -u):$(id -g)" -p 9000:9000 -v "$1:/data" -e MINIO_ROOT_USER=scratchkey -e MINIO_ROOT_PASSWORD=scratchsecret quay.io/minio/minio server /data >/dev/null
  until curl -fsS http://127.0.0.1:9000/minio/health/live; do sleep 0.5; done
  docker exec s3 mc alias set l http://127.0.0.1:9000 scratchkey scratchsecret >/dev/null
  docker exec s3 mc mb --ignore-existing l/cache >/dev/null
}
proxy=
start_proxy() { # <local directory> <log> [flag]
  "$work/bazel-remote" --dir="$1" --max_size=5 --storage_mode=zstd --grpc_address=127.0.0.1:9092 --http_address=127.0.0.1:9093 \
    --num_uploaders=16 --s3.auth_method=access_key --s3.region=auto --s3.bucket=cache --s3.endpoint=127.0.0.1:9000 --s3.disable_ssl \
    --s3.access_key_id=scratchkey --s3.secret_access_key=scratchsecret --s3.prefix=main ${3:+"$3"} > "$2" 2>&1 &
  proxy=$!
  until (exec 3<>/dev/tcp/127.0.0.1/9092) 2>/dev/null; do sleep 0.2; done
}
stop_proxy() { kill "$proxy"; wait "$proxy" 2>/dev/null; }

mkdir -p "$work/s3-full"
s3 "$work/s3-full"
start_proxy "$work/proxy-full" "$work/proxy-full.log"
bazel --output_base="$work/first" test "${flags[@]}" //... || exit 1
sum() { sha256sum "$1" | cut -d' ' -f1; }
bin=$(bazel --output_base="$work/first" info --config=ci bazel-bin)
logs=$(bazel --output_base="$work/first" info --config=ci bazel-testlogs)
declare -A lost=(
  [compile-input]=$(sum "$bin/low.x")
  [test-input]=$(sum "$bin/reads_test_/reads_test")
  [test-log]=$(sum "$logs/stored_test/test.log")
)
bazel --output_base="$work/first" shutdown
sleep 15 # the proxy's uploads
stop_proxy
docker rm -f s3 >/dev/null

result=0
for case in none compile-input test-input test-log; do
  for flag in '' --disable_grpc_ac_deps_check; do
    name=$case${flag:+-unchecked}
    rm -rf "$work/s3-now"; cp -a "$work/s3-full" "$work/s3-now"
    s3 "$work/s3-now"
    if [[ $case != none ]]; then
      blob=${lost[$case]}
      docker exec s3 mc stat "l/cache/main/cas.v2/${blob:0:2}/$blob" >/dev/null || { echo "$name: the blob was never stored"; exit 1; }
      docker exec s3 mc rm "l/cache/main/cas.v2/${blob:0:2}/$blob" >/dev/null
    fi
    # What must run now: the compile of high and the run of reads_test. The rest is stored.
    printf 'package high\n\nimport "example.com/low"\n\n// %s\nfunc Twice() int { return 2 * low.Answer() }\n\nfunc Thrice() int { return 3 * low.Answer() }\n' "$name" > high.go
    echo "$name" > data.txt
    start_proxy "$work/proxy-$name" "$work/proxy-$name.log" $flag
    bazel --output_base="$work/base-$name" test "${flags[@]}" //... --build_event_json_file="$work/$name.json" > "$work/$name.log" 2>&1
    status=$?
    bazel --output_base="$work/base-$name" shutdown
    stop_proxy
    echo "=== $name: exit $status"
    grep -E 'processes:|Executed|PASSED|FAILED|ewind|evict|ost input|ERROR|WARNING|not found|retry' "$work/$name.log" | cut -c1-300
    grep -E 'GRPC (AC GET|CAS HEAD|BYTESTREAM READ|CAS GET).*NOT FOUND|S3 (DOWNLOAD|CONTAINS).*(not exist|NOT FOUND|NoSuchKey)' "$work/proxy-$name.log" | grep -c "${blob:-none}" | sed 's/^/calls that did not find the lost file: /'
    [[ $status == 0 ]] || result=1
  done
done
exit "$result"
