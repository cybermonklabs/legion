package main

func testHooksOn(env settingValues) bool {
	return env.get("DISPATCH_TEST_HOOKS") == "1"
}
