//go:build testhooks

package apitest

func ciNumberOf(value any) int64 {
	switch number := value.(type) {
	case float64:
		return int64(number)
	case int:
		return int64(number)
	case int64:
		return number
	}
	return 0
}

func ciRunAppOf(run map[string]any) int64 {
	app, _ := run["app"].(map[string]any)
	return ciNumberOf(app["id"])
}

func ciRunSuiteOf(run map[string]any) int64 {
	suite, _ := run["check_suite"].(map[string]any)
	return ciNumberOf(suite["id"])
}
