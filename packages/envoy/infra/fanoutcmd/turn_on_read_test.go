package fanoutcmd

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// requireFailed holds report to exit 1 with check failed, its detail naming detail.
func requireFailed(t *testing.T, code int, report turnon.Report, check, detail string) {
	t.Helper()
	c, ok := reportCheck(report, check)
	if code != 1 || report.Passed() || !ok || c.Result != turnon.Fail || !strings.Contains(c.Detail, detail) {
		t.Errorf("exit %d, check %s %+v (found %t); want exit 1 with it failed naming %q; failed: %v", code, check, c, ok, detail, failedOf(report))
	}
}

// requirePassed holds report to exit 0 with every check passed.
func requirePassed(t *testing.T, code int, report turnon.Report) {
	t.Helper()
	if code != 0 || !report.Passed() {
		t.Errorf("exit %d; want 0 with every check passed; failed: %v", code, failedOf(report))
	}
}

// The command prints one JSON report, with the applied commit, the sorted owners and the marks-on
// object named exactly as given with its state, and exits 0 only where every check passed: absent
// on a 404 and present on a found object pass, an object read answered 403 is unreadable and exits
// 1, an object that answers 503 to every read is unreadable within the object read's bound and
// exits 1, one failed check is named and exits 1, and a malformed input exits 2 before any read.
func TestTheTurnOnReadCommandPrintsOneReportAndExits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		state  turnon.ObjectState
		code   int
	}{
		{http.StatusNotFound, turnon.ObjectAbsent, 0},
		{http.StatusOK, turnon.ObjectPresent, 0},
		{http.StatusForbidden, turnon.ObjectUnreadable, 1},
	} {
		t.Run(fmt.Sprintf("the object answering %d", row.status), func(t *testing.T) {
			s := newTurnOnStack(t)
			s.object.Store(int64(row.status))
			code, stdout := runTurnOnRead(t, s.args(t).list(), s.apis())
			report := decodeTurnOnReport(t, stdout)
			if code != row.code {
				t.Errorf("exit %d, want %d; failed: %v", code, row.code, failedOf(report))
			}
			if report.AppliedCommit != appliedCommit || !reflect.DeepEqual(report.Owners, []turnon.Owner{stackOwner}) {
				t.Errorf("the report names commit %q and owners %+v, want %s and the controller", report.AppliedCommit, report.Owners, appliedCommit)
			}
			if report.MarksOnObject != (turnon.ObjectReport{Name: testObject, State: row.state}) {
				t.Errorf("marks_on_object is %+v, want %s %s", report.MarksOnObject, testObject, row.state)
			}
			if !strings.HasSuffix(stdout, "}\n") || strings.Count(stdout, "\n") != 1 {
				t.Errorf("stdout %q is not one JSON document on one line", stdout)
			}
		})
	}
	t.Run("the object answering 503 to every read", func(t *testing.T) {
		s := newTurnOnStack(t)
		s.object.Store(http.StatusServiceUnavailable)
		start := time.Now()
		code, stdout := runTurnOnRead(t, s.args(t).list(), s.apis())
		if took := time.Since(start); took > 3*marksobject.ReadTimeout {
			t.Errorf("the read took %s, want it within the object read's bound of %s and the stand-ins' answers", took, marksobject.ReadTimeout)
		}
		report := decodeTurnOnReport(t, stdout)
		requireFailed(t, code, report, "object_read", "503")
		if report.MarksOnObject != (turnon.ObjectReport{Name: testObject, State: turnon.ObjectUnreadable}) {
			t.Errorf("marks_on_object is %+v, want %s unreadable", report.MarksOnObject, testObject)
		}
	})
	t.Run("one failed check", func(t *testing.T) {
		s := newTurnOnStack(t)
		args := s.args(t)
		args.hostUsers = appliedCommit + ":agent-host-7"
		code, stdout := runTurnOnRead(t, args.list(), s.apis())
		report := decodeTurnOnReport(t, stdout)
		requireFailed(t, code, report, "host_users", "agent-host-7")
		if failed := failedOf(report); len(failed) != 1 {
			t.Errorf("the failed checks are %q, want host_users alone", failed)
		}
	})
	t.Run("the owners sorted by key", func(t *testing.T) {
		report := turnon.Judge(turnon.Reading{Inputs: turnon.Inputs{Owners: turnon.Owners{{Owner: turnon.Owner{Key: "zeta"}, On: true}, {Owner: turnon.Owner{Key: "alpha"}, On: true}}}})
		if keys := []string{report.Owners[0].Key, report.Owners[1].Key}; !reflect.DeepEqual(keys, []string{"alpha", "zeta"}) {
			t.Errorf("the owners are %v, want sorted by key", keys)
		}
	})
	for name, change := range map[string]func(a *turnOnArgs){
		"an applied commit in upper case":  func(a *turnOnArgs) { a.applied = strings.ToUpper(appliedCommit) },
		"a population with no commit":      func(a *turnOnArgs) { a.population = strings.SplitN(a.population, ":", 2)[1] },
		"an owner-serves commit too short": func(a *turnOnArgs) { a.ownerServes = a.ownerServes[1:] },
		"a marks-on object that is none":   func(a *turnOnArgs) { a.object = appliedCommit + ":none" },
		"a marks-on object of no bucket":   func(a *turnOnArgs) { a.object = appliedCommit + ":example-marks-on/marks-on" },
		"a mark owner of upper case":       func(a *turnOnArgs) { a.markOwners = appliedCommit + ":Example-Mark-Owner" },
		"no credential file":               func(a *turnOnArgs) { a.creds = filepath.Join(filepath.Dir(a.creds), "absent.creds") },
		"an owner-serves file that is gone": func(a *turnOnArgs) {
			a.ownerServes = appliedCommit + ":" + filepath.Join(filepath.Dir(a.creds), "absent.json")
		},
		"no owner-serves label":                func(a *turnOnArgs) { a.label = "" },
		"an owner-serves label with no commit": func(a *turnOnArgs) { a.label = standInLabel },
		"an owner-serves label that is no label key": func(a *turnOnArgs) {
			a.label = appliedCommit + ":example.com/owner serves"
		},
		"an owner-serves label of an empty name": func(a *turnOnArgs) { a.label = appliedCommit + ":example.com/" },
		"no hub release":                         func(a *turnOnArgs) { a.release = "" },
		"a hub release with no commit":           func(a *turnOnArgs) { a.release = testRelease },
		"a hub release that is no name":          func(a *turnOnArgs) { a.release = appliedCommit + ":Hub_A" },
		"no stack":                               func(a *turnOnArgs) { a.stack = "" },
		"a stack with no commit":                 func(a *turnOnArgs) { a.stack = strings.SplitN(a.stack, ":", 2)[1] },
		"a stack of two parts":                   func(a *turnOnArgs) { a.stack = appliedCommit + ":example-project/example-cluster" },
		"a stack with an empty cluster":          func(a *turnOnArgs) { a.stack = appliedCommit + ":example-project//example-ns" },
		"a stack whose namespace is no label":    func(a *turnOnArgs) { a.stack = appliedCommit + `:example-project/example-cluster/example"ns` },
	} {
		t.Run(name, func(t *testing.T) {
			s := newTurnOnStack(t)
			args := s.args(t)
			change(&args)
			code, stdout := runTurnOnRead(t, args.list(), s.apis())
			if code != 2 || stdout != "" {
				t.Errorf("exit %d, stdout %q; want exit 2 and no report", code, stdout)
			}
			if reads := s.requests.Load() + s.stores.reads.Load(); reads != 0 || s.inCluster.getCount() != 0 {
				t.Errorf("the stand-ins took %d reads before the exit 2, want none", reads)
			}
		})
	}
	t.Run("a flag missing", func(t *testing.T) {
		s := newTurnOnStack(t)
		args := s.args(t).list()
		code, stdout := runTurnOnRead(t, args[:len(args)-2], s.apis())
		if code != 2 || stdout != "" {
			t.Errorf("exit %d, stdout %q; want exit 2 and no report", code, stdout)
		}
	})
	for flag, field := range map[string]func(a *turnOnArgs) *string{
		turnon.InputOwnerServesLabel: func(a *turnOnArgs) *string { return &a.label },
		turnon.InputHubRelease:       func(a *turnOnArgs) *string { return &a.release },
		turnon.InputStack:            func(a *turnOnArgs) *string { return &a.stack },
	} {
		t.Run(flag+" at another commit", func(t *testing.T) {
			s := newTurnOnStack(t)
			args := s.args(t)
			value := field(&args)
			*value = olderCommit + (*value)[len(appliedCommit):]
			code, stdout := runTurnOnRead(t, args.list(), s.apis())
			requireFailed(t, code, decodeTurnOnReport(t, stdout), flag, olderCommit)
		})
	}
}

