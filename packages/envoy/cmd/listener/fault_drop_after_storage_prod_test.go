//go:build !envoyharnessdrop

package main

import "testing"

func setStoredDiscardEvery(*testing.T, uint64) {}
