package cistore

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// noAggregateQuiet is how long a head of a repository that names no aggregate check waits after its
// last event before it settles, under a store whose aggregate checks name another repository
// (WithAggregateChecks), or the debounce where that is longer (quietFor). Without an aggregate
// check nothing says that a head's CI is done, so its settlement waits out a longer quiet than the
// debounce, which a run that starts after a short gap would otherwise follow with a second
// settlement.
const noAggregateQuiet = 60 * time.Second

// AggregateChecks names, for each repository that has one, its aggregate check: the check run
// whose finish says the repository's CI on a head is done, as cybermonklabs/legion's ci-ok finishes
// only once every other job of its run has (ENVOY_CI_AGGREGATE_CHECKS, ParseAggregateChecks). Under
// a store that reads them (WithAggregateChecks), a head of a repository with an aggregate check
// settles only once that check run is in its record and finished, besides being ready
// (SettlementReady) and quiet for the debounce; a head of any other repository settles once ready
// and quiet for noAggregateQuiet. Neither moves the handover band (legacyBacklog) or the claim
// window (claimWindow), which stay measured from the debounce. The zero value names none, and a
// store given it reads none: every head settles on the debounce alone (WithAggregateChecks).
type AggregateChecks struct {
	// entries are the configured entries, in configured order. A deployment names a few, so a
	// lookup walks them (check).
	entries []aggregateCheck
}

// aggregateCheck is one configured entry: a repository, as the value spells it, and the name of
// its aggregate check run.
type aggregateCheck struct {
	owner, repo, check string
}

// ParseAggregateChecks reads the value of ENVOY_CI_AGGREGATE_CHECKS, a comma-separated list of
// `<owner>/<name>=<check name>` entries, or a refusal naming the entry it cannot hold and why, since
// the listener prints that line and nothing else when it declines to start, and an operator has to
// fix the value from it alone. An empty or all-whitespace value names no aggregate check. Entries
// and each side of an entry are trimmed, and an empty entry between commas is skipped. The first =
// parts the repository from its check, since no GitHub owner or repository name holds one, so a
// check name may hold = but not a comma. Two entries may not name one repository, compared without
// case, as GitHub compares owners and names.
func ParseAggregateChecks(value string) (AggregateChecks, error) {
	var checks AggregateChecks
	for _, text := range strings.Split(value, ",") {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		repository, check, parted := strings.Cut(text, "=")
		if !parted {
			return AggregateChecks{}, fmt.Errorf("entry %q is no `<owner>/<name>=<check name>`: an = parts the repository from its check", text)
		}
		repository, check = strings.TrimSpace(repository), strings.TrimSpace(check)
		owner, repo, slash := strings.Cut(repository, "/")
		if !slash || owner == "" || repo == "" || strings.Contains(repo, "/") || strings.ContainsFunc(repository, unicode.IsSpace) {
			return AggregateChecks{}, fmt.Errorf("entry %q names %q as its repository, which is no `<owner>/<name>`: an owner and a name, both non-empty and without spaces, parted by one /", text, repository)
		}
		if check == "" {
			return AggregateChecks{}, fmt.Errorf("entry %q names no check after its =", text)
		}
		if earlier, named := checks.check(owner, repo); named {
			return AggregateChecks{}, fmt.Errorf("entry %q names %s, whose aggregate check an earlier entry already names as %q: a repository has one aggregate check", text, repository, earlier)
		}
		checks.entries = append(checks.entries, aggregateCheck{owner: owner, repo: repo, check: check})
	}
	return checks, nil
}

// check is the aggregate check of the repository owner/repo, and whether it has one. Owners and
// names compare without case, as GitHub compares them.
func (a AggregateChecks) check(owner, repo string) (string, bool) {
	for _, entry := range a.entries {
		if strings.EqualFold(entry.owner, owner) && strings.EqualFold(entry.repo, repo) {
			return entry.check, true
		}
	}
	return "", false
}

