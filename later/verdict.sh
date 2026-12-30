#!/usr/bin/env bash
# verdict.sh <run>...: collects each run that has ended and prints one line per job
F=/legion/scratch/tmp/tester/cfinal
for R in "$@"; do
  bash /legion/scratch/tmp/tester/runev.sh "$R" "$F/run-$R" > "$F/collect-$R.log" 2>&1
  echo "=== $R"
  find "$F/run-$R" -name report.json | sort | while read -r f; do n=${f#"$F/run-$R/tester-"}; printf '%s | %s\n' "${n%%/*}" "$(jq -r '[.results[]?|"\(.name) \(.verdict) \((.reason // "")|split("\n")[0])"]|join(" ;; ")' "$f" </dev/null | cut -c1-420)"; done
done