// marks-v-production (2)'s malformed owner-serves files: one with a field missing and one with
// another state each fail the owner_serves check and exit 1.
func TestMarksVProduction2OwnerServes(t *testing.T) {
	t.Parallel()
	for name, contents := range map[string]string{
		"a field missing": strings.Replace(ownerServesFile(stackOwner, "on"), `"cluster":"example-cluster",`, "", 1),
		"another state":   ownerServesFile(stackOwner, "paused"),
	} {
		t.Run(name, func(t *testing.T) {
			s := newTurnOnStack(t)
			args := s.args(t)
			args.ownerServes = appliedCommit + ":" + writeFile(t, "owner-serves-staging.json", contents)
			code, stdout := runTurnOnRead(t, args.list(), s.apis())
			report := decodeTurnOnReport(t, stdout)
			requireFailed(t, code, report, turnon.InputOwnerServes, "")
			if len(report.Owners) != 0 {
				t.Errorf("the report names the owners %+v of a refused file", report.Owners)
			}
		})
	}
}

// marks-v-production (2)'s population cases: a --population from another commit and a file without
// both figures each fail the population check; S = 0.4 sizes the stores at one start a minute.
func TestMarksVProduction2Population(t *testing.T) {
	t.Parallel()
	t.Run("another commit", func(t *testing.T) {
		s := newTurnOnStack(t)
		args := s.args(t)
		args.population = olderCommit + args.population[len(appliedCommit):]
		code, stdout := runTurnOnRead(t, args.list(), s.apis())
		requireFailed(t, code, decodeTurnOnReport(t, stdout), turnon.InputPopulation, olderCommit)
	})
	t.Run("one figure", func(t *testing.T) {
		s := newTurnOnStack(t)
		args := s.args(t)
		args.population = appliedCommit + ":" + writeFile(t, "population.json", `{"live": 4000}`)
		code, stdout := runTurnOnRead(t, args.list(), s.apis())
		requireFailed(t, code, decodeTurnOnReport(t, stdout), turnon.InputPopulation, "starts_per_minute")
	})
	const live = 4_000
	ends := topology.SessionEndsNeedBytes(live, 1, 1)
	for _, row := range []struct {
		name  string
		limit int64
		pass  bool
	}{
		{"S = 0.4 against envoy_session_ends sized for S = 1", roomFor(ends), true},
		{"S = 0.4 against envoy_session_ends one byte short of S = 1", roomFor(ends) - 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newTurnOnStack(t)
			s.stores = passingStores(turnon.Population{Live: live, StartsPerMinute: 1}, testPartitions)
			s.stores.setMaxBytes("KV_"+native.EndsBucket, row.limit)
			args := s.args(t)
			args.population = appliedCommit + ":" + writeFile(t, "population.json", fmt.Sprintf(`{"live": %d, "starts_per_minute": 0.4}`, live))
			code, stdout := runTurnOnRead(t, args.list(), s.apis())
			report := decodeTurnOnReport(t, stdout)
			if row.pass {
				requirePassed(t, code, report)
				return
			}
			requireFailed(t, code, report, "store_room."+native.EndsBucket, "S = 1")
		})
	}
}

