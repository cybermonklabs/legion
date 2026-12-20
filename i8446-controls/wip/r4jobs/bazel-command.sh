# INFRA-8446 round 4's Bazel Job at the final head: each label, with no --test_filter, then the tree
# aggregates check. The Job passes only when every label passed with no skip but its own gVisor check's,
# the check passed, listener_group1_test's log holds row 274's PASS line and some label's log holds
# each row test's PASS line.
STORE_PREFIX=bazel
head=@FINAL_HEAD@
labels=(@LABELS@)
rows=(@ROW_TESTS@)
gv=(@GVISOR_SKIPS@)
row274=TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet
work=$TMPDIR/i8446-bazel
bin=$work/bin
home=$work/bazelisk
mkdir -p "$art/testlogs" "$bin"
begin "$head"

# Bazelisk and Bazel as .github/actions/setup-bazel installs them: each the row of
# .github/ci-tools.yaml, fetched by .github/scripts/ci-tools.sh and held to the row's digest, with
# the Bazel that .bazelversion pins put in bazelisk's own cache, so bazelisk downloads nothing.
start=$SECONDS
(
	set -euo pipefail
	. .github/scripts/ci-tools.sh
	case $(uname -m) in
	x86_64) bazelisk_row=bazelisk bazel_row=bazel machine=x86_64 ;;
	aarch64 | arm64) bazelisk_row=bazelisk-aarch64 bazel_row=bazel-aarch64 machine=arm64 ;;
	*)
		echo "i8446: .github/ci-tools.yaml holds no bazelisk row for $(uname -m)"
		exit 1
		;;
	esac
	version=$(ci_tools_field "$bazel_row" version)
	pinned=$(tr -d '[:space:]' <.bazelversion)
	[ "$pinned" = "$version" ] || {
		echo "i8446: .bazelversion pins $pinned and the $bazel_row row is $version"
		exit 1
	}
	ci_tools_fetch "$bazelisk_row" "$bin/bazel"
	chmod +x "$bin/bazel"
	digest=$(ci_tools_digest "$bazel_row")
	mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
	ci_tools_fetch "$bazel_row" "$home/downloads/sha256/$digest/bin/bazel"
	chmod +x "$home/downloads/sha256/$digest/bin/bazel"
	printf '%s' "$digest" >"$home/downloads/metadata/bazelbuild/bazel-$version-linux-$machine"
	printf '%s\n' "$digest" >"$work/bazel-digest"
	echo "i8446: bazelisk $(ci_tools_field "$bazelisk_row" version) as $bin/bazel, Bazel $version (sha256 $digest) from its row"
) >"$art/logs/bazel-install.log" 2>&1
code=$?
store "$art/logs/bazel-install.log"
record "bazelisk and Bazel from .github/ci-tools.yaml" "$code" "$((SECONDS - start))" "$(tail -n 1 "$art/logs/bazel-install.log")"
if [ "$code" != 0 ]; then
	misses=$((misses + 1))
	verdict
	exit 1
fi
export BAZELISK_HOME=$home
BAZELISK_VERIFY_SHA256=$(<"$work/bazel-digest")
export BAZELISK_VERIFY_SHA256
export BAZEL=$bin/bazel

start=$SECONDS
# gVisor answers linux-sandbox's ioctl "Inappropriate ioctl for device", so the actions run under
# processwrapper-sandbox, which declares the same inputs.
cmd=("$BAZEL" test --config=ci --nocache_test_results --local_resources=cpu=7 --spawn_strategy=processwrapper-sandbox,local
	--build_event_json_file="$art/bep.json" "${labels[@]}")
{
	printf 'i8446: %s\n' "${cmd[*]@Q}"
	"${cmd[@]}"
} >"$art/logs/bazel-test.log" 2>&1
code=$?
store "$art/logs/bazel-test.log"
store "$art/bep.json"
[ "$code" = 0 ] || misses=$((misses + 1))
record "bazel test (${#labels[@]} labels)" "$code" "$((SECONDS - start))" "$(grep -aE '^//packages/' "$art/logs/bazel-test.log" | tr -s ' ' | paste -sd ';')"

start=$SECONDS
logs=$("$BAZEL" info --config=ci bazel-testlogs 2>"$art/logs/bazel-info.log")
code=$?
store "$art/logs/bazel-info.log"
echo "bazel-testlogs: $logs" | tee -a "$art/logs/testlogs.txt"
if [ "$code" = 0 ] && [ -n "$logs" ]; then
	record "bazel info --config=ci bazel-testlogs" "$code" "$((SECONDS - start))" "$logs"
