//go:build testhooks

package github

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const GitHubRequestsMetricForTest = gitHubRequestsMetric
