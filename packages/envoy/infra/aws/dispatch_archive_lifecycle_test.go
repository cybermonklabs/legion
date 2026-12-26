//go:build natslive

package aws_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type archiveLifecycleObject struct {
	Kind, Schema, Name, Origin string
}

type archiveLifecyclePartitionIndex struct {
	Child, ParentIndex string
}

type archiveLifecyclePlan struct {
	Objects                         []archiveLifecycleObject
	AbsentIndexes                   []string
	PartitionIndexes                []archiveLifecyclePartitionIndex
	TextVersion                     int
	TextPartition, MeaningPartition string
	Deferred, BM25                  []string
	FillReady                       bool
}

type archiveLifecycleMigration struct {
	Version                         int
	Name, Checksum, AppliedChecksum string
}

func archiveDriver(t *testing.T, d *dataRig, source archiveSource, database, operation string, plan archiveLifecyclePlan) (string, error) {
	t.Helper()
	request, err := json.Marshal(struct {
		DatabaseURL string
		Plan        archiveLifecyclePlan
	}{archiveDatabaseURL(t, d, database), plan})
	require.NoError(t, err)
	command := exec.CommandContext(t.Context(), filepath.Join(source.driver, "driver"), operation)
	command.Stdin = bytes.NewReader(request)
	var out, stderr bytes.Buffer
	command.Stdout, command.Stderr = &out, &stderr
	err = command.Run()
	if err != nil {
		return out.String(), fmt.Errorf("%s %s lifecycle %s: %w\n%s", source.role, source.revision, operation, err, stderr.String())
	}
	if stderr.Len() > 0 {
		t.Logf("revision_native_lifecycle role=%s operation=%s\n%s", source.role, operation, stderr.String())
	}
	return out.String(), nil
}

func archivePlanLifecycle(t *testing.T, d *dataRig, source archiveSource, database string) archiveLifecyclePlan {
	t.Helper()
	out, err := archiveDriver(t, d, source, database, "plan", archiveLifecyclePlan{})
	require.NoError(t, err)
	var plan archiveLifecyclePlan
	require.NoError(t, json.Unmarshal([]byte(out), &plan))
	require.NotEmpty(t, plan.Objects)
	require.NotEmpty(t, plan.Deferred)
	require.NotEmpty(t, plan.BM25)
	require.NotEmpty(t, plan.PartitionIndexes)
	require.Positive(t, plan.TextVersion)
	require.NotEmpty(t, plan.TextPartition)
	require.NotEmpty(t, plan.MeaningPartition)
	require.True(t, plan.FillReady)
	t.Logf("required_lifecycle_before_build role=%s revision=%s plan=%s plan_sha256=%s", source.role, source.revision, strings.TrimSpace(out), archiveDigest([]byte(out)))
	return plan
}

func archiveRequiredObjects(catalog []archiveCatalogObject, plan archiveLifecyclePlan) []archiveCatalogObject {
	required := append([]archiveCatalogObject(nil), catalog...)
	for _, object := range plan.Objects {
		found := false
		for _, existing := range required {
			if existing.Kind == object.Kind && existing.Schema == object.Schema && existing.Name == object.Name {
				found = true
				break
			}
		}
		if !found {
			required = append(required, archiveCatalogObject{Kind: object.Kind, Schema: object.Schema, Name: object.Name})
		}
	}
	return required
}
