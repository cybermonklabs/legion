//go:build testhooks

package apitest

const (
	PreparedPullRoute    = "/workflow/prepared-pull-check"
	PreparedFixtureRepo  = "acme/widgets"
	PreparedFixtureI     = "1111111111111111111111111111111111111111"
	PreparedFixtureR     = "2222222222222222222222222222222222222222"
	PreparedFixtureWorkR = "3333333333333333333333333333333333333333"
)

func PreparedPullBody(issue string) map[string]any {
	return map[string]any{
		"repository": PreparedFixtureRepo, "branch": "legion/" + issue + ".d", "task": "d", "generation": 1, "attempt": 1,
		"inputs": map[string]string{"r": PreparedFixtureR, "work:r": PreparedFixtureWorkR, "i": PreparedFixtureI},
	}
}
