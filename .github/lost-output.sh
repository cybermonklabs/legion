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

curl -fsSL -o "$work/weed.tar.gz" https://github.com/seaweedfs/seaweedfs/releases/download/3.97/linux_amd64.tar.gz
echo "a5b73384efb1b3848e8ba464420475b2e0c12c17c32d7939546cd496728849a7  $work/weed.tar.gz" | sha256sum -c - || exit 1
tar -C "$work" -xzf "$work/weed.tar.gz" weed
mkdir -p "$work/s3"
echo '{"identities":[{"name":"scratch","credentials":[{"accessKey":"scratchkey","secretKey":"scratchsecret"}],"actions":["Admin","Read","Write","List","Tagging"]}]}' > "$work/s3.json"
"$work/weed" server -dir="$work/s3" -ip=127.0.0.1 -s3 -s3.config="$work/s3.json" -volume.max=0 -master.volumeSizeLimitMB=128 > "$work/weed.log" 2>&1 &
export AWS_ACCESS_KEY_ID=scratchkey AWS_SECRET_ACCESS_KEY=scratchsecret AWS_DEFAULT_REGION=us-east-1 AWS_EC2_METADATA_DISABLED=true
s3() { timeout 60 aws --endpoint-url http://127.0.0.1:8333 "$@"; }
for _ in $(seq 60); do s3 s3 mb s3://cache > /dev/null 2>&1 && break; sleep 1; done
s3 s3 ls | grep -q cache || { tail -n 30 "$work/weed.log"; exit 1; }
proxy=
start_proxy() { # <local directory> <log> [flag]
  "$work/bazel-remote" --dir="$1" --max_size=5 --storage_mode=zstd --grpc_address=127.0.0.1:9092 --http_address=127.0.0.1:9093 \
    --num_uploaders=16 --s3.auth_method=access_key --s3.region=us-east-1 --s3.bucket=cache --s3.endpoint=127.0.0.1:8333 --s3.disable_ssl \
    --s3.access_key_id=scratchkey --s3.secret_access_key=scratchsecret --s3.prefix=main ${3:+"$3"} > "$2" 2>&1 &
  proxy=$!
  for _ in $(seq 100); do (exec 3<>/dev/tcp/127.0.0.1/9092) 2>/dev/null && return; sleep 0.2; done
  echo 'the proxy did not start'; tail -n 20 "$2"; exit 1
}
stop_proxy() { kill "$proxy"; wait "$proxy" 2>/dev/null; }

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
s3 s3 ls --recursive --summarize s3://cache | tail -n 2

result=0
for case in none compile-input test-input test-log; do
  for flag in '' --disable_grpc_ac_deps_check; do
    name=$case${flag:+-unchecked}
    if [[ $case != none ]]; then
      blob=${lost[$case]}
      object=s3://cache/main/cas.v2/${blob:0:2}/$blob
      s3 s3 cp --quiet "$object" "$work/kept" || { echo "$name: the file was never stored"; exit 1; }
      s3 s3 rm --quiet "$object"
      if s3 s3 cp --quiet "$object" - > /dev/null 2>&1; then echo "$name: the file is still there"; exit 1; fi
    fi
    # What must run now: the compile of high and the run of reads_test. The rest is stored.
    printf 'package high\n\nimport "example.com/low"\n\n// %s\nfunc Twice() int { return 2 * low.Answer() }\n\nfunc Thrice() int { return 3 * low.Answer() }\n' "$name" > high.go
    echo "$name" > data.txt
    start_proxy "$work/proxy-$name" "$work/proxy-$name.log" $flag
    bazel --output_base="$work/base-$name" test "${flags[@]}" //... --build_event_json_file="$work/$name.json" > "$work/$name.log" 2>&1
    status=$?
    bazel --output_base="$work/base-$name" shutdown
    sleep 5
    stop_proxy
    echo "=== $name: exit $status"
    grep -E 'processes:|Executed|PASSED|FAILED|ewind|evict|ost input|ERROR|WARNING|not found|retry' "$work/$name.log" | cut -c1-300
    grep -E 'GRPC (AC GET|CAS HEAD|BYTESTREAM READ|CAS GET).*NOT FOUND|S3 (DOWNLOAD|CONTAINS).*(not exist|NOT FOUND|NoSuchKey)' "$work/proxy-$name.log" | grep -c "${blob:-none}" | sed 's/^/calls that did not find the lost file: /'
    if [[ $case != none ]]; then
      if s3 s3 cp --quiet "$object" - > /dev/null 2>&1; then echo "the lost file is stored again"; else echo "the lost file is still missing"; fi
      s3 s3 cp --quiet "$work/kept" "$object"
    fi
    [[ $status == 0 ]] || result=1
  done
done
exit "$result"
