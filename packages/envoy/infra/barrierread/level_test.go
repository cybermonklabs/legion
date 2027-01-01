package barrierread

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/census"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

func TestLoginLevelEachDeclaredServerMustAnswerAtTheNeededLevel(t *testing.T) {
	t.Parallel()
	for name, read := range both {
		for _, phase := range []string{"outside", "prepare", "held"} {
			for _, row := range []struct {
				name string
				edit func(*census.Reading)
				want Rule
			}{
				{"each server at the level", func(*census.Reading) {}, ""},
				{"each server above the level", func(r *census.Reading) {
					for i := range r.Servers {
						r.Servers[i].Login.Level = hubLevel + 1
					}
				}, ""},
				{"one server below the level", func(r *census.Reading) { r.Servers[1].Login.Level = hubLevel - 1 }, RuleServerBelowLevel},
				{"one server reports no level", func(r *census.Reading) { r.Servers[1].Login = nil }, RuleNoLoginLevels},
				{"one declared server gives no answer", func(r *census.Reading) { r.Servers[1].VarzAfter = nil }, RuleServerSilent},
				{"one declared server is absent", func(r *census.Reading) { r.Servers = append(r.Servers[:1], r.Servers[2:]...) }, RuleServerSilent},
				{"one server that the StatefulSet does not declare", func(r *census.Reading) {
					undeclared := r.Servers[1]
					undeclared.Name = "example-nats-3"
					r.Servers = append(r.Servers, undeclared)
				}, RuleServerUndeclared},
				{"no server", func(r *census.Reading) { r.Servers = nil }, RuleNoServer},
				{"no reading", func(r *census.Reading) { *r = census.Reading{} }, RuleNoServer},
				{"a hub of that name in another namespace", func(r *census.Reading) { r.Hub.Namespace = "other" }, RuleOtherHub},
				{"another hub in that namespace", func(r *census.Reading) { r.Hub.StatefulSet = "other" }, RuleOtherHub},
				{"a reading that names no hub", func(r *census.Reading) { r.Hub = census.Hub{} }, RuleOtherHub},
				{"the StatefulSet changed after the census", func(r *census.Reading) { r.Hub.Generation-- }, RuleHubChanged},
				{"the StatefulSet made anew after the census", func(r *census.Reading) { r.Hub.UID = "former" }, RuleHubChanged},
			} {
				t.Run(name+"/"+phase+"/"+row.name, func(t *testing.T) {
					t.Parallel()
					s := releaseStack(t)
					if phase != "outside" {
						s.census.Hold = &census.HoldReading{ID: "example-hold", Phase: phase}
					}
					row.edit(&s.census)
					result, err := read(s)
					if row.want == "" {
						requirePassed(t, result, err)
						return
					}
					require.Error(t, err)
					var refusal *Refusal
					require.ErrorAs(t, err, &refusal)
					require.Equal(t, row.want, refusal.Rule)
					switch row.want {
					case RuleNoServer, RuleOtherHub, RuleHubChanged:
						require.Empty(t, refusal.Servers)
					case RuleServerUndeclared:
						require.Equal(t, []string{"example-nats-3"}, refusal.Servers)
					default:
						require.Equal(t, []string{"example-nats-1"}, refusal.Servers)
					}
					require.Zero(t, result)
				})
			}
		}
	}
}