// String spells the entries as ENVOY_CI_AGGREGATE_CHECKS does, `<owner>/<name>=<check name>`
// joined by `,` in configured order, for the line the listener logs at its start. The zero value
// is the empty string.
func (a AggregateChecks) String() string {
	spelled := make([]string, len(a.entries))
	for i, entry := range a.entries {
		spelled[i] = entry.owner + "/" + entry.repo + "=" + entry.check
	}
	return strings.Join(spelled, ",")
}

// settleGate is what a record waits for before it settles besides being ready (SettlementReady),
// as the store's aggregate checks (WithAggregateChecks) give it for the record's repository: the
// row keeps it (cachedRecord.gate), since the row keeps none of the record's check runs.
type settleGate uint8

const (
	// gateDebounce: the store reads no aggregate checks; the record waits for the debounce's quiet.
	gateDebounce settleGate = iota
	// gateQuiet: the record's repository names no aggregate check; it waits for noAggregateQuiet's
	// quiet (quietFor).
	gateQuiet
	// gateAggregateWaiting: the repository's aggregate check run is not in the record, or has not
	// finished; the record waits as one that is not ready does (schedule, due).
	gateAggregateWaiting
	// gateAggregateDone: the repository's aggregate check run is in the record and has finished;
	// the record waits for the debounce's quiet.
	gateAggregateDone
)

// gateOf is the gate of st under the store's aggregate checks: none read, none named for st's
// repository, or its aggregate check missing or not finished, or finished, as terminal reads a
// check.
func (s *Store) gateOf(st State) settleGate {
	if s.aggregate == nil {
		return gateDebounce
	}
	name, named := s.aggregate.check(st.Owner, st.Repo)
	if !named {
		return gateQuiet
	}
	check, held := st.Checks[name]
	if !held {
		return gateAggregateWaiting
	}
	switch classify(check) {
	case catRunning, catQueued:
		return gateAggregateWaiting
	}
	return gateAggregateDone
}

// awaitedCheck is the aggregate check r's head waits for (gateAggregateWaiting), which the line that
// names what holds a head names (owedLine), and "" where it waits for none.
func (s *Store) awaitedCheck(r cachedRecord) string {
	if r.gate != gateAggregateWaiting {
		return ""
	}
	name, _ := s.aggregate.check(r.Owner, r.Repo)
	return name
}

// rowOf is the row the store's copy keeps of st at revision: cachedOf, with st's gate (gateOf).
// Every row the store makes goes through it, the copy's (decodeRecord), a write's (casState) and a
// claim's judgement of the durable record (ClaimSettlement, TakeOverClaim).
//
// A record that waits for its repository's aggregate check (gateAggregateWaiting) waits on an end
// too: that check run's webhook may be lost, as an end webhook may, and a read of GitHub writes the
// run into the record. So the row is waiting (cachedRecord.waiting) on the rule waitsOnAnEnd keeps:
// a record a webhook wrote, not overflowed. The summary loop then asks Dispatch to read the head on
// the read requests' doubling wait (oweReadLocked, readAskAfter), and a head whose aggregate check
// never runs costs at most a read each readAskMax, rather than a hold no read ends.
func (s *Store) rowOf(st State, revision uint64) cachedRecord {
	row := cachedOf(st, revision)
	row.gate = s.gateOf(st)
	if row.gate == gateAggregateWaiting && st.Webhook && !st.Overflowed {
		row.waiting = true
	}
	return row
}

// quietFor is how long r waits after its last event before it settles: the debounce, and for a
// record of a repository that names no aggregate check (gateQuiet) noAggregateQuiet, or the
// debounce where that is longer.
func quietFor(r cachedRecord, debounce time.Duration) time.Duration {
	if r.gate == gateQuiet {
		return max(debounce, noAggregateQuiet)
	}
	return debounce
}
