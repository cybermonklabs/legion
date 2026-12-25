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

var (
	ruleTestsFile = filepath.Join("..", "alerts", "delivery.rules.test.yaml")
	horizonFile   = filepath.Join("..", "alerts", "delivery.rules.test-horizon.yaml")
)

const (
	lagRule          = "envoy_marks_fanout_lag"
	lagSeries        = "envoy_fanout_partition_lag_seconds"
	endsLagSeries    = "envoy_marks_ends_lag_seconds"
	configuredSeries = "envoy_marks_partitions_configured"

	// fanoutScrape is fan-out's scrape interval, at which every group gives its series, and the
	// rules' evaluation interval.
	fanoutScrape = 30 * time.Second

	// horizonStep is the evaluation interval of horizonFile and the step of its groups' series: a
	// rule whose for is 0s fires at an evaluation whatever the evaluations before it, so a check
	// far past a group's start needs no evaluation every fanoutScrape on the way.
	horizonStep = 5 * time.Minute
)

// horizonHead opens horizonFile, all of which is a fresh generation of the horizon groups of
// lagGroups.
const horizonHead = "# The rule tests of envoy_marks_fanout_lag that check it far past their start, at production\n" +
	"# values, which TestTheLagRuleTestsAreAFreshGeneration (packages/envoy/alertrules) writes from its\n" +
	"# table under -update: change the table, not them. They run under promtool test rules on the test\n" +
	"# stack's render, from this directory (test-rules.sh), every 5 minutes, with series stepped at 5\n" +
	"# minutes. README.md, \"The rule tests\", says why.\n" +
	"rule_files:\n" +
	"  - delivery.rules.test-stack.yaml\n" +
	"\n" +
	"evaluation_interval: 5m\n" +
	"\n" +
	"tests:\n"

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

// placeholderStack is the stack whose values are the rules file's placeholders, so a selector on it
// is the selector as the rules file writes it.
var placeholderStack = alertrules.Stack{ProjectID: "${project_id}", Cluster: "${cluster}", Namespace: "${namespace}"}

// otherNamespace and otherProject are stacks that differ from testStack in one label each: a rule
// on testStack reads none of their series.
var (
	otherNamespace = alertrules.Stack{ProjectID: testStack.ProjectID, Cluster: testStack.Cluster, Namespace: "other-namespace"}
	otherProject   = alertrules.Stack{ProjectID: "other-project", Cluster: testStack.Cluster, Namespace: testStack.Namespace}
)

// stackLabels are the labels of a stack's series, which each selector of the mark rules matches by
// equality, in the order the rules file writes them.
func stackLabels(s alertrules.Stack) string {
	return fmt.Sprintf("project_id=%q,cluster=%q,namespace=%q", s.ProjectID, s.Cluster, s.Namespace)
}

// selector is series on stack, as the rule selects it.
func selector(series string, stack alertrules.Stack) string {
	return series + "{" + stackLabels(stack) + "}"
}

// newestLag is the lag the rule compares with its threshold for the series of selector, as its
// expression writes it: each partition's newest report, by the time of its sample within the
// look-back, the lag it gave plus the time since it, the higher where two reports are as new.
func newestLag(selector string) string {
	newest := fmt.Sprintf("max_over_time(timestamp(%s)[24h55m:1m])", selector)
	return fmt.Sprintf("max by (partition) (last_over_time(%s[24h55m]) + time() - %s and (%s == on (partition) group_left max by (partition) (%s)))", selector, newest, newest, newest)
}

// report is one replica's series of one partition, or its partition count where partition is
// empty, on stack (testStack where it names none), at value from from to to, a sample every
// fanoutScrape.
type report struct {
	series, partition, replica string
	stack                      alertrules.Stack
	value                      float64
	from, to                   time.Duration
}

// exprTest is a promql_expr_test: expr at at, with one sample for each label set, keyed by the
// labels between its braces ("" for a sample with no label).
type exprTest struct {
	expr    string
	at      time.Duration
	samples map[string]float64
}

