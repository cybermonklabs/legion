package race2153_test

import (
	"os"
	"testing"
)

func TestHoldReleaseAndAbortWithAnAbsentBucket(t *testing.T) {
	mode := os.Getenv("RACE2153_FIXTURE")
	if mode == "no_child" {
		return
	}
	t.Run("envoy_roles", func(t *testing.T) {
		if mode == "parent_only" {
			return
		}
		leaf := "release"
		if mode == "sibling" {
			leaf = "abort"
		}
		t.Run(leaf, func(t *testing.T) {
			switch mode {
			case "failed":
				t.Fatal("selected leaf failed")
			case "skipped":
				t.Skip("selected leaf skipped")
			case "other_skipped":
				t.Run("skipped", func(t *testing.T) { t.Skip("descendant skipped") })
			}
		})
	})
}

func TestA(t *testing.T) {
	switch os.Getenv("RACE2153_FIXTURE") {
	case "failed_top":
		t.Fatal("top-level test failed")
	case "skipped_top":
		t.Skip("top-level test skipped")
	}
}

func TestB(t *testing.T) {}
func TestC(t *testing.T) {}
func TestD(t *testing.T) {}
