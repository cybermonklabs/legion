#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
refusal() {
  if [ "\${GH_DEBUG:-}" = api ]; then cat "\$1" >&2
  else tail -n 1 "\$1" >&2; fi
  exit 1
}
case "\$*" in
  *"--method POST repos/o/r/check-runs"*)
    # post-check-run.sh sends the body as a file, so that a retried post can send it again.
    n=\$(find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l)
    body=
    while [ \$# -gt 0 ]; do
      case \$1 in --input) body=\$2 ;; esac
      shift
    done
    cp "\$body" "$work/posted.\$n.json"
    if [ -e "$work/post-fails" ]; then refusal "$script_dir/testdata/gh-read/check-run-post.stderr"; fi
    if [ -e "$work/post-transient" ]; then echo "HTTP 502" >&2; exit 1; fi
    echo "https://github.com/o/r/runs/\$n" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

posted() { find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l | tr -d ' '; }
field() { jq -r "$1" "$work/posted.${2:-0}.json"; }

fresh() {
  rm -f "$work"/posted.*.json "$work/calls" "$work/post-fails" "$work/post-transient"
  printf '## The check\n\nrows\n' > "$work/summary.md"
}

post() {
  local -a marker=()
  if [ "$1" != - ]; then marker=("EXTERNAL_ID=$1"); fi
  set +e
  out=$(env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 CHECK_NAME=pr-title CONCLUSION="${2:-success}" TITLE='the title is conventional' \
    SUMMARY_FILE="$work/summary.md" DETAILS_URL=https://github.com/o/r/actions/runs/41 \
    "${marker[@]}" "$script_dir/post-check-run.sh" 2>&1)
  status=$?
  set -e
}

echo "case: called with no marker"
fresh
post -
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the input" "$(contains "$out" 'post-check-run.sh needs EXTERNAL_ID in its environment')"

echo "case: posts the marker it was given"
fresh
post pr-title:41
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "carrying that external_id" "$(is "$(field .external_id)" pr-title:41)"
check "on the head it was given, completed" "$(is "$(field '.head_sha + " " + .status')" 'abc123 completed')"
check "with the summary file's text" "$(contains "$(field .output.summary)" '^rows$')"
check "and says where it posted" "$(contains "$out" '^posted pr-title (success) on abc123: https://github.com/o/r/runs/0$')"

echo "case: posts a neutral conclusion"
fresh
post quality-report:41 neutral
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the neutral conclusion" "$(is "$(field .conclusion)" neutral)"

echo "case: a conclusion it does not post"
fresh
post pr-title:41 cancelled
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the conclusion" "$(contains "$out" "posts success, neutral or failure, not 'cancelled'")"

echo "case: GitHub refuses the post"
fresh
touch "$work/post-fails"
post pr-title:41
check "fails the step" "$(is "$status" 1)"
check "tries the permanent POST once" "$(is "$(posted)" 1)"
check "says so" "$(contains "$out" 'GitHub refused the pr-title check run on abc123 at every attempt gh-read.sh made')"

echo "case: a transient check-run POST exhausts three attempts"
fresh
touch "$work/post-transient"
post pr-title:41
check "fails the step with status 1" "$(is "$status" 1)"
check "sends the body three times" "$(is "$(posted)" 3)"
check "the same body each time" \
  "$(is "$(cmp -s "$work/posted.0.json" "$work/posted.2.json" && echo same)" same)"
check "says so" "$(contains "$out" 'GitHub refused the pr-title check run on abc123 at every attempt gh-read.sh made')"

summary "post-check-run.sh"
