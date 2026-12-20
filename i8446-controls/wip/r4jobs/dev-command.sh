# INFRA-8446 round 4's development Job at a control commit (the final head plus i8446-controls/
# alone): each selected arm of a control manifest, or each selected row of W4's mutations.tsv, once,
# under -race where the test's Bazel target sets race = "on", with Verification v24's prints before
# each go test call. It makes no control record; the tester's recording series makes those. A race
# report, a build failure, or a panic that the arm does not want is invalid, never caught.
# results.tsv holds a line per arm or mutation.
STORE_PREFIX=dev
ctl=@CONTROL_COMMIT@
head=@FINAL_HEAD@
mode=@MODE@
only=(@ONLY@)
w1=@W1@
src=$PWD
here=$src/i8446-controls
table=$here/@MANIFEST@
work=$TMPDIR/i8446-dev
results=$art/results.tsv
gvisor=$work/gvisor-skips.txt
declare -A hit=()
mkdir -p "$art/logs/runs" "$art/overlays" "$work/trees"
begin "$ctl"
sort -u "$here/gvisor-skips.txt" >"$gvisor"
printf 'kind\tid\tarm\ttest\ttarget\trace\toutcome\texit\tseconds\tdetail\n' >"$results"

parent=$(git cat-file -p HEAD | sed -n 's/^parent //p')
if git fetch -q --depth 1 origin "$head"; then
	outside=$(git diff --name-only "$head" HEAD | grep -v '^i8446-controls/')
else
	outside="(the fetch of $head failed)"
fi
{
	echo "control commit $ctl, its parent $parent, its files outside i8446-controls/: ${outside:-none}"
	echo "forced-run.sh sha256 $(sha256sum <"$here/forced-run.sh" | cut -d' ' -f1)"
	echo "mode $mode, table ${table#"$src"/}, selection ${only[*]:-all}, W1 table run: $w1"
} | tee "$art/control.txt"
store "$art/control.txt"
if [ "$parent" != "$head" ] || [ -n "$outside" ]; then
	record "control commit" refused 0 "it is not $head plus i8446-controls/ alone"
	exit 2
fi

tree_dir() { printf '%s/trees/%s' "$work" "${1:0:12}"; }

# fetch_tree <commit> <ref>: a worktree of <commit>, fetched as <ref> from origin.
fetch_tree() {
	local dir got n
	dir=$(tree_dir "$1")
	for n in 1 2 3; do
		git -C "$src" fetch -q --depth 1 origin "$2" && break
		[ "$n" = 3 ] && return 1
		sleep 15
	done
	got=$(git -C "$src" rev-parse 'FETCH_HEAD^{commit}') || return 1
	[ "$got" = "$1" ] || {
		echo "i8446: $2 is $got, not $1"
		return 1
	}
	[ -d "$dir" ] || git -C "$src" worktree add -q --detach "$dir" "$1" || return 1
	[ "$(git -C "$dir" rev-parse HEAD)" = "$1" ]
}

# overlay <id> <arm> <tree dir>: checks each input of the arm against the tree and its copy here,
# and writes the arm's overlay JSON; prints its path. Exit 1 when an input does not match.
overlay() {
	local json=$art/overlays/$1/$2/$1.json bad=0 sep='' i a path want copy copysum got
	mkdir -p "${json%/*}"
	{
		printf '{\n  "Replace": {'
		while IFS=$'\t' read -r i a path want copy copysum; do
			[ "$i" = "$1" ] && [ "$a" = "$2" ] || continue
			if [ "$want" = absent ]; then
				[ ! -e "$3/$path" ] || {
					echo "i8446: $1 $2: the tree holds $path, which the overlay adds" >&2
					bad=1
				}
			else
				got=$(sha256sum <"$3/$path" | cut -d' ' -f1)
				[ "$got" = "$want" ] || {
					echo "i8446: $1 $2: $path has sha256 $got, want $want" >&2
					bad=1
				}
			fi
			got=$(sha256sum <"$here/$copy" | cut -d' ' -f1)
			[ "$got" = "$copysum" ] || {
				echo "i8446: $1 $2: $copy has sha256 $got, want $copysum" >&2
				bad=1
			}
			printf '%s\n    "%s": "%s"' "$sep" "$3/$path" "$here/$copy"
			sep=','
		done < <(tail -n +2 "$here/inputs.tsv")
		printf '\n  }\n}\n'
	} >"$json"
	echo "$json"
	return "$bad"
}

