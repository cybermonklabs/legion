//go:build !testhooks

package main

func skipHoldSweepDivisorLookup(string, settingValues) bool { return false }
