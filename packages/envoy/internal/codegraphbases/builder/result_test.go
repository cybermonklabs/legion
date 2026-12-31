package builder

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestEachRepositoryModeWritesTheRunSchema(t *testing.T) {
	t.Parallel()
	schema := receiptSchema(t, "run-result.schema.json")
	for _, kind := range []jobspec.Kind{jobspec.Full, jobspec.Update, jobspec.InitializeIndex, jobspec.Withdraw, jobspec.BucketGC, jobspec.Retire, jobspec.FetchProbe} {
		t.Run(string(kind), func(t *testing.T) {
			j := testBuildJob(kind)
			j.result.Job = "builder-job-from-worker"
			j.result.Attempt = 2
			j.result.Cluster = "worker-east"
			j.result.KubernetesServiceAccount = "test-namespace/test-worker"
			j.result.GoogleAccount = "worker@examples.iam.gserviceaccount.com"
			ops := jobOperations{
				writeSources: func(context.Context, string) error { return nil },
				fetchProbe:   func(context.Context) (int64, error) { return 0, nil },
				build:        func(context.Context, *buildJob) (preparedBuild, error) { return preparedBuild{}, nil },
				publish: func(context.Context, string, preparedBuild) (codegraphbases.BucketResult, int64, error) {
					return codegraphbases.BucketResult{Result: "ok", Entry: fixtureGeneration}, 42, nil
				},
				maintain: func(context.Context, string) error { return nil },
			}
			if err := j.run(t.Context(), ops); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"cluster", "repositoryId", "podUID", "generation"} {
				obj := resultJSON(t, *j.result)
				delete(obj, field)
				if err := schema.Validate(obj); err == nil {
					t.Fatalf("validator accepted a result missing %s", field)
				}
			}
			if err := schema.Validate(resultJSON(t, *j.result)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func receiptSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	file, err := filepath.Abs(filepath.Join("..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(file)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func resultJSON(t *testing.T, result codegraphbases.RunResult) map[string]any {
	t.Helper()
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	return value
}