# target_info <tree dir> <package> <test> [<file>...]: sets t_label, t_race and t_attrs from the
# package's BUILD.bazel and test_groups.bzl at that tree: the race attribute of the package's
# go_test, which builds the test's file by default, and the part whose group names the test. It
# fails, with t_attrs saying why, for a test outside that default build (a //go:build file:
# natslive, serverchange, !race), whose target is not the go_test's. The files are the arm's copies,
# read before the tree's, since they replace or add test files.
target_info() {
	local dir=$1 pkg=$2 test=$3 build base file tag groups g total part
	shift 3
	build=$dir/packages/envoy/$pkg/BUILD.bazel
	base=${pkg##*/}_test
	t_label=//packages/envoy/$pkg:$base t_race='' t_attrs=''
	[ -f "$build" ] || {
		t_attrs="no $build"
		return 1
	}
	t_attrs=$(awk -v n="$base" '
		/^go_test\(/ { inb = 1; buf = ""; hit = 0; next }
		inb && $0 ~ "^    name = \"" n "\"," { hit = 1 }
		inb && /^    (race|gotags|env_inherit|env) = / { a = $0; sub(/^    /, "", a); sub(/,? *(# keep)?$/, "", a); buf = buf (buf == "" ? "" : "; ") a }
		inb && /^\)/ { if (hit) { print (buf == "" ? "race absent" : buf); found = 1; exit } inb = 0 }
		END { if (!found) exit 1 }
	' "$build") || {
		t_attrs="no go_test named $base in ${build#"$dir"/}"
		return 1
	}
	case $t_attrs in *'race = "on"'*) t_race=on ;; *) t_race=off ;; esac
	file=$(grep -lE "^func $test\(t \*testing\.T\)" "$@" "$dir/packages/envoy/$pkg"/*_test.go 2>/dev/null | head -n 1)
	[ -n "$file" ] || {
		t_attrs+="; no func $test in the arm's copies or in $pkg"
		return 1
	}
	tag=$(grep -m 1 '^//go:build ' "$file")
	[ -z "$tag" ] || {
		t_attrs+="; $test is in ${file##*/}, a '$tag' file, outside the go_test's default build"
		return 1
	}
	groups=$dir/packages/envoy/$pkg/test_groups.bzl
	if [ -f "$groups" ]; then
		g=$(awk -v t="\"$test\"" '/^GROUPS = \[/ { on = 1; next } on && /^    \[/ { n++ } on && index($0, t) { print n; exit } on && /^\]/ { exit }' "$groups")
		total=$(awk '/^GROUPS = \[/ { on = 1; next } on && /^    \[/ { n++ } on && /^\]/ { print n; exit }' "$groups")
		part=${pkg##*/}_group${g}_test
		if [ -n "$g" ] && [ "$g" -lt "$total" ] && grep -q "^    name = \"$part\"," "$build"; then
			t_label=//packages/envoy/$pkg:$part
			t_attrs+="; $part runs it (GROUPS[$((g - 1))]) on ${base}'s binary"
		fi
	fi
	return 0
}

ci_env_names() { # <tree dir>: the variables that .bazelrc's test --test_env lines pass, ci's among them
	grep -E '^test(:ci)? --test_env=' "$1/.bazelrc" | sed -E 's/^test(:ci)? --test_env=([A-Za-z_][A-Za-z0-9_]*).*/\2/' | sort -u | paste -sd ' '
}

picked() { # <id> <arm>: whether the selection names the row; an empty selection names every row
	local w
	[ "${#only[@]}" = 0 ] && return 0
	for w in "${only[@]}"; do
		case $w in
		"$1" | "$1:$2")
			hit[$w]=1
			return 0
			;;
		esac
	done
	return 1
}

result() { # <kind> <id> <arm> <test> <target> <race> <outcome> <exit> <seconds> <detail>
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$@" >>"$results"
	store "$results"
	case $7 in wanted | caught) ;; *) misses=$((misses + 1)) ;; esac
	record "$1 $2 $3" "$8" "$9" "outcome=$7; test=$4; target=$5; race=$6; ${10}"
}