// lagGroup is one group of the lag rule's tests. The alert list is empty at every evaluation before
// the first time of fires, and at each time of quiet; at each time of fires the alert fires with
// the labels that time names (none where it names none). A horizon group goes in horizonFile, its
// series stepped and its evaluations listed every horizonStep; every other group goes in the rule
// tests after lagMarker, at fanoutScrape.
type lagGroup struct {
	name, comment string
	horizon       bool
	reports       []report
	exprs         []exprTest
	fires         []firing
	quiet         []time.Duration
}

type firing struct {
	at     time.Duration
	labels map[string]string
}

func partition(p string) string { return fmt.Sprintf("partition=%q", p) }

func onPartition(p string) map[string]string { return map[string]string{"partition": p} }

// onTestStack is the labels of an absence of a series on testStack, which absent_over_time takes
// from its selector's equality matchers.
var onTestStack = map[string]string{"project_id": testStack.ProjectID, "cluster": testStack.Cluster, "namespace": testStack.Namespace}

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

// besideNewerReport is ours stopped at 10m at a lag of 49 hours beside the fan-out of other, which
// reports partition 0 at a lag of 0 on to 30m, its report the newer from 11m, and partition 1 at 49
// hours of lag and of lag on ends, under a partition count of 2.
func besideNewerReport(other alertrules.Stack) []report {
	to := 30 * time.Minute
	return append(steady(lag49h, 0, lastSeen),
		report{series: lagSeries, partition: "0", replica: "a", stack: other, value: 0, to: to},
		report{series: lagSeries, partition: "1", replica: "a", stack: other, value: lag49h, to: to},
		report{series: endsLagSeries, partition: "1", replica: "a", stack: other, value: lag49h, to: to},
		report{series: configuredSeries, replica: "a", stack: other, value: 2, to: to},
	)
}

// besideReporting is ours stopped at 10m at a lag of 0, every series with it, beside the fan-out of
// other, which reports its partitions 0 and 1 at a lag of 0, under a partition count of 2, on to
// 24h10m.
func besideReporting(other alertrules.Stack) []report {
	to := lastSeen + 24*hour
	return append(steady(0, 0, lastSeen),
		report{series: lagSeries, partition: "0", replica: "a", stack: other, value: 0, to: to},
		report{series: lagSeries, partition: "1", replica: "a", stack: other, value: 0, to: to},
		report{series: configuredSeries, replica: "a", stack: other, value: 2, to: to},
	)
}

