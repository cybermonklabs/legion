package census

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStartAsksForThePatchedBuildInAHoldAlone(t *testing.T) {
	for _, build := range []struct{ name, from, to, version, commit string }{
		{"stock build", `"gitCommit":"abc1234"`, `"gitCommit":""`, "2.15.4", ""},
		{"higher upstream", `"version":"2.15.4"`, `"version":"2.99.0"`, "2.99.0", "abc1234"},
		{"wrong commit", `"gitCommit":"abc1234"`, `"gitCommit":"bad1234"`, "2.15.4", "bad1234"},
	} {
		for _, caller := range []string{"no hold id", "prepare", "held", "released", "a hold id with no row at the broker"} {
			t.Run(build.name+", "+caller, func(t *testing.T) {
				w := newStartWorld(t)
				switch caller {
				case "no hold id":
				case "a hold id with no row at the broker":
					w.req.HoldID = "own"
					w.fixture.SetHoldResponse(http.StatusNotFound, []byte(`{"error":"no_row","message":"absent","hold_read":false}`))
				default:
					holdOwnRowIn(t, w, caller)
				}
				w.fixture.SetLog(framed(replaced(t, fixtureBody(t), build.from, build.to)))
				result := w.run(t)
				w.requireNoJobLeft(t)
				if caller == "no hold id" {
					require.NotNil(t, result.Reading, "%+v", result.NoReading)
					after := result.Reading.Servers[0].VarzAfter
					require.Equal(t, []string{build.version, build.commit}, []string{after.Version, after.GitCommit})
					return
				}
				noReading(t, result, ReasonServerBuild)
				require.Equal(t, "server hub-2 build "+build.version+" at commit "+build.commit+" does not carry fix-closed-client-teardown", result.NoReading.Message)
				require.True(t, result.Health["hub-2"].OK)
			})
		}
	}
}

func TestCensusBuildRequiresTheExactTeardownMember(t *testing.T) {
	for _, variant := range []string{"listed and marked", "unlisted version at the listed commit", "minimum", "patched without mark", "different member", "wrong commit", "missing commit", "higher release"} {
		t.Run(variant, func(t *testing.T) {
			reading := fixtureReading(t)
			rule := fixtureRule()
			switch variant {
			case "unlisted version at the listed commit":
				reading.Servers[0].VarzAfter.Version = "9.99.0"
				reading.Servers[0].VarzBefore.Version = "9.99.0"
			case "minimum":
				rule.Marks = nil
				rule.Minimum = "2.15.0"
			case "patched without mark":
				rule.Marks = nil
			case "different member":
				rule.Marks[0].Members = []string{"other-fix"}
			case "wrong commit":
				reading.Servers[0].VarzAfter.GitCommit = "def5678"
				reading.Servers[0].VarzBefore.GitCommit = "def5678"
			case "missing commit":
				reading.Servers[0].VarzAfter.GitCommit = ""
				reading.Servers[0].VarzBefore.GitCommit = ""
			case "higher release":
				rule.Minimum = "2.15.0"
				reading.Servers[0].VarzAfter.Version = "2.99.0"
				reading.Servers[0].VarzBefore.Version = "2.99.0"
			}
			reason := evaluate(reading, nil, nil, &rule)
			if variant == "listed and marked" {
				require.Nil(t, reason)
				return
			}
			require.NotNil(t, reason)
			require.Equal(t, ReasonServerBuild, reason.Code)
		})
	}
}