# control <manifest fields>: the arm's one run, through forced-run.sh, with -race added to its flags
# where its target sets race = "on" and with no cmdtest variable, as a control's run takes them.
control() {
	local id=$1 arm=$2 tree=$3 pkg=$5 test=$6 timeout=$7 guard=$8 env=$9 goflags=${10} want=${11} text=${12}
	local dir json copies envs e run_goflags flags ci log start code line outcome detail
	dir=$(tree_dir "$tree")
	start=$SECONDS
	if ! json=$(overlay "$id" "$arm" "$dir" 2>>"$art/logs/inputs.txt"); then
		store "$art/logs/inputs.txt"
		result control "$id" "$arm" "$test" - - invalid input 0 "an overlay input does not match its tree (logs/inputs.txt); not run"
		return
	fi
	store "$json"
	mapfile -t copies < <(awk -F'\t' -v i="$id" -v a="$arm" -v h="$here" 'NR > 1 && $1 == i && $2 == a { print h "/" $5 }' "$here/inputs.tsv")
	if ! target_info "$dir" "$pkg" "$test" "${copies[@]}"; then
		result control "$id" "$arm" "$test" "$t_label" - invalid target 0 "$t_attrs; not run"
		return
	fi
	envs=()
	[ "$env" = - ] || read -r -a envs <<<"$env"
	# An env value @overlay names the arm's own overlay, for a plant that must reach a child listener.
	envs=("${envs[@]//@overlay/$json}")
	for e in "${envs[@]}"; do
		case $e in
		GOFLAGS=*-race*)
			result control "$id" "$arm" "$test" "$t_label" "$t_race" invalid env 0 "its env sets $e, which a child cmdtest builds would take; not run"
			return
			;;
		esac
	done
	run_goflags=$goflags
	if [ "$t_race" = on ]; then
		run_goflags="-race $goflags"
		envs+=(CGO_ENABLED=1)
	fi
	flags=(--timeout "$timeout")
	[ "$guard" = no-guard ] && flags=(--no-guard "${flags[@]}")
	ci=$(ci_env_names "$dir")
	log=$art/logs/runs/$id.$arm.log
	{
		printf 'i8446: start %s, tree %s at %s, control commit %s\n' "$(date -u +%FT%TZ)" "$tree" "$dir" "$ctl"
		printf 'i8446: target %s: %s; this run: race %s\n' "$t_label" "$t_attrs" "$t_race"
		(cd "$dir/packages/envoy" && env -u ENVOY_TEST_BINARIES -u ENVOY_TEST_GO_OVERLAY "${envs[@]}" FORCED_RUN_GOFLAGS="$run_goflags" \
			bash -c "$(declare -f env_prints); env_prints $ci")
		printf 'FORCED_CMD, from %s (%s): ' "$dir" "$tree"
		printf '%q ' env -u ENVOY_TEST_BINARIES -u ENVOY_TEST_GO_OVERLAY "${envs[@]}" FORCED_RUN_GOFLAGS="$run_goflags" \
			bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json"
		printf '\n'
		(cd "$dir" && env -u ENVOY_TEST_BINARIES -u ENVOY_TEST_GO_OVERLAY "${envs[@]}" FORCED_RUN_GOFLAGS="$run_goflags" \
			bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json")
	} >"$log" 2>&1 </dev/null
	code=$?
	store "$log"
	line=$(grep '^forced-run: exit ' "$log" | tail -n 1)
	if grep -q '^WARNING: DATA RACE' "$log"; then
		outcome=invalid detail="race report"
	elif grep -qF '[build failed]' "$log"; then
		outcome=invalid detail="build failed"
	elif [ "$code" != "$want" ]; then
		outcome=other detail="want $want"
	elif [ "$want" = 2 ] && ! grep -v -e '^FORCED_CMD' -e '^forced-run: ' -e '^i8446: ' "$log" | grep -qF -- "$text"; then
		outcome=invalid detail="exit 2 without the recorded text"
	else
		outcome=wanted detail="want $want"
	fi
	result control "$id" "$arm" "$test" "$t_label" "$t_race" "$outcome" "$code" "$((SECONDS - start))" "$detail; $line"
}