// silentBeside is our partition 1 silent from 10m at a lag of 0 while our partition 0 reports on to
// 24h10m, both our replicas serving the partition count of 2, beside the fan-out of other, which
// reports its partition 1 at a lag of 0 on to 24h10m under a partition count of 3.
func silentBeside(other alertrules.Stack) []report {
	to := lastSeen + 24*hour
	return []report{
		{series: lagSeries, partition: "0", replica: "a", value: 0, to: to},
		{series: endsLagSeries, partition: "0", replica: "a", value: 0, to: to},
		{series: configuredSeries, replica: "a", value: 2, to: to},
		{series: lagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
		{series: endsLagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
		{series: configuredSeries, replica: "b", value: 2, to: to},
		{series: lagSeries, partition: "1", replica: "a", stack: other, value: 0, to: to},
		{series: configuredSeries, replica: "a", stack: other, value: 3, to: to},
	}
}

// every is each step from from to to.
func every(step, from, to time.Duration) []time.Duration {
	var at []time.Duration
	for t := from; t <= to; t += step {
		at = append(at, t)
	}
	return at
}

func everyScrape(from, to time.Duration) []time.Duration { return every(fanoutScrape, from, to) }

// ourLag, ourEndsLag and ourConfigured are the series of testStack, as its render selects them.
var (
	ourLag        = selector(lagSeries, testStack)
	ourEndsLag    = selector(endsLagSeries, testStack)
	ourConfigured = selector(configuredSeries, testStack)
)

// lagGroups are the rule tests at production values that marks-v-long-stop states, each its own
// group, and the groups of ours beside another stack. A report of a live partition is up to a
// minute plus a scrape older, by the subquery's one-minute step, than its sample, so its lag reads
// up to 90 s high between whole minutes; the groups at exactly 48 hours of a reporting partition
// list whole minutes, where it reads exact.
var lagGroups = []lagGroup{
	{
		name:    "a reporting partition at 49 hours of lag",
		comment: "Partition 0 reports a lag of 49 hours at every scrape, and the alert fires from the first evaluation.",
		reports: steady(lag49h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: 0, samples: map[string]float64{partition("0"): lag49h}}},
		fires:   []firing{{0, onPartition("0")}, {5 * time.Minute, onPartition("0")}, {lastSeen, onPartition("0")}},
	},
	{
		name:    "a reporting partition at exactly 48 hours of lag",
		comment: "Partition 0 reports a lag of exactly 48 hours, which the rule does not pass, at each whole minute.",
		reports: steady(lag48h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: lastSeen, samples: map[string]float64{partition("0"): lag48h}}},
		quiet:   []time.Duration{0, time.Minute, 5 * time.Minute, lastSeen},
	},
	{
		name:    "a reporting partition at 47 hours of lag",
		comment: "Partition 0 reports a lag of 47 hours, and the alert stays empty at every evaluation.",
		reports: steady(lag47h, 0, lastSeen),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: lastSeen, samples: map[string]float64{partition("0"): lag47h}}},
		quiet:   everyScrape(0, lastSeen),
	},
	{
		name:    "a fan-out that stops at 30 hours of lag",
		comment: "Every fan-out series stops at 10m, partition 0's last report a lag of 30 hours. Its lag reads exactly 48 hours 18 hours later, at 18h10m, where the alert stays empty, and fires at the first evaluation past it.",
		reports: steady(lag30h, 0, lastSeen),
		exprs: []exprTest{
			{expr: newestLag(ourLag), at: lastSeen + 18*hour, samples: map[string]float64{partition("0"): lag48h}},
			{expr: newestLag(ourLag), at: lastSeen + 18*hour + fanoutScrape, samples: map[string]float64{partition("0"): lag48h + 30}},
		},
		fires: []firing{{lastSeen + 18*hour + fanoutScrape, onPartition("0")}},
		quiet: []time.Duration{lastSeen + 17*hour, lastSeen + 18*hour},
	},
	{
		name:    "a fan-out that stops at 0 lag, every series with it",
		comment: "Every fan-out series stops at 10m, the partition count among them, partition 0's last report a lag of 0. The absence of the lag series for 24 hours fires the alert at 24h10m, with no partition label, and keeps it firing past the look-back.",
		reports: steady(0, 0, lastSeen),
		exprs: []exprTest{
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour - fanoutScrape},
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour, samples: map[string]float64{stackLabels(testStack): 1}},
		},
		fires: []firing{{lastSeen + 24*hour, onTestStack}, {lastSeen + 30*hour, onTestStack}, {lastSeen + 48*hour, onTestStack}},
		quiet: []time.Duration{lastSeen + 23*hour},
	},
	{
		name:    "one partition silent at 0 lag while the other reports",
		comment: "Replica b's partition 1 reports a lag of 0 until 10m and stops. Replica a starts at 23h and reports partition 0 at a lag of 0 under the partition count of 2, the series the rule reads at 23h10m and 24h10m, whose 24-hour ranges reach back to 0 and to 10m. Both partitions' reports stand within 24 hours at 23h10m and at every evaluation to 24h10m, and the alert stays empty; partition 1's last report leaves the range at 24h10m, where the alert fires with no partition label. Before 23h no partition count stands, so nothing fires. The horizon group gives replica a's reports from 0 and holds the alert firing at 30 and 48 hours.",
		reports: []report{
			{series: lagSeries, partition: "0", replica: "a", value: 0, from: 23 * hour, to: lastSeen + 24*hour},
			{series: endsLagSeries, partition: "0", replica: "a", value: 0, from: 23 * hour, to: lastSeen + 24*hour},
			{series: configuredSeries, replica: "a", value: 2, from: 23 * hour, to: lastSeen + 24*hour},
			{series: lagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
			{series: endsLagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
		},
		exprs: []exprTest{
			{expr: "count(count by (partition) (last_over_time(" + ourLag + "[24h])))", at: lastSeen + 23*hour, samples: map[string]float64{"": 2}},
			{expr: "count(count by (partition) (last_over_time(" + ourLag + "[24h])))", at: lastSeen + 24*hour, samples: map[string]float64{"": 1}},
			{expr: "max(last_over_time(" + ourConfigured + "[24h]))", at: lastSeen + 24*hour, samples: map[string]float64{"": 2}},
		},
		fires: []firing{{lastSeen + 24*hour, nil}},
		quiet: []time.Duration{lastSeen + 23*hour},
	},
	{
		name:    "one partition silent at 0 lag while the other reports, past the look-back",
		comment: "Replica b's partition 1 stops reporting at 10m with a lag of 0, while replica a's partition 0 reports on to 48h10m and both replicas serve the partition count of 2, every series stepped at 5 minutes. One partition with no report for 24 hours fires the alert at 24h10m, with no partition label, and keeps it firing at 30 and 48 hours, past the look-back.",
		horizon: true,
		reports: []report{
			{series: lagSeries, partition: "0", replica: "a", value: 0, to: lastSeen + 48*hour},
			{series: endsLagSeries, partition: "0", replica: "a", value: 0, to: lastSeen + 48*hour},
			{series: configuredSeries, replica: "a", value: 2, to: lastSeen + 48*hour},
			{series: lagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
			{series: endsLagSeries, partition: "1", replica: "b", value: 0, to: lastSeen},
			{series: configuredSeries, replica: "b", value: 2, to: lastSeen + 48*hour},
		},
		exprs: []exprTest{
			{expr: "count(count by (partition) (last_over_time(" + ourLag + "[24h])))", at: lastSeen + 48*hour, samples: map[string]float64{"": 1}},
			{expr: "max(last_over_time(" + ourConfigured + "[24h]))", at: lastSeen + 48*hour, samples: map[string]float64{"": 2}},
		},
		fires: []firing{{lastSeen + 24*hour, nil}, {lastSeen + 30*hour, nil}, {lastSeen + 48*hour, nil}},
		quiet: []time.Duration{lastSeen + 23*hour},
	},
	{
		name:    "during a takeover, the old owner's last report at 49 hours",
		comment: "Replica a's last report of partition 0, at 10m, gives a lag of 49 hours; replica b takes the partition over and reports a lag of 1 hour from 10m30s. Once the rule's subquery holds b's report, at 11m, b's is the partition's newest, and a's counts for nothing.",
		reports: takeover(lag49h, 0, lag1h, 0, 3*hour),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: 11 * time.Minute, samples: map[string]float64{partition("0"): lag1h}}},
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
		exprs:   []exprTest{{expr: newestLag(ourEndsLag), at: 0, samples: map[string]float64{partition("0"): lag49h}}},
		fires:   []firing{{0, onPartition("0")}, {5 * time.Minute, onPartition("0")}, {lastSeen, onPartition("0")}},
	},
	{
		name:    "a reporting partition at 0 lag and exactly 48 hours of lag on ends",
		comment: "Partition 0 reports a lag on ends of exactly 48 hours, which the rule does not pass, at each whole minute.",
		reports: steady(0, lag48h, lastSeen),
		exprs:   []exprTest{{expr: newestLag(ourEndsLag), at: lastSeen, samples: map[string]float64{partition("0"): lag48h}}},
		quiet:   []time.Duration{0, time.Minute, 5 * time.Minute, lastSeen},
	},
	{
		name:    "a reporting partition at 0 lag and 47 hours of lag on ends",
		comment: "Partition 0 reports a lag on ends of 47 hours, and the alert stays empty at every evaluation.",
		reports: steady(0, lag47h, lastSeen),
		exprs:   []exprTest{{expr: newestLag(ourEndsLag), at: lastSeen, samples: map[string]float64{partition("0"): lag47h}}},
		quiet:   everyScrape(0, lastSeen),
	},
	{
		name:    "a fan-out that stops at 30 hours of lag on ends",
		comment: "Every fan-out series stops at 10m, partition 0's last report a lag of 0 and a lag on ends of 30 hours. Its lag on ends reads exactly 48 hours at 18h10m, where the alert stays empty, and the alert fires at the first evaluation past it.",
		reports: steady(0, lag30h, lastSeen),
		exprs: []exprTest{
			{expr: newestLag(ourEndsLag), at: lastSeen + 18*hour, samples: map[string]float64{partition("0"): lag48h}},
			{expr: newestLag(ourEndsLag), at: lastSeen + 18*hour + fanoutScrape, samples: map[string]float64{partition("0"): lag48h + 30}},
		},
		fires: []firing{{lastSeen + 18*hour + fanoutScrape, onPartition("0")}},
		quiet: []time.Duration{lastSeen + 17*hour, lastSeen + 18*hour},
	},
	{
		name:    "after the gate opens, the old owner's last report at 49 hours of lag on ends",
		comment: "Replica a's last report of partition 0, at 10m, gives a lag on ends of 49 hours; replica b takes the partition over and, its gate open, reports both lags at 0 from 10m30s. Once the rule's subquery holds b's report, at 11m, a's counts for nothing.",
		reports: takeover(0, lag49h, 0, 0, 3*hour),
		exprs:   []exprTest{{expr: newestLag(ourEndsLag), at: 11 * time.Minute, samples: map[string]float64{partition("0"): 0}}},
		quiet:   append(everyScrape(11*time.Minute, 30*time.Minute), hour, 2*hour, 3*hour),
	},
	{
		name:    "ours stopped at 49 hours of lag beside another namespace's newer report",
		comment: "Our fan-out stops at 10m, partition 0's last report a lag of 49 hours. Another namespace's fan-out reports its partition 0 at a lag of 0 on to 30m, the newer report from 11m, and its partition 1 at 49 hours of lag and of lag on ends, under a partition count of 2. The rule reads none of those, so they neither quiet our partition 0's lag, which fires from the first evaluation and on past 11m, nor fire the alert for partition 1 or for a silent partition.",
		reports: besideNewerReport(otherNamespace),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: 11 * time.Minute, samples: map[string]float64{partition("0"): lag49h + 60}}},
		fires:   []firing{{0, onPartition("0")}, {5 * time.Minute, onPartition("0")}, {lastSeen, onPartition("0")}, {11 * time.Minute, onPartition("0")}, {20 * time.Minute, onPartition("0")}, {30 * time.Minute, onPartition("0")}},
	},
	{
		name:    "ours stopped at 49 hours of lag beside another project's newer report",
		comment: "The same reports, the other fan-out's in another project and in our namespace. The rule reads none of its reports, and our partition 0's lag fires from the first evaluation and on past 11m, alone.",
		reports: besideNewerReport(otherProject),
		exprs:   []exprTest{{expr: newestLag(ourLag), at: 11 * time.Minute, samples: map[string]float64{partition("0"): lag49h + 60}}},
		fires:   []firing{{0, onPartition("0")}, {5 * time.Minute, onPartition("0")}, {lastSeen, onPartition("0")}, {11 * time.Minute, onPartition("0")}, {20 * time.Minute, onPartition("0")}, {30 * time.Minute, onPartition("0")}},
	},
	{
		name:    "ours stopped at 0 lag beside another namespace that reports",
		comment: "Every series of our fan-out stops at 10m, partition 0's last report a lag of 0, while another namespace's fan-out reports its partitions 0 and 1 at a lag of 0 under a partition count of 2 on to 24h10m. The rule reads none of those: the absence of our lag series for 24 hours fires the alert at 24h10m, with our stack's labels, and the other partition count fires no silence before it.",
		reports: besideReporting(otherNamespace),
		exprs: []exprTest{
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour - fanoutScrape},
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour, samples: map[string]float64{stackLabels(testStack): 1}},
		},
		fires: []firing{{lastSeen + 24*hour, onTestStack}},
	},
	{
		name:    "ours stopped at 0 lag beside another project that reports",
		comment: "The same reports, the other fan-out's in another project and in our namespace. The absence of our lag series fires the alert at 24h10m, alone.",
		reports: besideReporting(otherProject),
		exprs: []exprTest{
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour - fanoutScrape},
			{expr: "absent_over_time(" + ourLag + "[24h])", at: lastSeen + 24*hour, samples: map[string]float64{stackLabels(testStack): 1}},
		},
		fires: []firing{{lastSeen + 24*hour, onTestStack}},
	},
	{
		name:    "our partition 1 silent beside another namespace's partition 1 that reports",
		comment: "Our replica b's partition 1 stops reporting at 10m with a lag of 0, while our replica a's partition 0 reports on and both our replicas serve the partition count of 2. Another namespace's fan-out of three partitions reports its partition 1 at a lag of 0 on to 24h10m. The rule reads none of those: our one partition with no report for 24 hours fires the alert at 24h10m, with no partition label, and the other partition count fires nothing before it.",
		reports: silentBeside(otherNamespace),
		exprs: []exprTest{
			{expr: "count(count by (partition) (last_over_time(" + ourLag + "[24h])))", at: lastSeen + 24*hour, samples: map[string]float64{"": 1}},
			{expr: "max(last_over_time(" + ourConfigured + "[24h]))", at: lastSeen + 24*hour, samples: map[string]float64{"": 2}},
		},
		fires: []firing{{lastSeen + 24*hour, nil}},
	},
	{
		name:    "our partition 1 silent beside another project's partition 1 that reports",
		comment: "The same reports, the other fan-out's in another project and in our namespace. Our silent partition fires the alert at 24h10m, alone.",
		reports: silentBeside(otherProject),
		exprs: []exprTest{
			{expr: "count(count by (partition) (last_over_time(" + ourLag + "[24h])))", at: lastSeen + 24*hour, samples: map[string]float64{"": 1}},
			{expr: "max(last_over_time(" + ourConfigured + "[24h]))", at: lastSeen + 24*hour, samples: map[string]float64{"": 2}},
		},
		fires: []firing{{lastSeen + 24*hour, nil}},
	},
}

