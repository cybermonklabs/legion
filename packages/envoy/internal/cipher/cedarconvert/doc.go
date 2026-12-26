// Package cedarconvert turns the legacy GitHub App configuration into a policy change.
// It does not publish a revision or read the secret store, so a caller can compare both
// sets of decisions before activating the change.
package cedarconvert
