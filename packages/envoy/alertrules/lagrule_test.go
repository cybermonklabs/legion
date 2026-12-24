package alertrules_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/alertrules"
)

var ruleTestsFile = filepath.Join("..", "alerts", "delivery.rules.test.yaml")

const (
	lagRule          = "envoy_marks_fanout_lag"
	lagSeries        = "envoy_fanout_partition_lag_seconds"
	endsLagSeries    = "envoy_marks_ends_lag_seconds"
	configuredSeries = "envoy_marks_partitions_configured"

	// fanoutScrape is fan-out's scrape interval, at which every group gives its series, and the
	// rules' evaluation interval.
	fanoutScrape = 30 * time.Second
)

// lagMarker opens the generated part of the rule tests: everything after it is a fresh generation
// of lagGroups.
const lagMarker = "  # The groups below are envoy_marks_fanout_lag's at production values, which\n" +
	"  # TestTheLagRuleTestsAreAFreshGeneration (packages/envoy/alertrules) writes from its table under\n" +
	"  # -update: change the table, not them.\n"

// replicas are fan-out's two replicas as the scrape labels their series.
var replicas = map[string]string{
	"a": `pod="envoy-fanout-a",instance="10.0.0.31:8090"`,
	"b": `pod="envoy-fanout-b",instance="10.0.0.32:8090"`,
}

// newestLag is the lag the rule compares with its threshold for series, as its expression writes
// it: each partition's newest report, by the time of its sample within the look-back, the lag it
// gave plus the time since it, the higher where two reports are as new.
func newestLag(series string) string {
	newest := fmt.Sprintf("max_over_time(timestamp(%s)[24h55m:1m])", series)
	return fmt.Sprintf("max by (partition) (last_over_time(%s[24h55m]) + time() - %s and (%s == on (partition) group_left max by (partition) (%s)))", series, newest, newest, newest)
}

// report is one replica's series of one partition, or its partition count where partition is
// empty, at value from from to to, a sample every fanoutScrape.
type report struct {
	series, partition, replica string
	value                      float64
	from, to                   time.Duration
}

// exprTest is a promql_expr_test: expr at at, with one sample per partition, keyed by the partition
// label ("" for a sample with no label).
type exprTest struct {
	expr    string
	at      time.Duration
	samples map[string]float64
}

// lagGroup is one group of the lag rule's tests. The alert list is empty at every evaluation before
// the first time of fires, and at each time of quiet; at each time of fires the alert fires with
// the partition label that time names ("" for none).
type lagGroup struct {
	name, comment string
	reports       []report
	exprs         []exprTest
	fires         []firing
	quiet         []time.Duration
}

type firing struct {
	at        time.Duration
	partition string
}

const (
	hour     = time.Hour
	lag49h   = 49 * 3600
	lag48h   = 48 * 3600
	lag47h   = 47 * 3600
	lag30h   = 30 * 3600
	lag1h    = 3600
	lastSeen = 10 * time.Minute
)

// steady is a partition that reports value from 0 to to, on one replica, with its lag on ends (or
// its lag, where value is the lag on ends) at 0 and the replica's partition count at 1.
func steady(lag, endsLag float64, to time.Duration) []report {
	return []report{
		{series: lagSeries, partition: "0", replica: "a", value: lag, to: to},
		{series: endsLagSeries, partition: "0", replica: "a", value: endsLag, to: to},
		{series: configuredSeries, replica: "a", value: 1, to: to},
	}
}

// takeover is partition 0 on replica a until lastSeen, then on replica b from the next scrape to
// to, each replica serving its partition count while it runs.
func takeover(oldLag, oldEndsLag, newLag, newEndsLag float64, to time.Duration) []report {
	next := lastSeen + fanoutScrape
	return []report{
		{series: lagSeries, partition: "0", replica: "a", value: oldLag, to: lastSeen},
		{series: endsLagSeries, partition: "0", replica: "a", value: oldEndsLag, to: lastSeen},
		{series: configuredSeries, replica: "a", value: 1, to: lastSeen},
		{series: lagSeries, partition: "0", replica: "b", value: newLag, from: next, to: to},
		{series: endsLagSeries, partition: "0", replica: "b", value: newEndsLag, from: next, to: to},
		{series: configuredSeries, replica: "b", value: 1, from: next, to: to},
	}
}