func TestLoginLevelTheReadNeedsItsOwnDeniesAndEachNamedRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		denies, rules []string
		level         int
		want          Rule
	}{
		{"a caller that names nothing refuses a hub one level lower", nil, nil, hubLevel - 1, RuleServerBelowLevel},
		{"an unknown deny", []string{"notifications.example.unrecorded"}, nil, hubLevel, RuleNoLevelRecord},
		{"an unknown rule", nil, []string{"unknown rule"}, hubLevel, RuleNoLevelRecord},
		{"a fixture rule that begins one level higher", nil, []string{"example rule"}, hubLevel, RuleServerBelowLevel},
		{"the fixture rule on a hub at that level", nil, []string{"example rule"}, hubLevel + 1, ""},
		{"a further deny that begins one level higher", []string{"example.deny"}, nil, hubLevel, RuleServerBelowLevel},
		{"a level-1 deny after one that begins higher", []string{"example.deny", "notifications.envoy.list.>"}, nil, hubLevel, RuleServerBelowLevel},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			s.in.Denies, s.in.Rules = row.denies, row.rules
			for i := range s.census.Servers {
				s.census.Servers[i].Login.Level = row.level
			}
			if row.level > hubLevel {
				s.setAuthConf(raised(releaseRender(t), row.level))
				require.NoError(t, os.WriteFile(s.in.ExpectedRender, []byte(raised(stepRender(t), row.level)), 0600))
			}
			j := currentJudge()
			first := j.firstDeny
			j.firstDeny = func(name string) (int, bool) {
				if name == "example.deny" {
					return hubLevel + 1, true
				}
				return first(name)
			}
			j.firstRule = func(name string) (int, bool) { return hubLevel + 1, name == "example rule" }
			for _, step := range []bool{false, true} {
				var result Result
				var err error
				if step {
					result, err = j.stepRead(t.Context(), s.source, s.rel, s.census, s.in)
				} else {
					result, err = j.read(t.Context(), s.source, s.census, s.in)
				}
				if row.want == "" {
					requirePassed(t, result, err)
					continue
				}
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, row.want, refused.Rule)
			}
		})
	}
}

func TestLoginLevelTheHubsFileMustSetTheNeededLevel(t *testing.T) {
	t.Parallel()
	at := func(level *int) string {
		a := hubAuthorization(t)
		a.LoginLevel = level
		return render(t, a)
	}
	for _, phase := range []string{"outside", "prepare", "held"} {
		for _, row := range []struct {
			name, authConf string
			want           Rule
		}{
			{"no level", at(nil), RuleAuthConfBelowLevel},
			{"a level below", at(new(hubLevel - 1)), RuleAuthConfBelowLevel},
			{"the level", at(new(hubLevel)), ""},
			{"a level above", raised(at(new(hubLevel)), hubLevel+1), ""},
			{"a level whose marks disagree", strings.Replace(at(new(hubLevel)), levelMark(hubLevel), levelMark(hubLevel+1), 1), RuleAuthConfInvalid},
		} {
			t.Run(phase+"/"+row.name, func(t *testing.T) {
				s := releaseStack(t)
				s.setAuthConf(row.authConf)
				if phase != "outside" {
					s.census.Hold = &census.HoldReading{ID: "example-hold", Phase: phase}
				}
				result, err := s.read()
				if row.want == "" {
					requirePassed(t, result, err)
					return
				}
				requireRefused(t, result, err, Refusal{Rule: row.want, Object: hubConfigMap})
			})
		}
	}
}

func TestLoginLevelTheRoleLeaseKeysRaiseTheNeededLevel(t *testing.T) {
	t.Parallel()
	for _, keys := range []bool{false, true} {
		t.Run(fmt.Sprintf("role-lease-keys=%t", keys), func(t *testing.T) {
			s := releaseStack(t)
			s.in.RoleLeaseKeys = keys
			j := currentJudge()
			first := j.firstCover
			j.firstCover = func(name string) (int, bool) {
				if name == "$KV.envoy_role_leases.hold.barrier" {
					return hubLevel + 1, true
				}
				return first(name)
			}
			result, err := j.read(t.Context(), s.source, s.census, s.in)
			if !keys {
				requirePassed(t, result, err)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, RuleServerBelowLevel, refused.Rule)
		})
	}
}

func patchedRule() natsversion.HubRule {
	build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	return natsversion.HubRule{Patched: []natsversion.HubBuild{build}, Marks: []natsversion.HubBuildMark{{Build: build, Members: []string{"fix-closed-client-teardown"}}}}
}

