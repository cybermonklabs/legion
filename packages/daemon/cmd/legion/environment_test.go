package main

// startupRestored are the variables TestControllerStartOmitsTheOptionalPointersTheFileDoesNotSet
// takes out of this binary's own environment for its own run. Each is a pointer a pane's run of
// `legion controller start` reads, so a test that left one of them gone would hand every test
// after it an environment the process never had. That test names this list rather than spelling
// the variables again, both where it clears them and where it reads the child's environment
// back, so a name added here is cleared and asserted at the call site.
var startupRestored = []string{"DISPATCH_URL", "DISPATCH_TOKEN_FILE", "ENVOY_TOKEN_FILE", "NATS_NKEY_SEED_FILE"}
