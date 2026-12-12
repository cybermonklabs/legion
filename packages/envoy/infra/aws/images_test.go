package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// imageByDigest is an image reference pinned by digest, as aws:Dispatch's own image must be.
const imageByDigest = `^[^\s@]+@sha256:[0-9a-f]{64}$`

// taskImages maps each container of each task definition in children to its image, keyed
// "<task>/<container>".
func taskImages(t *testing.T, children map[string]pulumitest.Registration) map[string]string {
	t.Helper()
	images := map[string]string{}
	for name, c := range children {
		if c.Type != taskDefinitionType {
			continue
		}
		for _, container := range containerDefinitions(t, children, name) {
			images[name+"/"+container["name"].(string)] = container["image"].(string)
		}
	}
	return images
}

// Every container of every task definition aws:Dispatch and aws:SecretsBroker register runs an image
// pinned by digest, the database bootstrap and the restore included: a tag pushed again cannot change
// what a task runs. Control: postgresImage back at postgres:16.11-alpine fails on the Dispatch
// bootstrap and restore.
func TestTaskImagesArePinnedByDigest(t *testing.T) {
	for _, row := range []struct {
		name  string
		run   func(t *testing.T) (map[string]pulumitest.Registration, error)
		tasks []string
	}{
		{"dispatch on a tailnet", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, minimalDispatchArgs())
		}, []string{"dispatch-bootstrap-task/dispatch-database-bootstrap", "dispatch-restore-task/dispatch-restore", "dispatch-task/dispatch"}},
		{"dispatch behind a listener", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, listenerDispatchArgs())
		}, []string{"dispatch-bootstrap-task/dispatch-database-bootstrap", "dispatch-restore-task/dispatch-restore", "dispatch-task/broker-caller"}},
		{"broker", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, minimalBrokerArgs())
		}, []string{"agent-secrets-db-bootstrap-task/agent-secrets-db-bootstrap", "agent-secrets-broker-task/agent-secrets-broker"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := row.run(t)
			require.NoError(t, err)
			images := taskImages(t, children)
			for _, container := range row.tasks {
				require.Contains(t, images, container)
			}
			for container, image := range images {
				require.Regexp(t, imageByDigest, image, container)
			}
		})
	}
}

// databaseClientImage replaces the PostgreSQL client the database bootstrap and the restore run, a
// tag included (the legacy inputs pass today's tag); the backup's dump keeps its digest.
func TestDatabaseClientImage(t *testing.T) {
	const tagged = "example.registry/postgres:client-tag"
	t.Run("dispatch", func(t *testing.T) {
		args := minimalDispatchArgs()
		args.DatabaseClientImage = tagged
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err)
		images := taskImages(t, children)
		require.Equal(t, tagged, images["dispatch-bootstrap-task/dispatch-database-bootstrap"])
		require.Equal(t, tagged, images["dispatch-restore-task/dispatch-restore"])
		require.Regexp(t, imageByDigest, images["dispatch-backup-task/dispatch-backup-dump"])
	})
	t.Run("broker", func(t *testing.T) {
		args := minimalBrokerArgs()
		args.DatabaseClientImage = tagged
		children, err := runDefaultBroker(t, args)
		require.NoError(t, err)
		images := taskImages(t, children)
		require.Equal(t, tagged, images["agent-secrets-db-bootstrap-task/agent-secrets-db-bootstrap"])
		require.Regexp(t, imageByDigest, images["agent-secrets-backup-task/agent-secrets-backup-dump"])
	})
}

// The digests the bootstrap and the restore run by default are the ones the dumps run: one build of
// each client per component.
func TestDatabaseClientImageDefaultsToTheDumpsDigest(t *testing.T) {
	for _, row := range []struct {
		name            string
		run             func(t *testing.T) (map[string]pulumitest.Registration, error)
		dump, bootstrap string
	}{
		{"dispatch", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, minimalDispatchArgs())
		}, "dispatch-backup-task/dispatch-backup-dump", "dispatch-bootstrap-task/dispatch-database-bootstrap"},
		{"broker", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, minimalBrokerArgs())
		}, "agent-secrets-backup-task/agent-secrets-backup-dump", "agent-secrets-db-bootstrap-task/agent-secrets-db-bootstrap"},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := row.run(t)
			require.NoError(t, err)
			images := taskImages(t, children)
			require.NotEmpty(t, images[row.dump])
			require.Equal(t, images[row.dump], images[row.bootstrap])
		})
	}
}
