package textcheck

//ci:reads packages/daemon/**/*.go readScenarioPoolFiles walks ../.., passing over testdata, node_modules, vendor and dot directories, and parses every .go file it finds, test files included (TestEveryRecorderScenarioIsListedWithThePoolsItOpens)

import (
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// recorderScenarios are the module's setunset.Run calls, by file from the module's root and test:
// the daemon module's 6 of the plan's Appendix D ("The recorder scenarios").
var recorderScenarios = []string{
	"cmd/legion/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/admit/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/record/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/testpg/testdb/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/workflow/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
}

// scenarioPoolRoutes is the routes table of the plan's K5 step 2 for this module: each pool a
// scenario opens, by file and function, with how it takes the copy policy (a ShouldPing that
// answers true, set before pgxpool.NewWithConfig and its first acquire). A pool counts only where
// the walk also finds the policy applied to its configuration on the path the scenario takes.
var scenarioPoolRoutes = map[string]scenarioPoolRoute{
	"internal/store/store.go open": {how: "store.OpenConfiguredForTest(ctx, dsn, configure) applies configure after the store's " +
		"own settings and before the pool opens: testpg.CopyPolicy() from mergeHistoryDatabase, applyArchitectUpgrade, " +
		"storeWithholding, preEntryStore, emptyStore and storeBeforeTheReviewedHead, shared.CopyPolicy() from testpg's CloneStore"},
	"internal/testpg/template.go ClonePool": {how: "store.PoolConfigConfiguredForTest(dsn, shared.CopyPolicy()) answers the daemon's " +
		"configuration with the copy policy made after its own ShouldPing, before the pool opens (migratedPool)"},
	"internal/testpg/testdb/template.go Template.prepare": {how: "the template's admin pool takes the policy SetCopyPolicy gave " +
		"the Template (s.pools) before it opens: testpg.Main's from setunset.InCopy for the package's shared template, and " +
		"the testdb body's PingEveryAcquireForTest for its fixture"},
	"internal/testpg/testdb/copy_policy.go NewPoolConfiguredForTest": {how: "testdb.NewPoolConfiguredForTest(ctx, dsn, configure): the " +
		"testdb body's migrate callback and clone readers pass PingEveryAcquireForTest, storeBeforeTheReviewedHead's pool " +
		"testpg.CopyPolicy()"},
}

// scenarioPoolHarness are the harness policies, by the directory and the expression that reads
// them: each is set once, before the harness starts, and is nil outside the copies.
var scenarioPoolHarness = map[string]string{
	"internal/testpg/testdb s.pools": "the policy Template.SetCopyPolicy gives a Template before its Main: testpg.Main sets " +
		"testdb.PingEveryAcquireForTest on the package's shared template where setunset.InCopy, and the testdb body on its " +
		"fixture; Template.CopyPolicy answers it, and testpg.CopyPolicy that of the shared template",
}

// scenarioPoolsExempt are the functions the name-level walk reaches from a scenario that no
// scenario runs, each with why, the scenarios whose walk reaches it and the pools it would open;
// the walk enters none of them.
var scenarioPoolsExempt = map[string]scenarioPoolExemption{
	"cmd/legion/cli.go newRoot": {
		why: "the legion command tree, whose commands open their own stores from the configuration they read " +
			"(merge-history-report's runMergeHistoryReport among them). Only the cmd/legion scenario reaches it, by name: " +
			"its st.Close() matches every method named Close, among them test rigs' that run the CLI; the scenario runs " +
			"no command (mergeHistoryDatabase, a ParseConfig and a read on the store alone)",
		by:    []string{"cmd/legion/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/approved_version_news_live_test.go versionNewsLive.boot": {
		why: "the approved-version-news live proof's boot opens and migrates a fresh daemon store before starting a " +
			"whole daemon. The daemon scenario constructs no versionNewsLive and boots only a scratch Dispatch child; " +
			"name-level matches of the live rigs' methods reach this unrelated boot",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/approved_version_news_sessions_live_test.go sessionsLive.newRun": {
		why: "the sessions live proof's run setup opens and migrates its own store, then prepares its model-backed " +
			"runtime. The daemon scenario constructs no sessionsLive or sessionsRun; the walk reaches their setup " +
			"through method-name matches, not a scenario call",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/daemon.go run": {
		why: "the production daemon's start opens its own configured store. The daemon scenario never runs the daemon: " +
			"its podUpdateRig only applies a migration on storeWithholding's supplied pool, and its starts and stops " +
			"belong to a scratch Dispatch child process. Name-matched test rig methods reach the daemon start",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/delivery_rank_live_test.go deliveryRankProof.withBoard": {
		why: "a delivery-rank live proof's board pool, a test-only helper of the delivery rank's live tests. Only the " +
			"internal/daemon scenario reaches it, by name (its scratch Dispatch's d.stop() matches every method named " +
			"stop); the scenario never builds a deliveryRankProof",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/daemon/delivery_rank_live_test.go deliveryRankProof.withBoard"},
	},
	"internal/daemon/delivery_rank_live_test.go rankBoardRig.project": {
		why: "a delivery-rank live proof's project pool, a test-only helper of the delivery rank's live tests. Only the " +
			"internal/daemon scenario reaches it, by name (its scratch Dispatch's d.start() matches every method named " +
			"start); the scenario never builds a rankBoardRig",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/daemon/delivery_rank_live_test.go rankBoardRig.project"},
	},
	"internal/daemon/delivery_rank_live_test.go rankProject.seedTree": {
		why: "the delivery-rank live proof's tree seed opens and migrates a store on its rank project's database. " +
			"The daemon scenario builds no rankProject and calls no seedTree; method-name matches of unrelated " +
			"rigs' seed methods reach it",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/idle_rig_test.go idleWakeRig.seed": {
		why: "the idle-wake tests' seed opens a store on its rig's daemon configuration to write an issue's rows. " +
			"The daemon scenario builds no idleWakeRig and seeds no idle-wake issue; name-matched start, running " +
			"and seed methods reach this unrelated rig",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/outbox_test.go outboxTreeStore": {
		why: "the outbox tests' tree-barrier setup opens a store on the pool a test supplies and opens tree lifecycles. " +
			"The daemon scenario builds no outbox and calls no outboxTreeStore; the name-level method walk through " +
			"the outbox test rigs reaches their setup",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/owedwrite_test.go blocked": {
		why: "the owed-write outage tests' blocked pool, a test-only fault helper. Only the internal/daemon scenario " +
			"reaches it, by name (d.stop() matches every method named stop, whose rigs reach owedWriteRig.block); the " +
			"scenario never builds an owedWriteRig",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/daemon/owedwrite_test.go blocked"},
	},
	"internal/daemon/podupdate_fleet_test.go fleetRig.restart": {
		why: "the fleet pod-update tests' restart opens a second store and supervisor on the fleet rig's database. " +
			"The daemon scenario builds no fleetRig and restarts only a scratch Dispatch child, not a supervisor; " +
			"method-name matches reach this unrelated restart",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/podupdate_test.go podUpdateRig.restart": {
		why: "the pod-update tests' restart opens a second store and supervisor on the rig's database. The daemon " +
			"scenario constructs a podUpdateRig only with t, ctx and the already configured pool to call migrate; " +
			"it never calls this rig's restart, which the method-name walk reaches through other test rigs",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
	"internal/daemon/resume_rule_test.go seedWorkflowTree": {
		why: "the workflow resume tests' seed opens a store on a supplied DSN to write running trees, claims and slots. " +
			"The daemon scenario seeds no workflow tree and calls no seedWorkflowTree; method-name matches of the " +
			"unrelated dequeue and admission rigs reach this helper",
		by:    []string{"internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/store/store.go open"},
	},
}

// scenarioPoolFiles is the module's parse, made once for the test binary.
var scenarioPoolFiles = sync.OnceValues(func() ([]*scenarioPoolFile, error) { return readScenarioPoolFiles("../..") })

// Each setunset.Run call of the module is a scenario of the plan's Appendix D, and every pool the
// scenario opens, as the name-level walk finds it (recorder_scenario_walk_test.go), is a pool of a
// route of scenarioPoolRoutes opened with the copy policy, or is in a function of
// scenarioPoolsExempt that no scenario runs. The subtests after the module's own plant a route call
// changed back to plain store.Open, and a scenario the list does not hold, and fail unless the
// inventory names each.
func TestEveryRecorderScenarioIsListedWithThePoolsItOpens(t *testing.T) {
	t.Parallel()
	files, err := scenarioPoolFiles()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	t.Run("the module", func(t *testing.T) {
		t.Parallel()
		requireScenarioPools(t, scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/legion/daemon", files),
			scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt))
	})
	t.Run("a route call of storeWithholding changed back to store.Open", func(t *testing.T) {
		t.Parallel()
		planted := plantScenarioPoolFile(t, files, "internal/daemon/boot_slots_test.go", func(source string) string {
			return replaceOnce(t, source, "store.OpenConfiguredForTest(context.Background(), dsn, testpg.CopyPolicy())", "store.Open(context.Background(), dsn)")
		})
		inv := scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/legion/daemon", planted), scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt)
		requireScenarioPoolOffence(t, inv, "internal/daemon/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset: pgxpool.NewWithConfig internal/store/store.go open",
			"is a route's pool reached without the copy policy")
	})
	t.Run("a scenario the list does not hold", func(t *testing.T) {
		t.Parallel()
		file := "internal/record/planted_setunset_test.go"
		planted := addScenarioPoolFile(t, files, file, "package record\n\nimport (\n\t\"testing\"\n\n\t\"github.com/sjawhar/envoy/testdbcost/setunset\"\n)\n\n"+
			"func TestAPlantedScenario(t *testing.T) {\n\tsetunset.Run(t, setunset.Scenario{Run: func(t *testing.T) {}})\n}\n")
		inv := scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/legion/daemon", planted), scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt)
		if extra := scenarioPoolDifference(inv.listed, recorderScenarios); !slices.Equal(extra, []string{file + " TestAPlantedScenario"}) {
			t.Fatalf("the planted scenario lists as %q beyond recorderScenarios; want exactly it", extra)
		}
	})
}

// requireScenarioPools fails t on each difference between inv and this file's tables.
func requireScenarioPools(t *testing.T, inv *scenarioPoolInventory) {
	t.Helper()
	if missing, extra := scenarioPoolDifference(recorderScenarios, inv.listed), scenarioPoolDifference(inv.listed, recorderScenarios); len(missing)+len(extra) > 0 {
		t.Errorf("the module's setunset.Run calls are not the plan's Appendix D scenarios:\n\tlisted, not called:\n\t\t%s\n\tcalled, not listed:\n\t\t%s",
			strings.Join(missing, "\n\t\t"), strings.Join(extra, "\n\t\t"))
	}
	if len(inv.offences) > 0 {
		t.Errorf("%d pools a scenario reaches are in no route that passes the copy policy and in no exemption:\n\t%s\n"+
			"open each through a route of scenarioPoolRoutes with the copy policy, or, only where no scenario runs it, list the function the walk reaches it through in scenarioPoolsExempt with why",
			len(inv.offences), strings.Join(inv.offences, "\n\t"))
	}
	for site, route := range scenarioPoolRoutes {
		if len(inv.usedRoutes[site]) == 0 {
			t.Errorf("route %s (%s) is opened with the copy policy by no scenario: drop it from scenarioPoolRoutes", site, route.how)
		}
	}
	for key := range scenarioPoolHarness {
		if !inv.usedHarness[key] {
			t.Errorf("harness policy %s passes the copy policy to no route a scenario reaches: drop it from scenarioPoolHarness", key)
		}
	}
	for site, exemption := range scenarioPoolsExempt {
		if len(inv.usedExempt[site]) == 0 {
			t.Errorf("exemption %s is reached by no scenario: drop it from scenarioPoolsExempt", site)
			continue
		}
		if got := inv.usedExempt[site]; !slices.Equal(got, exemption.by) {
			t.Errorf("exemption %s is reached by the scenarios %q, not %q: name exactly those whose walk reaches it", site, got, exemption.by)
		}
		if got := inv.exemptOpens[site]; !slices.Equal(got, exemption.opens) {
			t.Errorf("exemption %s hides the pools %q, not %q: name exactly the pools it exempts", site, got, exemption.opens)
		}
	}
}

// requireScenarioPoolOffence fails t unless inv holds an offence that begins with prefix and says
// why.
func requireScenarioPoolOffence(t *testing.T, inv *scenarioPoolInventory, prefix, why string) {
	t.Helper()
	for _, offence := range inv.offences {
		if strings.HasPrefix(offence, prefix) && strings.Contains(offence, why) {
			return
		}
	}
	t.Fatalf("the planted defect is not named: no offence begins %q and says %q; the inventory found:\n\t%s", prefix, why, strings.Join(inv.offences, "\n\t"))
}

// scenarioPoolDifference is each of a not in b, as a multiset.
func scenarioPoolDifference(a, b []string) []string {
	rest := slices.Clone(b)
	var out []string
	for _, item := range a {
		if i := slices.Index(rest, item); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		out = append(out, item)
	}
	return out
}

// replaceOnce is source with old replaced by new, failing t unless old occurs exactly once.
func replaceOnce(t *testing.T, source, old, new string) string {
	t.Helper()
	if n := strings.Count(source, old); n != 1 {
		t.Fatalf("the planted defect replaces %q, which the source holds %d times, not once", old, n)
	}
	return strings.Replace(source, old, new, 1)
}

// plantScenarioPoolFile is files with relative's source changed by change.
func plantScenarioPoolFile(t *testing.T, files []*scenarioPoolFile, relative string, change func(string) string) []*scenarioPoolFile {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("../..", filepath.FromSlash(relative)))
	if err != nil {
		t.Fatal(err)
	}
	planted, err := parseScenarioPoolFile(token.NewFileSet(), relative, []byte(change(string(source))))
	if err != nil {
		t.Fatal(err)
	}
	out := slices.Clone(files)
	for i, file := range out {
		if file.relative == relative {
			out[i] = planted
			return out
		}
	}
	t.Fatalf("the module holds no %s", relative)
	return nil
}

// addScenarioPoolFile is files with a file relative of source added.
func addScenarioPoolFile(t *testing.T, files []*scenarioPoolFile, relative, source string) []*scenarioPoolFile {
	t.Helper()
	added, err := parseScenarioPoolFile(token.NewFileSet(), relative, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(files), added)
}