// The rule tests of envoy_marks_fanout_lag at production values, the part of the rule tests after
// lagMarker and the whole of horizonFile, are byte for byte a fresh generation of lagGroups with the
// rule's summary and owner, so a change to the table or to those annotations that does not commit
// the tests fails here. With -update the test writes them instead.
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
		if compared := newestLag(selector(series, placeholderStack)) + " > ${seconds}"; !strings.Contains(rule.Expr, compared) {
			t.Fatalf("%s's expression does not compare %s with its threshold, as the groups' promql_expr_tests write it on the test stack", lagRule, newestLag(selector(series, placeholderStack)))
		}
	}
	generated, err := generateLagGroups(rule, false)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	horizon, err := generateLagGroups(rule, true)
	if err != nil {
		t.Fatalf("generate the horizon groups: %v", err)
	}
	raw, err := os.ReadFile(ruleTestsFile)
	if err != nil {
		t.Fatalf("read %s: %v", ruleTestsFile, err)
	}
	head := strings.TrimRight(string(raw), "\n") + "\n\n"
	if at := strings.Index(string(raw), lagMarker); at >= 0 {
		head = string(raw[:at])
	}
	for _, row := range []struct{ path, fresh string }{
		{ruleTestsFile, head + lagMarker + generated},
		{horizonFile, horizonHead + horizon},
	} {
		if *update {
			if err := os.WriteFile(row.path, []byte(row.fresh), 0o644); err != nil {
				t.Fatalf("write %s: %v", row.path, err)
			}
			continue
		}
		committed, err := os.ReadFile(row.path)
		if err != nil {
			t.Fatalf("read %s: %v", row.path, err)
		}
		if string(committed) != row.fresh {
			t.Errorf("the generated groups of %s are not a fresh generation of %s's tests: commit them with the change (go test -run '^TestTheLagRuleTestsAreAFreshGeneration$' ./alertrules/ -update writes them, from packages/envoy)", row.path, lagRule)
		}
	}
}