else
	misses=$((misses + 1))
	record "bazel info --config=ci bazel-testlogs" "$code" "$((SECONDS - start))" "no test log root (logs/bazel-info.log)"
fi
# .bazelrc writes no bazel-* link and --test_output=errors keeps PASS lines off the console, so each
# label's own test.log and test.xml (one per shard, where it has shards) are the evidence.
for label in "${labels[@]}"; do
	pkg=${label#//}
	pkg=${pkg%%:*}
	target=${label##*:}
	if ! grep -aqE "^$label +PASSED" "$art/logs/bazel-test.log"; then
		miss "$label" result "bazel test printed no PASSED line for it: $(grep -aE "^$label " "$art/logs/bazel-test.log" | tr -s ' ' | paste -sd ';')"
	fi
	if [ ! -d "$logs/$pkg/$target" ]; then
		miss "$label" logs "no test log directory"
		continue
	fi
	while IFS= read -r f; do
		rel=${f#"$logs/$pkg/$target/"}
		dest=$art/testlogs/$target/$rel
		mkdir -p "$(dirname "$dest")"
		cp "$f" "$dest"
		store "$dest"
		echo "$label: copied $rel" >>"$art/logs/testlogs.txt"
	done < <(find "$logs/$pkg/$target" \( -name test.log -o -name test.xml \) -type f | sort)
	if ! find "$art/testlogs/$target" -name test.log -type f | grep -q .; then
		miss "$label" logs "no test.log"
		continue
	fi
	counts=$(find "$art/testlogs/$target" -name test.xml -type f -exec grep -ohE '<testsuite [^>]*>' {} + |
		grep -oE '(tests|failures|errors|skipped)="[0-9]+"' | awk -F'"' '{ split($1, k, "="); s[k[1]] += $2 } END { printf "tests=%d failures=%d errors=%d skipped=%d", s["tests"], s["failures"], s["errors"], s["skipped"] }')
	# The log's result lines carry test2json's marker byte before "---", so these reads are not
	# anchored at the line's start.
	failed=$(find "$art/testlogs/$target" -name test.log -type f -exec cat {} + | grep -aoE -- '--- FAIL: [^ ]+' | cut -d' ' -f3 | sort -u | paste -sd ' ')
	panics=$(find "$art/testlogs/$target" -name test.log -type f -exec cat {} + | grep -acE '^panic: |WARNING: DATA RACE')
	owed='' odd=''
	for t in $(find "$art/testlogs/$target" -name test.log -type f -exec cat {} + | grep -aoE -- '--- SKIP: [^ ]+' | cut -d' ' -f3 | sort -u); do
		case " ${gv[*]} " in
		*" $t "*) owed+=" $t" ;;
		*) odd+=" $t" ;;
		esac
	done
	[ -z "$odd" ] || misses=$((misses + 1))
	record "$label" logs 0 "test.xml $counts; failed:${failed:+ }${failed:-none}; panic or race lines: $panics; skipped by their own gVisor check, owed to the hosted run:${owed:- none}; skipped, so not run:${odd:- none}"
done

group1=(-name test.log -path "$art/testlogs/listener_group1_test/*")
row274_pass=$(find "$art/testlogs" "${group1[@]}" -type f -exec cat {} + 2>/dev/null | grep -ac -- "--- PASS: $row274 ")
row274_fail=$(find "$art/testlogs" "${group1[@]}" -type f -exec cat {} + 2>/dev/null | grep -ac -- "--- FAIL: $row274 ")
if [ "$row274_pass" -ge 1 ] && [ "$row274_fail" = 0 ]; then
	record "row 274 in listener_group1_test" logs 0 "PASS lines $row274_pass, FAIL lines 0"
else
	miss "row 274 in listener_group1_test" logs "PASS lines $row274_pass, FAIL lines $row274_fail"
fi
for t in "${rows[@]}"; do
	where=$(grep -alr --include=test.log -- "--- PASS: $t " "$art/testlogs" | sed "s|^$art/testlogs/||; s|/.*||" | sort -u | paste -sd ' ')
	if [ -n "$where" ]; then
		record "row test $t" logs 0 "PASS line in: $where"
	else
		miss "row test $t" logs "no label's test.log holds its PASS line"
	fi
done
store "$art/logs/testlogs.txt"

start=$SECONDS
bazel/tree-aggregates.sh --check >"$art/logs/tree-aggregates.log" 2>&1
code=$?
store "$art/logs/tree-aggregates.log"
[ "$code" = 0 ] || misses=$((misses + 1))
record "bazel/tree-aggregates.sh --check" "$code" "$((SECONDS - start))" "$(tail -n 1 "$art/logs/tree-aggregates.log")"

verdict
