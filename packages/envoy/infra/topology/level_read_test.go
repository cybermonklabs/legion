package topology

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/staticcensus"
)

const (
	barrierFamily = "notifications.envoy.hold.barrier"
	contextFamily = "notifications.envoy.context.>"
)

type levelReading struct {
	servers map[string]int
	err     error
}

// levelsRead gives each family its level by its row's capture and answers one reading of the
// servers after another, the last one again and again. asked holds the level each reading was for.
type levelsRead struct {
	denying  map[string]int
	setting  int
	readings []levelReading
	asked    []int
}

func (r *levelsRead) told() loginLevels {
	return loginLevels{
		denying: func(row staticcensus.Family) int { return r.denying[row.Capture] },
		setting: r.setting,
		servers: func(_ context.Context, needed int) (map[string]int, error) {
			r.asked = append(r.asked, needed)
			reading := r.readings[min(len(r.asked), len(r.readings))-1]
			return reading.servers, reading.err
		},
	}
}

func hubAt(levels ...int) levelReading {
	servers := map[string]int{}
	for i, level := range levels {
		servers["hub-"+string(rune('0'+i))] = level
	}
	return levelReading{servers: servers}
}

func judgeOf(t *testing.T, levels loginLevels, cut bool, users configMapsInMemory) captureJudge {
	t.Helper()
	pod, err := readPodInput(func(key string) (string, bool) {
		value, ok := passingEnv(nil)[key]
		return value, ok
	})
	if err != nil {
		t.Fatalf("read the pod input: %v", err)
	}
	pod.expect = preCut
	if cut {
		pod.expect = postCut
	}
	return newCaptureJudge(levels, pod, users.open)
}

func publisherOf(family string) configMapsInMemory {
	return configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-b", userB, `"`+family+`"`))}}
}

// A row that adds a protected capture is judged by the login level first: owed while the stack's
// setting is below the level its families need together, or no level denies one of them; awaited
// while the setting is enough and the servers are not there, but owed on a cut stack where there is
// no reading of them at all; and only then refused for a fault of the deny read, or allowed. The
// servers are asked for the highest level the families need, and not at all where the setting is
// too low. Each case's break is the rule it names dropped from the judgement.
func TestTheLoginLevelJudgesACaptureBeforeTheDenyRead(t *testing.T) {
	t.Parallel()
	both := map[string]int{barrierFamily: 1, contextFamily: 2}
	unread := levelReading{err: errors.New("a client of an older login service is open")}
	for _, c := range []struct {
		name     string
		levels   *levelsRead
		cut      bool
		users    configMapsInMemory
		captures []string
		outcome  reconcile.Outcome
		why      []string
		unnamed  string
		asked    []int
	}{
		{name: "a capture of no protected family", levels: &levelsRead{denying: both}, captures: []string{"notifications.agent.>"}},
		{name: "no level known", captures: []string{contextFamily, barrierFamily}, users: publisherOf(barrierFamily), outcome: reconcile.CapturesOwed,
			why: []string{"waiting for the auth service: this release cannot read that it denies " + contextFamily + ", " + barrierFamily}},
		{name: "a family that no level denies", levels: &levelsRead{denying: map[string]int{barrierFamily: 1}, setting: 9},
			captures: []string{contextFamily, barrierFamily}, outcome: reconcile.CapturesOwed, why: []string{contextFamily}, unnamed: barrierFamily},
		{name: "a setting below one family's level", levels: &levelsRead{denying: both, setting: 1}, users: publisherOf(barrierFamily),
			captures: []string{contextFamily, barrierFamily}, outcome: reconcile.CapturesOwed, why: []string{"names login level 1", "login level 2", contextFamily}, unnamed: barrierFamily},
		{name: "no reading before the cut", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{unread}}, users: publisherOf(barrierFamily),
			captures: []string{contextFamily, barrierFamily}, outcome: reconcile.CapturesAwaited, why: []string{"a client of an older login service is open"}, asked: []int{2}},
		{name: "no reading after the cut", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{unread}}, cut: true,
			captures: []string{barrierFamily}, outcome: reconcile.CapturesOwed, why: []string{"a client of an older login service is open"}, asked: []int{1}},
		{name: "a reading of no server", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt()}},
			captures: []string{barrierFamily}, outcome: reconcile.CapturesAwaited, why: []string{"no server"}, asked: []int{1}},
		{name: "one server below the level", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt(2, 1, 2)}},
			captures: []string{contextFamily, barrierFamily}, outcome: reconcile.CapturesAwaited, why: []string{"hub-1 enforces login level 1"}, unnamed: "hub-0", asked: []int{2}},
		{name: "one server below the level after the cut", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt(2, 1, 2)}}, cut: true,
			captures: []string{contextFamily}, outcome: reconcile.CapturesAwaited, why: []string{"hub-1 enforces login level 1"}, asked: []int{2}},
		{name: "each server at the level or above", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt(2, 3, 2)}},
			captures: []string{contextFamily, barrierFamily}, asked: []int{2}},
		{name: "a fault at the level", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt(2, 2, 2)}}, users: publisherOf(barrierFamily),
			captures: []string{contextFamily, barrierFamily}, outcome: reconcile.CapturesRefused, why: []string{"the static user edge-b", barrierFamily}, unnamed: contextFamily, asked: []int{2}},
		{name: "a fault with a server below the level", levels: &levelsRead{denying: both, setting: 2, readings: []levelReading{hubAt(2, 2, 1)}}, users: publisherOf(barrierFamily),
			captures: []string{barrierFamily, contextFamily}, outcome: reconcile.CapturesAwaited, why: []string{"hub-2 enforces login level 1"}, asked: []int{2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var levels loginLevels
			if c.levels != nil {
				levels = c.levels.told()
			}
			users := c.users
			if users == nil {
				users = harmlessUsers()
			}
			verdict := judgeOf(t, levels, c.cut, users).judge(t.Context(), c.captures)
			if verdict.Outcome != c.outcome || (verdict.Why == "") != (c.outcome == reconcile.CapturesAllowed) {
				t.Fatalf("the judgement is %+v, want the outcome %d", verdict, c.outcome)
			}
			for _, part := range c.why {
				if !strings.Contains(verdict.Why, part) {
					t.Errorf("the reason %q does not name %q", verdict.Why, part)
				}
			}
			if c.unnamed != "" && strings.Contains(verdict.Why, c.unnamed) {
				t.Errorf("the reason %q names %q, which waits for nothing", verdict.Why, c.unnamed)
			}
			if c.levels != nil && !slices.Equal(c.levels.asked, c.asked) {
				t.Errorf("the servers were read for the levels %v, want %v", c.levels.asked, c.asked)
			}
		})
	}
}

