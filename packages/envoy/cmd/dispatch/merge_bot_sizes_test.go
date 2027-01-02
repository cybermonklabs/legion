package main

import (
	"strings"
	"testing"
)

func TestMergeBotGroupSizesSetting(t *testing.T) {
	t.Parallel()
	t.Run("normalized sizes reach boot", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets,acme/gadgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
			"DISPATCH_MERGE_BOT_MODES":         "acme/widgets=print,acme/gadgets=print",
			"DISPATCH_MERGE_BOT_GROUP_SIZES":   " Acme/Widgets = 4 , acme/gadgets=1 ",
		}))
		if err != nil || boot.MergeBotGroupSizes["acme/widgets"] != 4 || boot.MergeBotGroupSizes["acme/gadgets"] != 1 {
			t.Fatalf("boot sizes = %v, %v; want widgets=4, gadgets=1", boot.MergeBotGroupSizes, err)
		}
	})
	for _, row := range []struct {
		name, modes, sizes, refusal string
		wantSize                    int
	}{
		{name: "off permits blank"},
		{name: "print without N", modes: "acme/widgets=print", refusal: "acme/widgets is in print mode but has no group size N"},
		{name: "outside window", sizes: "acme/other=4", refusal: `entry "acme/other=4": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", sizes: "acme/widgets=4,ACME/Widgets=5", refusal: `entry "ACME/Widgets=5": acme/widgets is named twice`},
		{name: "zero", sizes: "acme/widgets=0", refusal: `entry "acme/widgets=0": N must be a whole number of at least 1`},
		{name: "a leading plus", sizes: "acme/widgets=+4", refusal: `entry "acme/widgets=+4": N must be a whole number of at least 1`},
		{name: "PostgreSQL integer maximum", modes: "acme/widgets=print", sizes: "acme/widgets=2147483647", wantSize: 2147483647},
		{name: "above PostgreSQL integer maximum", modes: "acme/widgets=print", sizes: "acme/widgets=2147483648", refusal: `entry "acme/widgets=2147483648": N must be at most 2147483647`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         row.modes,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   row.sizes,
			}))
			if row.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
				if row.wantSize != 0 && boot.MergeBotGroupSizes["acme/widgets"] != row.wantSize {
					t.Fatalf("boot size = %d, want %d", boot.MergeBotGroupSizes["acme/widgets"], row.wantSize)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_GROUP_SIZES: "+row.refusal) {
				t.Fatalf("boot error = %v; want group-size refusal %q", err, row.refusal)
			}
			t.Log(err)
		})
	}
}

func TestMergeBotStagingSizeWorkerBoundAtBoot(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "print", "stage", "land"} {
		for _, size := range []string{"43", "44", "2147483648"} {
			t.Run(mode+"/"+size, func(t *testing.T) {
				raw := "acme/widgets=" + size
				boot, err := resolveBootConfig(bootEnvironment(map[string]string{
					"DISPATCH_MERGE_WINDOW_REPOS":              "acme/widgets",
					"DISPATCH_MERGE_WINDOW_WORKER_URL":         "http://merge-window.example:8780",
					"DISPATCH_MERGE_BOT_MODES":                 "acme/widgets=" + mode,
					"DISPATCH_MERGE_BOT_GROUP_SIZES":           raw,
					"DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT": "f77818d5-a754-4034-bdcb-3fb928cf572a",
				}))
				active := mode == "stage" || mode == "land"
				if active && size != "43" {
					if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_GROUP_SIZES") ||
						strings.Contains(err.Error(), size) || strings.Contains(err.Error(), raw) {
						t.Fatalf("worker-size refusal did not name only its setting and bound: %v", err)
					}
					return
				}
				if !active && size == "2147483648" {
					if err == nil {
						t.Fatal("existing integer bound was lost")
					}
					return
				}
				if err != nil || boot.MergeBotGroupSizes["acme/widgets"] == 0 {
					t.Fatalf("admitted size failed: boot=%+v error=%v", boot.MergeBotGroupSizes, err)
				}
			})
		}
	}
}
