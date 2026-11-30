#!/usr/bin/env bash
# Spike INFRA-6532 (B): the mutant table from the runners' result files.
# Usage: tally.sh <scratch dir holding mutants.results, seed2.results, fuzz.results, classified.txt>
set -uo pipefail
D="$1"
awk '
FILENAME == ARGV[1] { if (NF == 7 && $5 == "ok") { seed[$1] = $6; exist[$1] = $7; fn[$1] = $4 } next }
FILENAME == ARGV[2] { if (seed[$1] != "caught") seed[$1] = $2; next }
FILENAME == ARGV[3] { fuzz[$1] = $2; next }
FILENAME == ARGV[4] { if ($0 !~ /^#/) cls[$1] = $2; next }
END {
	for (m in seed) {
		n++
		s = seed[m]; e = exist[m]
		final = s
		if (s == "missed" && (m in fuzz)) final = (fuzz[m] == "caught") ? "fuzz-caught" : "fuzz-" fuzz[m]
		if (fn[m] == "RepeatedClose") final = "unmodelled"
		count["comparison " final]++
		count["existing " e]++
		if (final ~ /^(fuzz-missed|missed|fuzz-timeout|unmodelled)$/) {
			c = (m in cls) ? cls[m] : "unread"
			count["survivor " c]++
			if (e == "caught") count["survivor " c " but existing tests caught"]++
			if (c == "unread") print "unread survivor:", m > "/dev/stderr"
		}
		caughtCmp = (final == "caught" || final == "timeout" || final == "fuzz-caught")
		caughtEx = (e == "caught" || e == "timeout")
		count["cross comparison=" (caughtCmp ? "yes" : "no") " existing=" (caughtEx ? "yes" : "no")]++
		if (!caughtCmp && caughtEx) print "existing only:", m, cls[m] > "/dev/stderr"
	}
	print "compiling in-slice mutants:", n
	for (k in count) print k ":", count[k]
}' "$D/mutants.results" "$D/seed2.results" "$D/fuzz.results" "$D/classified.txt" | sort