type countedConfigMap struct {
	configMaps
	onRead func()
}

func (c countedConfigMap) read(ctx context.Context) (recordObject, error) {
	c.onRead()
	return c.configMaps.read(ctx)
}

// Each judgement reads the servers anew, after the deny read, whose static users one run reads once.
// The breaks it catches are a level kept from an earlier row, and one read before a slow deny read
// that a server's return at a lower level then overtakes.
func TestEachJudgementReadsTheServersAfterTheDenyRead(t *testing.T) {
	t.Parallel()
	current, usersRead, serversRead := 0, 0, 0
	levels := loginLevels{denying: func(staticcensus.Family) int { return 1 }, setting: 1,
		servers: func(context.Context, int) (map[string]int, error) {
			serversRead++
			return map[string]int{"hub-0": current}, nil
		}}
	users := harmlessUsers()
	judge := judgeOf(t, levels, false, users)
	judge.deny.configMap = func(name configMapName) configMaps {
		return countedConfigMap{users.open(name), func() {
			usersRead++
			current = 0
		}}
	}
	for i, row := range []struct {
		level int
		want  reconcile.Outcome
	}{{1, reconcile.CapturesAwaited}, {1, reconcile.CapturesAllowed}, {0, reconcile.CapturesAwaited}} {
		current = row.level
		if verdict := judge.judge(t.Context(), []string{barrierFamily}); verdict.Outcome != row.want {
			t.Fatalf("judgement %d is %+v, want the outcome %d", i+1, verdict, row.want)
		}
	}
	if serversRead != 3 || usersRead != 1 {
		t.Fatalf("three judgements read the servers %d times and the static users %d times, want 3 and 1", serversRead, usersRead)
	}
}

// A family that several rows of the family table cover needs the highest of their levels, and none
// of them denies it while one of the rows has no level. The break it catches is one row's level
// taken for them all.
func TestAFamilyNeedsTheLevelOfEachRowThatCoversIt(t *testing.T) {
	t.Parallel()
	table := familyTable{families: []staticcensus.Family{{Capture: "notifications.envoy.hold.>"}, {Capture: barrierFamily}, {Capture: contextFamily}}}
	for _, c := range []struct {
		name    string
		denying map[string]int
		want    int
	}{
		{"both rows with a level", map[string]int{"notifications.envoy.hold.>": 3, barrierFamily: 1, contextFamily: 7}, 3},
		{"one row with none", map[string]int{barrierFamily: 1, contextFamily: 7}, 0},
	} {
		levels := loginLevels{denying: func(row staticcensus.Family) int { return c.denying[row.Capture] }}
		if got := levels.needed(table, barrierFamily); got != c.want {
			t.Errorf("%s: the family needs the level %d, want %d", c.name, got, c.want)
		}
	}
}