unquote() { # <field>: a field of Go's csv writer, which quotes one that holds a quote
	local v=$1
	if [[ $v == \"*\" ]]; then
		v=${v:1:${#v}-2}
		v=${v//\"\"/\"}
	fi
	printf '%s' "$v"
}

# mutation <mutations.tsv fields>: the mutant's one run, l20's command with -v, with its overlay in
# ENVOY_TEST_GO_OVERLAY too, so that its plant reaches a child the test builds, as a planted run's.
mutation() {
	local id=$1 kind=$2 mhead=$3 file=$4 fsum=$6 msum=$7 test=$8 tfile=${10} tsum=${11}
	local failure fail_text change copy pkg stale='' json diffs envs goflags cmd ci log start code outcome detail
	failure=$(unquote "$9")
	change=$(unquote "${13}")
	fail_text=${failure%%\%*}
	start=$SECONDS
	copy=$here/mutations/$id/${file##*/}
	[ "$mhead" = "$head" ] || stale+="generated at $mhead, not $head; "
	[ "$test" != TBD ] || stale+="names no test; "
	[ "$failure" != TBD ] && [ -n "$fail_text" ] || stale+="names no failure text; "
	case $file in
	packages/envoy/*/*) ;;
	*) stale+="$file is no package file of packages/envoy; " ;;
	esac
	case $tfile in
	packages/envoy/*/*_test.go) ;;
	*) stale+="its test file $tfile is no test file of packages/envoy; " ;;
	esac
	[ "$(sha256sum <"$src/$file" | cut -d' ' -f1)" = "$fsum" ] || stale+="$file differs from the row's sha256; "
	[ -f "$copy" ] && [ "$(sha256sum <"$copy" | cut -d' ' -f1)" = "$msum" ] || stale+="${copy#"$src"/} is missing or differs from the row's sha256; "
	if cmp -s "$src/$file" "$copy"; then stale+="the mutant equals the head's file; "; fi
	if [ "$tfile" != TBD ] && [ "$(sha256sum <"$src/$tfile" | cut -d' ' -f1)" != "$tsum" ]; then
		stale+="$tfile differs from the row's sha256; "
	fi
	if [ -n "$stale" ]; then
		result mutation "$id" "$kind" "$test" - - stale - 0 "${stale%; }; not run"
		return
	fi
	# The named test's package, which can be another than the mutated file's (a bus change that a
	# listener test catches).
	pkg=${tfile#packages/envoy/}
	pkg=${pkg%/*}
	if ! target_info "$src" "$pkg" "$test"; then
		result mutation "$id" "$kind" "$test" "$t_label" - invalid target 0 "$t_attrs; not run"
		return
	fi
	json=$art/overlays/mutations/$id.json
	mkdir -p "${json%/*}"
	printf '{\n  "Replace": {\n    "%s": "%s"\n  }\n}\n' "$src/$file" "$copy" >"$json"
	store "$json"
	diff -u "$src/$file" "$copy" >"$art/logs/runs/$id.diff"
	store "$art/logs/runs/$id.diff"
	diffs=$(awk 'NR > 2 && /^\+/ { p++ } NR > 2 && /^-/ { m++ } END { printf "+%d -%d lines", p, m }' "$art/logs/runs/$id.diff")
	envs=(ENVOY_TEST_GO_OVERLAY="$json")
	goflags=(-p=1 -count=1 -parallel=2 -timeout 3m)
	# A listener test builds child listeners under -race, which takes longer than the bus's 3m.
	[ "$pkg" = cmd/listener ] && goflags=(-p=1 -count=1 -parallel=2 -timeout 15m)
	if [ "$t_race" = on ]; then
		envs+=(CGO_ENABLED=1)
		goflags=(-race "${goflags[@]}")
	fi
	cmd=(go test "${goflags[@]}" "-overlay=$json" -run "^$test\$" -v "./$pkg/")
	ci=$(ci_env_names "$src")
	log=$art/logs/runs/$id.log
	{
		printf 'i8446: start %s, mutation %s (%s) of %s line %s at %s: %s\n' "$(date -u +%FT%TZ)" "$id" "$kind" "$file" "$5" "$head" "$change"
		printf 'i8446: target %s: %s; this run: race %s\n' "$t_label" "$t_attrs" "$t_race"
		(cd "$src/packages/envoy" && env -u ENVOY_TEST_BINARIES "${envs[@]}" bash -c "$(declare -f env_prints); env_prints $ci")
		printf 'i8446: in %s: env %s %s\n' "$src/packages/envoy" "${envs[*]@Q}" "${cmd[*]@Q}"
		(cd "$src/packages/envoy" && env -u ENVOY_TEST_BINARIES "${envs[@]}" "${cmd[@]}")
	} >"$log" 2>&1 </dev/null
	code=$?
	store "$log"
	if grep -q '^WARNING: DATA RACE' "$log"; then
		outcome=invalid detail="race report"
	elif grep -q '^panic: ' "$log"; then
		outcome=invalid detail="$(grep -m 1 '^panic: ' "$log")"
	elif grep -qF '[build failed]' "$log" || grep -qF '[setup failed]' "$log"; then
		outcome=invalid detail="build failed"
	elif grep -q "^--- FAIL: $test (" "$log"; then
		if grep -v '^i8446: ' "$log" | grep -qF -- "$fail_text"; then
			outcome=caught detail="failed at its text"
		else
			outcome=failed-other detail="failed, but its output does not hold the row's text: $fail_text"
		fi
	elif grep -q "^--- SKIP: $test (" "$log"; then
		outcome=skipped detail="skipped in this class's pod"
	elif grep -q "^--- PASS: $test (" "$log"; then
		outcome=survived detail="passed"
	else
		outcome=invalid detail="no result line of $test"
	fi
	result mutation "$id" "$kind" "$test" "$t_label" "$t_race" "$outcome" "$code" "$((SECONDS - start))" "$detail; diff $diffs"
}

if [ "$w1" = 1 ]; then
	step "race count=20 W1 table TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext" race-w1-table "$src/packages/envoy" 20 \
		env CGO_ENABLED=1 go test -race -count=20 -timeout 60m -v -run '^TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext$' ./internal/bus/
fi

if [ ! -f "$table" ]; then
	miss "${table#"$src"/}" missing "the control commit holds no such file"
elif [ "$mode" = controls ]; then
	rows=$work/rows.tsv
	: >"$rows"
	while IFS= read -r line; do
		id=${line%%$'\t'*}
		rest=${line#*$'\t'}
		picked "$id" "${rest%%$'\t'*}" && printf '%s\n' "$line" >>"$rows"
	done < <(tail -n +2 "$table")
	trees_ok=1
	while IFS=$'\t' read -r tree ref; do
		if fetch_tree "$tree" "$ref" >>"$art/logs/trees.txt" 2>&1; then
			echo "tree $tree ($ref): $(tree_dir "$tree")" | tee -a "$art/logs/trees.txt"
		else
			echo "tree $tree ($ref): NOT FETCHED" | tee -a "$art/logs/trees.txt"
			trees_ok=0
		fi
	done < <(cut -f 3,4 "$rows" | sort -u)
	store "$art/logs/trees.txt"
	[ "$trees_ok" = 1 ] || miss trees fetch "a tree was not fetched (logs/trees.txt)"
	while IFS=$'\t' read -r -a row; do
		control "${row[@]}"
	done <"$rows"
else
	header=$(head -n 1 "$table")
	if [ "$header" != $'id\tkind\thead\tfile\tline\tfile_sha256\tmutant_sha256\ttest\tfailure_text\ttest_file\ttest_file_sha256\toutcome\tchange' ]; then
		miss "${table#"$src"/}" header "not w4mut's thirteen columns: $header"
	else
		while IFS=$'\t' read -r -a row; do
			picked "${row[0]}" - || continue
			if [ "${row[1]}" = blocked ]; then
				if [ "${#only[@]}" = 0 ]; then
					record "mutation ${row[0]} blocked" - 0 "no overlay; its named plant carries it (${row[12]:-})"
				else
					result mutation "${row[0]}" blocked "${row[7]}" - - blocked - 0 "named, but blocked: it has no overlay"
				fi
				continue
			fi
			mutation "${row[@]}"
		done < <(tail -n +2 "$table")
	fi
fi

for w in "${only[@]}"; do
	[ -n "${hit[$w]:-}" ] || miss "selection $w" none "no row of ${table#"$src"/} is $w"
done

verdict
