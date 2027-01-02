//go:build testhooks

package issuestatetest

func ListedForTest(enabled bool, projects ...string) []string {
	if !enabled {
		return nil
	}
	return projects
}