// marks-v-production (3): a Deployment of the owner's name and label planted on the cluster the
// read runs in, with the named cluster's Deployment unlabelled, fails the owner check.
func TestMarksVProduction3(t *testing.T) {
	t.Parallel()
	s := newTurnOnStack(t)
	s.owner.put(t, stackOwner.Namespace, stackOwner.Deployment, map[string]string{"app.kubernetes.io/name": "example-owner"})
	s.inCluster.put(t, stackOwner.Namespace, stackOwner.Deployment, ownerServesLabels())
	code, stdout := runTurnOnRead(t, s.args(t).list(), s.apis())
	requireFailed(t, code, decodeTurnOnReport(t, stdout), "owner.controller", standInLabel)
}

// marks-v-production (4): a named cluster whose GKE answer gives no endpoint, as one with only a
// DNS-based endpoint does, or no CA fails the owner check.
func TestMarksVProduction4(t *testing.T) {
	t.Parallel()
	for _, lacks := range []string{"endpoint", "ca"} {
		t.Run("no "+lacks, func(t *testing.T) {
			s := newTurnOnStack(t)
			s.clusters[ownerCluster] = gkeCluster{kube: s.owner, lacks: lacks}
			code, stdout := runTurnOnRead(t, s.args(t).list(), s.apis())
			requireFailed(t, code, decodeTurnOnReport(t, stdout), "owner.controller", "")
			if got := s.owner.getCount(); got != 0 {
				t.Errorf("the owner's cluster took %d requests, want none", got)
			}
		})
	}
}

