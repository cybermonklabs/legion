package config

import (
	"strings"
	"testing"
)

func TestLoadCodegraphBasesBuckets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, yaml, want, refusal string
	}{
		{name: "configured", yaml: "codegraph:\n  bases_buckets: us-west1=west-example,us-central1=central-example\n", want: "us-west1=west-example,us-central1=central-example"},
		{name: "absent"},
		{name: "empty", yaml: "codegraph: {bases_buckets: ''}\n"},
		{name: "misspelled key", yaml: "codegraph: {bases_bucket: west-example}\n", refusal: "bases_buckets"},
		{name: "wrong value type", yaml: "codegraph: {bases_buckets: [west-example]}\n", refusal: "codegraph.bases_buckets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.yaml), noEnv)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("load error = %v, want it to name %q", err, tc.refusal)
				}
			} else if err != nil || cfg.CodegraphBasesBuckets != tc.want {
				t.Fatalf("loaded bucket pair = %q, error = %v, want %q", cfg.CodegraphBasesBuckets, err, tc.want)
			}
		})
	}
}
