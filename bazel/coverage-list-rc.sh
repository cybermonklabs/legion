# shellcheck shell=bash
# shellcheck disable=SC2154 # tool and work are coverage-list.test.sh's, which sources this file
# The configuration reader's cases of coverage-list.test.sh, which sources this file: the options a
# test command with --config=smoke reads (Checkout.expand) from .bazelrc, and the same from a file
# .bazelrc imports (`import %workspace%/<path>`); an import of a missing file fails rather than
# read as no configuration, and a checkout with no .bazelrc reads none. Each case's checkout is an
# rc file alone, under the harness's $work. It uses the harness's $tool and $work, and
# test-lib.sh's check, is and contains.

# smoke_options <root>: the options a test command with --config=smoke reads in that checkout, as
# the lists read them (Checkout.expand).
smoke_options() {
  python3 - "$tool" "$1" <<'PY'
import importlib.util
import sys

spec = importlib.util.spec_from_file_location("coverage_list", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
print(" ".join(module.Checkout(sys.argv[2]).expand(["--config=smoke"])))
PY
}

rc_checkouts="$work/rc"
mkdir -p "$rc_checkouts/whole" "$rc_checkouts/imported/bazel/rc"
printf '# The Go tags a unit can name.\nbuild:smoke --@rules_go//go/config:tags=smoke\nbuild:race --@rules_go//go/config:race\n' \
  > "$rc_checkouts/whole/.bazelrc"
cp "$rc_checkouts/whole/.bazelrc" "$rc_checkouts/imported/bazel/rc/go.bazelrc"
printf '# The Go configurations.\nimport %%workspace%%/bazel/rc/go.bazelrc\n' > "$rc_checkouts/imported/.bazelrc"

echo "case: a configuration of a file .bazelrc imports reads as one in .bazelrc itself"
whole=$(smoke_options "$rc_checkouts/whole")
check "--config=smoke reads the smoke tag from .bazelrc" "$(is "$whole" "--@rules_go//go/config:tags=smoke")"
check "and the same from the file .bazelrc imports" "$(is "$(smoke_options "$rc_checkouts/imported")" "$whole")"
rm "$rc_checkouts/imported/bazel/rc/go.bazelrc"
status=0
gone=$(smoke_options "$rc_checkouts/imported" 2> "$work/err") || status=$?
check "an import of a file that is gone fails, rather than read as no configuration" "$(is "$status" 1)"
check "names the import and the missing file" \
  "$(contains "$(cat "$work/err")" "imported/.bazelrc imports .*imported/bazel/rc/go.bazelrc, which is not a file of the checkout")"
check "and prints no options" "$(is "$gone" "")"
rm "$rc_checkouts/imported/.bazelrc"
check "a checkout with no .bazelrc reads no configuration" "$(is "$(smoke_options "$rc_checkouts/imported")" "")"