func generateLagGroups(rule alertrules.Rule, horizon bool) (string, error) {
	annotations := []string{"summary: " + rule.Summary}
	if rule.Owner != "" {
		annotations = append(annotations, "owner: "+rule.Owner)
	}
	for _, a := range annotations {
		if strings.Contains(a[strings.Index(a, ": ")+2:], ": ") || strings.Contains(a, " #") {
			return "", fmt.Errorf("the annotation %q is no plain YAML scalar", a)
		}
	}
	step := fanoutScrape
	if horizon {
		step = horizonStep
	}
	var b strings.Builder
	for _, g := range lagGroups {
		if g.horizon != horizon {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		for _, line := range wrap(g.comment, 100-len("  # ")) {
			b.WriteString("  # " + line + "\n")
		}
		fmt.Fprintf(&b, "  - name: '%s: %s'\n    interval: %s\n    input_series:\n", lagRule, strings.ReplaceAll(g.name, "'", "''"), promDuration(step))
		for _, r := range g.reports {
			if r.from%step != 0 || r.to%step != 0 || r.to < r.from {
				return "", fmt.Errorf("group %q: a report from %s to %s is no run of scrapes", g.name, r.from, r.to)
			}
			stack := r.stack
			if stack == (alertrules.Stack{}) {
				stack = testStack
			}
			labels := stackLabels(stack) + "," + replicas[r.replica]
			if r.partition != "" {
				labels = fmt.Sprintf("partition=%q,%s", r.partition, labels)
			}
			values := fmt.Sprintf("%sx%d", strconv.FormatFloat(r.value, 'f', -1, 64), (r.to-r.from)/step)
			if blanks := r.from / step; blanks > 0 {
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
			for _, labels := range slices.Sorted(maps.Keys(e.samples)) {
				fmt.Fprintf(&b, "          - labels: '{%s}'\n            value: %s\n", labels, strconv.FormatFloat(e.samples[labels], 'f', -1, 64))
			}
		}
		b.WriteString("    alert_rule_test:\n")
		listed := map[time.Duration]bool{}
		var quiet []time.Duration
		if len(g.fires) > 0 {
			if !slices.IsSortedFunc(g.fires, func(a, b firing) int { return int(a.at - b.at) }) {
				return "", fmt.Errorf("group %q: its fires are not in order of time", g.name)
			}
			quiet = every(step, 0, g.fires[0].at-step)
		}
		quiet = append(quiet, g.quiet...)
		entries := map[time.Duration]string{}
		for _, at := range quiet {
			if at%step != 0 {
				return "", fmt.Errorf("group %q: it lists the alert at %s, which is no evaluation", g.name, at)
			}
			if listed[at] {
				continue
			}
			listed[at] = true
			entries[at] = fmt.Sprintf("      - {eval_time: %s, alertname: %s, exp_alerts: []}\n", promDuration(at), lagRule)
		}
		for _, fire := range g.fires {
			if fire.at%step != 0 || listed[fire.at] {
				return "", fmt.Errorf("group %q: it fires at %s, which is no evaluation or is listed twice", g.name, fire.at)
			}
			listed[fire.at] = true
			var e strings.Builder
			fmt.Fprintf(&e, "      - eval_time: %s\n        alertname: %s\n        exp_alerts:\n", promDuration(fire.at), lagRule)
			prefix := "          - "
			if len(fire.labels) > 0 {
				fmt.Fprintf(&e, "%sexp_labels:\n", prefix)
				for _, name := range slices.Sorted(maps.Keys(fire.labels)) {
					fmt.Fprintf(&e, "              %s: %q\n", name, fire.labels[name])
				}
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
