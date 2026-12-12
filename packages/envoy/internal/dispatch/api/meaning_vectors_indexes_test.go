package api

import (
	"context"
	"errors"
	"testing"
)

type meaningVectorIndexPassControl struct {
	ensureErr error
	calls     []string
}

func (c *meaningVectorIndexPassControl) EnsureMeaningVectorPartitions(context.Context) error {
	c.calls = append(c.calls, "ensure")
	return c.ensureErr
}
func (c *meaningVectorIndexPassControl) BuildMeaningVectorIndexes(context.Context) ([]string, error) {
	c.calls = append(c.calls, "build")
	return []string{"existing_project_index"}, nil
}

func TestMeaningVectorIndexPassBuildsAfterPartitionListFailure(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "maintenance succeeds", true: "maintenance fails"}[fail], func(t *testing.T) {
			t.Parallel()
			control := &meaningVectorIndexPassControl{}
			if fail {
				control.ensureErr = errors.New("partition list failure")
			}
			runMeaningVectorIndexPass(context.Background(), control)
			if len(control.calls) != 2 || control.calls[0] != "ensure" || control.calls[1] != "build" {
				t.Fatalf("maintenance fails=%t: calls=%v; want ensure then build", fail, control.calls)
			}
		})
	}
}