func TestLoginLevelOldClientsJudgesTotalsAndNoConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind   string
		level        *int
		open         int
		ended        time.Duration
		patched, old bool
	}{
		{"an open old client that signed in after the server's start", "session", nil, 1, 0, false, true},
		{"an open lower-level client", "daemon", new(hubLevel - 1), 1, 0, false, true},
		{"an ended lower-level client", "daemon", new(hubLevel - 1), 0, 30 * time.Second, false, true},
		{"a tagged client that ended five minutes before", "session", new(hubLevel - 1), 0, 5 * time.Minute, false, true},
		{"an old client that ended thirty seconds before on a patched build", "session", nil, 0, 30 * time.Second, true, true},
		{"an old client that ended two minutes before on a stock build", "session", nil, 0, 2 * time.Minute, false, true},
		{"an old client that ended twenty-nine minutes before", "session", nil, 0, 29 * time.Minute, false, true},
		{"an old client that ended two minutes before on a patched build", "session", nil, 0, 2 * time.Minute, true, false},
		{"an old client that ended thirty-one minutes before", "session", nil, 0, 31 * time.Minute, false, false},
		{"a client tagged at the level, open", "session", new(hubLevel), 1, 0, false, false},
		{"a client tagged at the level, ended", "session", new(hubLevel), 0, 10 * time.Second, false, false},
		{"an untagged ClickHouse reader, open", "clickhouse", nil, 1, 0, false, false},
		{"an untagged ClickHouse reader, ended", "clickhouse", nil, 0, 10 * time.Second, false, false},
		{"a lower-level catchup-store client, open", "catchup-store", new(hubLevel - 1), 1, 0, false, true},
		{"a lower-level catchup-store client, ended", "catchup-store", new(hubLevel - 1), 0, 10 * time.Second, false, true},
		{"an untagged catchup-store client, open", "catchup-store", nil, 1, 0, false, true},
		{"an untagged catchup-store client, ended", "catchup-store", nil, 0, 10 * time.Second, false, true},
		{"a catchup-store client tagged at the level, open", "catchup-store", new(hubLevel), 1, 0, false, false},
		{"a catchup-store client tagged at the level, ended", "catchup-store", new(hubLevel), 0, 10 * time.Second, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading := levelReading()
			total := census.LoginClients{Kind: row.kind, Level: row.level, Open: row.open}
			if row.ended != 0 {
				total.LastEnded = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC).Add(-row.ended).Format(time.RFC3339Nano)
			}
			reading.Servers[0].Login.Clients = []census.LoginClients{total}
			j := currentJudge()
			if row.patched {
				j.rule = patchedRule()
			}
			old := j.oldClients(reading, hubLevel)
			if !row.old {
				require.Empty(t, old)
				return
			}
			require.Equal(t, []OldClient{{Server: "example-nats-0", Kind: row.kind, Level: row.level, Open: row.open, EndedAt: total.LastEnded}}, old)
			err := oldClientsLeft(old, hubLevel)
			for _, part := range []string{"example-nats-0", row.kind, fmt.Sprint(row.open)} {
				require.ErrorContains(t, err, part)
			}
			for _, phase := range []string{"prepare", "held"} {
				t.Run(phase, func(t *testing.T) {
					s := releaseStack(t)
					s.census = reading
					s.census.Hold = &census.HoldReading{ID: "example-hold", Phase: phase}
					result, err := j.read(t.Context(), s.source, s.census, s.in)
					if phase == "held" {
						requirePassed(t, result, err)
					} else {
						var refusal *Refusal
						require.ErrorAs(t, err, &refusal)
						require.Equal(t, RuleOldClient, refusal.Rule)
						require.Equal(t, old, refusal.Clients)
						require.Zero(t, result)
					}
				})
			}
		})
	}
}

func TestLoginLevelOnlyHeldLiftsTheRuleOnOldClients(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"outside", "prepare", "held"} {
		t.Run(phase, func(t *testing.T) {
			s := releaseStack(t)
			s.census.Servers[0].Login.Clients = []census.LoginClients{{Kind: "session", Open: 1}}
			if phase != "outside" {
				s.census.Hold = &census.HoldReading{ID: "example-hold", Phase: phase}
			}
			result, err := s.read()
			if phase == "held" {
				requirePassed(t, result, err)
				return
			}
			requireRefused(t, result, err, Refusal{Rule: RuleOldClient, Clients: []OldClient{{Server: "example-nats-0", Kind: "session", Open: 1}}})
		})
	}
}

func TestLoginLevelTheReadUsesTheStatefulSetsFirstOrdinal(t *testing.T) {
	t.Parallel()
	s := releaseStack(t)
	set(s.object("statefulset", hubStatefulSet), map[string]any{"start": 1.0}, "spec", "ordinals")
	set(s.object("statefulset", hubStatefulSet), 2.0, "spec", "replicas")
	s.remove("pod", "example-nats-0")
	s.census.Servers = s.census.Servers[1:]
	result, err := s.read()
	requirePassed(t, result, err)
}