func everyScrape(from, to time.Duration) []time.Duration {
	var at []time.Duration
	for t := from; t <= to; t += fanoutScrape {
		at = append(at, t)
	}
	return at
}

// lagGroups are the rule tests at production values that marks-v-long-stop states, each its own
// group. A report of a live partition is up to a minute plus a scrape older, by the subquery's
// one-minute step, than its sample, so its lag reads up to 90 s high between whole minutes; the
// groups at exactly 48 hours of a reporting partition list whole minutes, where it reads exact.
var lagGroups = []lagGroup{
	{
		name:    "a reporting partition at 49 hours of lag",
		comment: "Partition 0 reports a lag of 49 hours at every scrape, and the alert fires from the first evaluation.",
		reports: steady(lag49h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(lagSeries), at: 0, samples: map[string]float64{"0": lag49h}}},
		fires:   []firing{{0, "0"}, {5 * time.Minute, "0"}, {lastSeen, "0"}},
	},
	{
		name:    "a reporting partition at exactly 48 hours of lag",
		comment: "Partition 0 reports a lag of exactly 48 hours, which the rule does not pass, at each whole minute.",
		reports: steady(lag48h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(lagSeries), at: lastSeen, samples: map[string]float64{"0": lag48h}}},
		quiet:   []time.Duration{0, time.Minute, 5 * time.Minute, lastSeen},
	},
	{
		name:    "a reporting partition at 47 hours of lag",
		comment: "Partition 0 reports a lag of 47 hours, and the alert stays empty at every evaluation.",
		reports: steady(lag47h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(lagSeries), at: lastSeen, samples: map[string]float64{"0": lag47h}}},
		quiet:   everyScrape(0, lastSeen),
	},
	{
		name:    "a fan-out that stops at 30 hours of lag",
		comment: "Every fan-out series stops at 10m, partition 0's last report a lag of 30 hours. Its lag reads exactly 48 hours 18 hours later, at 18h10m, where the alert stays empty, and fires at the first evaluation past it.",
		reports: steady(lag30h, 0, lastSeen),
		exprs: []exprTest{
			{expr: newestLag(lagSeries), at: lastSeen + 18*hour, samples: map[string]float64{"0": lag48h}},
			{expr: newestLag(lagSeries), at: lastSeen + 18*hour + fanoutScrape, samples: map[string]float64{"0": lag48h + 30}},
		},
		fires: []firing{{lastSeen + 18*hour + fanoutScrape, "0"}},
		quiet: []time.Duration{lastSeen + 17*hour, lastSeen + 18*hour},
	},
	{
		name:    "a fan-out that stops at 0 lag, every series with it",
		comment: "Every fan-out series stops at 10m, the partition count among them, partition 0's last report a lag of 0. The absence of the lag series for 24 hours fires the alert at 24h10m, with no partition label, and keeps it firing past the look-back.",
		reports: steady(0, 0, lastSeen),
		exprs: []exprTest{
			{expr: "absent_over_time(" + lagSeries + "[24h])", at: lastSeen + 24*hour - fanoutScrape},
			{expr: "absent_over_time(" + lagSeries + "[24h])", at: lastSeen + 24*hour, samples: map[string]float64{"": 1}},
		},
		fires: []firing{{lastSeen + 24*hour, ""}, {lastSeen + 30*hour, ""}, {lastSeen + 48*hour, ""}},
		quiet: []time.Duration{lastSeen + 23*hour},
	},
	{
		name:    "one partition silent at 0 lag while the other reports",
		comment: "Replica b's partition 1 stops reporting at 10m with a lag of 0, while replica a's partition 0 reports on and both replicas serve the partition count of 2. One partition with no report for 24 hours fires the alert at 24h10m, with no partition label, and keeps it firing.",
		reports: []report{
			{series: lagSeries, partition: "0", replica: "a", value: 0, to: lastSeen + 48*hour},
			{series: endsLagSeries, partition: "0", replica: "a", value: 0, to: lastSeen + 48*hour},
			{series: configuredSeries, replica: "a", value: 2, to: lastSeen + 48*hour},
			{series: lagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
			{series: endsLagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
			{series: configuredSeries, replica: "b", value: 2, to: lastSeen + 48*hour},
		},
		exprs: []exprTest{
			{expr: "count(count by (partition) (last_over_time(" + lagSeries + "[24h])))", at: lastSeen + 24*hour, samples: map[string]float64{"": 1}},
			{expr: "max(last_over_time(" + configuredSeries + "[24h]))", at: lastSeen + 24*hour, samples: map[string]float64{"": 2}},
		},
		fires: []firing{{lastSeen + 24*hour, ""}, {lastSeen + 30*hour, ""}, {lastSeen + 48*hour, ""}},
		quiet: []time.Duration{lastSeen + 23*hour},
	},
	{
		name:    "during a takeover, the old owner's last report at 49 hours",
		comment: "Replica a's last report of partition 0, at 10m, gives a lag of 49 hours; replica b takes the partition over and reports a lag of 1 hour from 10m30s. Once the rule's subquery holds b's report, at 11m, b's is the partition's newest, and a's counts for nothing.",
		reports: takeover(lag49h, 0, lag1h, 0, 3*hour),
		exprs:   []exprTest{{expr: newestLag(lagSeries), at: 11 * time.Minute, samples: map[string]float64{"0": lag1h}}},
		quiet:   append(everyScrape(11*time.Minute, 30*time.Minute), hour, 2*hour, 3*hour),
	},
	{
		name:    "after a finished takeover, both owners at 0 lag",
		comment: "Replica a's series stop at 10m at a lag of 0, and replica b reports partition 0 at a lag of 0 from 10m30s. The old owner's silence fires nothing, 24.5 hours and 30 hours after its last report.",
		reports: takeover(0, 0, 0, 0, lastSeen+30*hour),
		quiet:   []time.Duration{lastSeen + 24*hour, lastSeen + 24*hour + 30*time.Minute, lastSeen + 30*hour},
	},
	{
		name:    "a reporting partition at 0 lag and 49 hours of lag on ends",
		comment: "Partition 0 reports a lag of 0 and a lag on ends of 49 hours, as a held gate leaves it, and the alert fires from the first evaluation.",
		reports: steady(0, lag49h, lastSeen),
		exprs:   []exprTest{{expr: newestLag(endsLagSeries), at: 0, samples: map[string]float64{"0": lag49h}}},
		fires:   []firing{{0, "0"}, {5 * time.Minute, "0"}, {lastSeen, "0"}},
	},
	{
		name:    "a reporting partition at 0 lag and exactly 48 hours of lag on ends",
		comment: "Partition 0 reports a lag on ends of exactly 48 hours, which the rule does not pass, at each whole minute.",
		reports: steady(0, lag48h, lastSeen),
		exprs:   []exprTest{{expr: newestLag(endsLagSeries), at: lastSeen, samples: map[string]float64{"0": lag48h}}},
		quiet:   []time.Duration{0, time.Minute, 5 * time.Minute, lastSeen},
	},
	{
		name:    "a reporting partition at 0 lag and 47 hours of lag on ends",
		comment: "Partition 0 reports a lag on ends of 47 hours, and the alert stays empty at every evaluation.",
		reports: steady(0, lag47h, lastSeen),
		exprs:   []exprTest{{expr: newestLag(endsLagSeries), at: lastSeen, samples: map[string]float64{"0": lag47h}}},
		quiet:   everyScrape(0, lastSeen),
	},
	{
		name:    "a fan-out that stops at 30 hours of lag on ends",
		comment: "Every fan-out series stops at 10m, partition 0's last report a lag of 0 and a lag on ends of 30 hours. Its lag on ends reads exactly 48 hours at 18h10m, where the alert stays empty, and the alert fires at the first evaluation past it.",
		reports: steady(0, lag30h, lastSeen),
		exprs: []exprTest{
			{expr: newestLag(endsLagSeries), at: lastSeen + 18*hour, samples: map[string]float64{"0": lag48h}},
			{expr: newestLag(endsLagSeries), at: lastSeen + 18*hour + fanoutScrape, samples: map[string]float64{"0": lag48h + 30}},
		},
		fires: []firing{{lastSeen + 18*hour + fanoutScrape, "0"}},
		quiet: []time.Duration{lastSeen + 17*hour, lastSeen + 18*hour},
	},
	{
		name:    "after the gate opens, the old owner's last report at 49 hours of lag on ends",
		comment: "Replica a's last report of partition 0, at 10m, gives a lag on ends of 49 hours; replica b takes the partition over and, its gate open, reports both lags at 0 from 10m30s. Once the rule's subquery holds b's report, at 11m, a's counts for nothing.",
		reports: takeover(0, lag49h, 0, 0, 3*hour),
		exprs:   []exprTest{{expr: newestLag(endsLagSeries), at: 11 * time.Minute, samples: map[string]float64{"0": 0}}},
		quiet:   append(everyScrape(11*time.Minute, 30*time.Minute), hour, 2*hour, 3*hour),
	},
}

// The rule tests of envoy_marks_fanout_lag at production values, the part of the rule tests after
// lagMarker, are byte for byte a fresh generation of lagGroups with the rule's summary and owner, so
// a change to the table or to those annotations that does not commit the tests fails here. With
// -update the test writes them instead.
func TestTheLagRuleTestsAreAFreshGeneration(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	i := slices.IndexFunc(f.Rules, func(r alertrules.Rule) bool { return r.Name == lagRule })
	if i < 0 {
		t.Fatalf("%s has no rule %s", rulesFile, lagRule)
	}
	rule := f.Rules[i]
	for _, series := range []string{lagSeries, endsLagSeries} {
		if compared := newestLag(series) + " > ${seconds}"; !strings.Contains(rule.Expr, compared) {
			t.Fatalf("%s's expression does not compare %s with its threshold, as the groups' promql_expr_tests write it", lagRule, newestLag(series))
		}
	}
	generated, err := generateLagGroups(rule)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	raw, err := os.ReadFile(ruleTestsFile)
	if err != nil {
		t.Fatalf("read %s: %v", ruleTestsFile, err)
	}
	head := strings.TrimRight(string(raw), "\n") + "\n\n"
	if at := strings.Index(string(raw), lagMarker); at >= 0 {
		head = string(raw[:at])
	}
	fresh := head + lagMarker + generated
	if *update {
		if err := os.WriteFile(ruleTestsFile, []byte(fresh), 0o644); err != nil {
			t.Fatalf("write %s: %v", ruleTestsFile, err)
		}
		return
	}
	if string(raw) != fresh {
		t.Fatalf("the groups of %s after its marker are not a fresh generation of %s's tests: commit them with the change (go test -run '^TestTheLagRuleTestsAreAFreshGeneration$' ./alertrules/ -update writes them, from packages/envoy)", ruleTestsFile, lagRule)
	}
}

func generateLagGroups(rule alertrules.Rule) (string, error) {
	annotations := []string{"summary: " + rule.Summary}
	if rule.Owner != "" {
		annotations = append(annotations, "owner: "+rule.Owner)
	}
	for _, a := range annotations {
		if strings.Contains(a[strings.Index(a, ": ")+2:], ": ") || strings.Contains(a, " #") {
			return "", fmt.Errorf("the annotation %q is no plain YAML scalar", a)
		}
	}
	var b strings.Builder
	for gi, g := range lagGroups {
		if gi > 0 {
			b.WriteString("\n")
		}
		for _, line := range wrap(g.comment, 100-len("  # ")) {
			b.WriteString("  # " + line + "\n")
		}
		fmt.Fprintf(&b, "  - name: '%s: %s'\n    interval: %s\n    input_series:\n", lagRule, strings.ReplaceAll(g.name, "'", "''"), promDuration(fanoutScrape))
		for _, r := range g.reports {
			if r.from%fanoutScrape != 0 || r.to%fanoutScrape != 0 || r.to < r.from {
				return "", fmt.Errorf("group %q: a report from %s to %s is no run of scrapes", g.name, r.from, r.to)
			}
			labels := replicas[r.replica]
			if r.partition != "" {
				labels = fmt.Sprintf("partition=%q,%s", r.partition, labels)
			}
			values := fmt.Sprintf("%sx%d", strconv.FormatFloat(r.value, 'f', -1, 64), (r.to-r.from)/fanoutScrape)
			if blanks := r.from / fanoutScrape; blanks > 0 {
				values = fmt.Sprintf("_x%d %s", blanks, values)
			}
			fmt.Fprintf(&b, "      - series: '%s{%s}'\n        values: '%s'\n", r.series, labels, values)
		}
		if len(g.exprs) > 0 {
			b.WriteString("    promql_expr_test:\n")
		}
		for _, e := range g.exprs {
			fmt.Fprintf(&b, "      - expr: %s\n        eval_time: %s\n", e.expr, promDuration(e.at))
			if len(e.samples) == 0 {
				b.WriteString("        exp_samples: []\n")
				continue
			}
			b.WriteString("        exp_samples:\n")
			for _, partition := range slices.Sorted(maps.Keys(e.samples)) {
				labels := "{}"
				if partition != "" {
					labels = fmt.Sprintf("{partition=%q}", partition)
				}
				fmt.Fprintf(&b, "          - labels: '%s'\n            value: %s\n", labels, strconv.FormatFloat(e.samples[partition], 'f', -1, 64))
			}
		}
		b.WriteString("    alert_rule_test:\n")
		listed := map[time.Duration]bool{}
		var quiet []time.Duration
		if len(g.fires) > 0 {
			if !slices.IsSortedFunc(g.fires, func(a, b firing) int { return int(a.at - b.at) }) {
				return "", fmt.Errorf("group %q: its fires are not in order of time", g.name)
			}
			quiet = everyScrape(0, g.fires[0].at-fanoutScrape)
		}
		quiet = append(quiet, g.quiet...)
		entries := map[time.Duration]string{}
		for _, at := range quiet {
			if at%fanoutScrape != 0 {
				return "", fmt.Errorf("group %q: it lists the alert at %s, which is no evaluation", g.name, at)
			}
			if listed[at] {
				continue
			}
			listed[at] = true
			entries[at] = fmt.Sprintf("      - {eval_time: %s, alertname: %s, exp_alerts: []}\n", promDuration(at), lagRule)
		}
		for _, fire := range g.fires {
			if fire.at%fanoutScrape != 0 || listed[fire.at] {
				return "", fmt.Errorf("group %q: it fires at %s, which is no evaluation or is listed twice", g.name, fire.at)
			}
			listed[fire.at] = true
			var e strings.Builder
			fmt.Fprintf(&e, "      - eval_time: %s\n        alertname: %s\n        exp_alerts:\n", promDuration(fire.at), lagRule)
			prefix := "          - "
			if fire.partition != "" {
				fmt.Fprintf(&e, "%sexp_labels:\n              partition: %q\n", prefix, fire.partition)
				prefix = "            "
			}
			fmt.Fprintf(&e, "%sexp_annotations:\n", prefix)
			for _, a := range annotations {
				fmt.Fprintf(&e, "              %s\n", a)
			}
			entries[fire.at] = e.String()
		}
		for _, at := range slices.Sorted(maps.Keys(entries)) {
			b.WriteString(entries[at])
		}
	}
	return b.String(), nil
}

// promDuration writes d as a Prometheus duration of hours, minutes and seconds.
func promDuration(d time.Duration) string {
	if d == 0 {
		return "0s"
	}
	var b strings.Builder
	for _, u := range []struct {
		name string
		size time.Duration
	}{{"h", time.Hour}, {"m", time.Minute}, {"s", time.Second}} {
		if n := d / u.size; n > 0 {
			fmt.Fprintf(&b, "%d%s", n, u.name)
			d -= n * u.size
		}
	}
	return b.String()
}

// wrap breaks text into lines of at most width bytes at its spaces.
func wrap(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(lines, line)
}
