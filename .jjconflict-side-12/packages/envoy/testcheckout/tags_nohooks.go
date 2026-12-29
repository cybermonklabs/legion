//go:build !testhooks

package testcheckout

// Tags is the -tags value of a go command that builds this module's packages as the running test
// binary was built: empty, since this binary was built without testhooks, so a nested build of a
// test binary compiles the same files as its parent. Its twin in tags_testhooks.go is testhooks.
const Tags = ""
