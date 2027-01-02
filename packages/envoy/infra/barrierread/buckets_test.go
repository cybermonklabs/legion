package barrierread

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func bucketsLevel(t *testing.T) int {
	t.Helper()
	level, ok := natslevel.FirstRule(natslevel.RuleBucketsReleasedOnly)
	require.True(t, ok, "no record holds %s", natslevel.RuleBucketsReleasedOnly)
	return level
}

func bucketsStack(t *testing.T, level int, phase string) *stack {
	t.Helper()
	s := releaseStack(t)
	s.in.Rules = []string{natslevel.RuleBucketsReleasedOnly}
	s.setAuthConf(raised(releaseRender(t), level))
	for i := range s.census.Servers {
		s.census.Servers[i].Login.Level = level
	}
	if phase != "outside" {
		s.census.Hold = &census.HoldReading{ID: "example-hold", Phase: phase}
	}
	return s
}

var hubServers = []string{"example-nats-0", "example-nats-1", "example-nats-2"}

func TestTheBucketsRuleNeedsTheLevelOfItsRecord(t *testing.T) {
	t.Parallel()
	level := bucketsLevel(t)
	for _, row := range []struct {
		level  int
		passes bool
	}{{level - 1, false}, {level, true}} {
		t.Run(fmt.Sprintf("level-%d", row.level), func(t *testing.T) {
			result, err := bucketsStack(t, row.level, "held").read()
			if row.passes {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleServerBelowLevel, Servers: hubServers})
		})
	}
}

func TestTheBucketsRuleNeedsTheCallersHold(t *testing.T) {
	t.Parallel()
	level := bucketsLevel(t)
	for _, phase := range []string{"outside", "prepare", "held"} {
		t.Run(phase, func(t *testing.T) {
			result, err := bucketsStack(t, level, phase).read()
			if phase != "outside" {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleBucketsOutsideHold, Object: natslevel.RuleBucketsReleasedOnly})
		})
	}
	t.Run("outside-without-the-rule", func(t *testing.T) {
		s := bucketsStack(t, level, "outside")
		s.in.Rules = nil
		result, err := s.read()
		requirePassed(t, result, err)
	})
}

func TestTheBucketsRuleCountsEachBucketsClientThatCanStillPublish(t *testing.T) {
	t.Parallel()
	level := bucketsLevel(t)
	for _, row := range []struct {
		name, kind    string
		level         *int
		open          int
		ended         time.Duration
		patched, left bool
	}{
		{"an open client tagged at the rule's level", natsgrant.KindBuckets, new(level), 1, 0, false, true},
		{"an open client tagged below it", natsgrant.KindBuckets, new(level - 1), 1, 0, false, true},
		{"an open client without a level tag", natsgrant.KindBuckets, nil, 2, 0, false, true},
		{"a client at the level that ended thirty seconds before on a patched build", natsgrant.KindBuckets, new(level), 0, 30 * time.Second, true, true},
		{"a client at the level that ended two minutes before on a patched build", natsgrant.KindBuckets, new(level), 0, 2 * time.Minute, true, false},
		{"a client at the level that ended twenty-nine minutes before on a stock build", natsgrant.KindBuckets, new(level), 0, 29 * time.Minute, false, true},
		{"a client at the level that ended thirty-one minutes before on a stock build", natsgrant.KindBuckets, new(level), 0, 31 * time.Minute, false, false},
		{"an open session client tagged at the level", "session", new(level), 1, 0, false, false},
		{"an open ClickHouse reader", natsgrant.KindClickHouse, nil, 1, 0, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			total := census.LoginClients{Kind: row.kind, Level: row.level, Open: row.open}
			if row.ended != 0 {
				total.LastEnded = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC).Add(-row.ended).Format(time.RFC3339Nano)
			}
			for _, phase := range []string{"prepare", "held"} {
				t.Run(phase, func(t *testing.T) {
					s := bucketsStack(t, level, phase)
					s.census.Servers[0].Login.Clients = []census.LoginClients{total}
					j := currentJudge()
					if row.patched {
						j.rule = patchedRule()
					}
					result, err := j.read(t.Context(), s.source, s.census, s.in)
					if !row.left {
						requirePassed(t, result, err)
						return
					}
					want := Refusal{Rule: RuleBucketsClientLeft, Clients: []OldClient{{Server: "example-nats-0", Kind: row.kind, Level: row.level, Open: row.open, EndedAt: total.LastEnded}}}
					if phase == "prepare" && (row.level == nil || *row.level < level) {
						want.Rule = RuleOldClient
					}
					requireRefused(t, result, err, want)
					require.ErrorContains(t, err, fmt.Sprintf("example-nats-0 has %d open", row.open))
				})
			}
		})
	}
	t.Run("a-server-without-a-login-reading", func(t *testing.T) {
		reading := levelReading()
		reading.Servers[1].Login = nil
		left := currentJudge().bucketsClients(reading)
		require.Equal(t, []OldClient{{Server: "example-nats-1"}}, left)
		require.ErrorContains(t, bucketsClientsLeft(left), "example-nats-1 gave the census no login level")
	})
}

func TestOnlyTheBucketsRuleKeepsBucketsClientsOutOfAHeldHold(t *testing.T) {
	t.Parallel()
	level := bucketsLevel(t)
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("rule-named=%t", named), func(t *testing.T) {
			s := bucketsStack(t, level, "held")
			if !named {
				s.in.Rules = nil
			}
			s.census.Servers[2].Login.Clients = []census.LoginClients{{Kind: natsgrant.KindBuckets, Open: 1}}
			result, err := s.read()
			if !named {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleBucketsClientLeft, Clients: []OldClient{{Server: "example-nats-2", Kind: natsgrant.KindBuckets, Open: 1}}})
		})
	}
}

func TestTheHeldRendersRollEndsTheBucketsClients(t *testing.T) {
	t.Parallel()
	level := bucketsLevel(t)
	before := bucketsStack(t, level, "held")
	var left []OldClient
	for i := range before.census.Servers {
		before.census.Servers[i].Login.Clients = []census.LoginClients{{Kind: natsgrant.KindBuckets, Level: new(level), Open: 1}}
		left = append(left, OldClient{Server: hubServers[i], Kind: natsgrant.KindBuckets, Level: new(level), Open: 1})
	}
	result, err := before.read()
	requireRefused(t, result, err, Refusal{Rule: RuleBucketsClientLeft, Clients: left})

	after := bucketsStack(t, level, "held")
	for i := range after.census.Servers {
		server := &after.census.Servers[i]
		restarted := *server.VarzAfter
		restarted.Start, restarted.ConfigLoadTime = "2026-12-23T11:50:00Z", "2026-12-23T11:50:00Z"
		server.VarzBefore, server.VarzAfter = &restarted, &restarted
		server.ClosedWindow = census.ClosedWindow{Complete: true, Since: restarted.Start}
		server.Login.Clients = []census.LoginClients{{Kind: "session", Level: new(level), Open: 3}}
	}
	result, err = after.read()
	requirePassed(t, result, err)
}