// marks-v-production (7): after a pass, a later commit of the owner-serves file moves the owner to
// another cluster with its state on; the read at that commit checks the owner on the new cluster
// and passes, and a read given the file at the older commit fails its owner_serves check.
func TestMarksVProduction7(t *testing.T) {
	t.Parallel()
	s := newTurnOnStack(t)
	first := s.args(t)
	first.applied = olderCommit
	for _, input := range first.committed() {
		*input = olderCommit + (*input)[len(appliedCommit):]
	}
	code, stdout := runTurnOnRead(t, first.list(), s.apis())
	requirePassed(t, code, decodeTurnOnReport(t, stdout))

	moved := stackOwner
	moved.Cluster = "example-new-cluster"
	newCluster := newKubeCluster(t, standInToken)
	newCluster.put(t, moved.Namespace, moved.Deployment, ownerServesLabels())
	s.clusters["projects/"+standInProject+"/locations/us-west1/clusters/example-new-cluster"] = gkeCluster{kube: newCluster}
	s.owner.remove(stackOwner.Namespace, stackOwner.Deployment)

	second := s.args(t)
	second.ownerServes = appliedCommit + ":" + writeFile(t, "owner-serves-staging.json", ownerServesFile(moved, "on"))
	code, stdout = runTurnOnRead(t, second.list(), s.apis())
	report := decodeTurnOnReport(t, stdout)
	requirePassed(t, code, report)
	if !reflect.DeepEqual(report.Owners, []turnon.Owner{moved}) || !newCluster.got(deploymentPath(moved.Namespace, moved.Deployment)) {
		t.Errorf("the read at the later commit checked %+v, and reached the new cluster %t; want the moved owner there", report.Owners, newCluster.got(deploymentPath(moved.Namespace, moved.Deployment)))
	}

	older := second
	older.ownerServes = first.ownerServes
	code, stdout = runTurnOnRead(t, older.list(), s.apis())
	requireFailed(t, code, decodeTurnOnReport(t, stdout), turnon.InputOwnerServes, olderCommit)
}

// wait-object exits 0 once every fan-out target reads its marks-on series as 1, and 1 at its
// deadline while one reads 0, naming it.
func TestTheWaitObjectCommandExitsByItsWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		code  int
	}{{"1", 0}, {"0", 1}} {
		t.Run("the third target at "+row.value, func(t *testing.T) {
			s := newTurnOnStack(t)
			for _, instance := range []string{"hub-a-fanout-0:8090", "hub-a-fanout-1:8090"} {
				s.setSeries(service.MarksOnObjectSeries, instance, "1")
			}
			s.setSeries(service.MarksOnObjectSeries, "hub-a-fanout-2:8090", row.value)
			var stdout, stderr strings.Builder
			code := waitObject(context.Background(), []string{"--hub-release", testRelease, "--deadline", "2s"}, &stdout, &stderr, s.apis())
			if code != row.code {
				t.Errorf("exit %d, want %d; stderr %q", code, row.code, stderr.String())
			}
			if row.code == 1 && !strings.Contains(stderr.String(), "hub-a-fanout-2:8090") {
				t.Errorf("stderr %q does not name the third target", stderr.String())
			}
		})
	}
	for name, args := range map[string][]string{
		"a deadline that does not parse": {"--hub-release", testRelease, "--deadline", "soon"},
		"no hub release":                 {"--deadline", "2s"},
		"a hub release that is no name":  {"--hub-release", "Hub_A", "--deadline", "2s"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTurnOnStack(t)
			var stdout, stderr strings.Builder
			if code := waitObject(context.Background(), args, &stdout, &stderr, s.apis()); code != 2 || s.requests.Load() != 0 {
				t.Errorf("exit %d after %d requests, want exit 2 before any", code, s.requests.Load())
			}
		})
	}
}
