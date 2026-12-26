package aws_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

var imageByDigest = envoyaws.DispatchImageShape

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

func TestAClientImageBelowTheServersMajorIsRefused(t *testing.T) {
	for image, refused := range map[string]bool{
		"postgres:16.11-alpine":                                                              true,
		"postgres:9.6-alpine":                                                                true,
		"docker.io/library/postgres:16":                                                      true,
		"library/postgres:16.11-alpine":                                                      true,
		"index.docker.io/library/postgres:16.11-alpine":                                      true,
		"registry-1.docker.io/library/postgres:16.11-alpine":                                 true,
		"registry.hub.docker.com/library/postgres:16.11-alpine":                              true,
		"public.ecr.aws/docker/library/postgres:15-alpine@sha256:" + strings.Repeat("0", 64): true,
		"postgres:17.11-alpine":                                                              false,
		"library/postgres:17.12-alpine":                                                      false,
		"docker.io/library/postgres:17.12-alpine":                                            false,
		"index.docker.io/library/postgres:17.12-alpine":                                      false,
		"registry-1.docker.io/library/postgres:17.12-alpine":                                 false,
		"registry.hub.docker.com/library/postgres:17.12-alpine":                              false,
		"public.ecr.aws/docker/library/postgres:17.12-alpine":                                false,
		"postgres:alpine3.20":                                                                false,
		"example.registry/postgres:16":                                                       false,
	} {
		t.Run(image, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.DatabaseClientImage = image
			_, err := runDefaultDispatch(t, args)
			if !refused {
				require.NoError(t, err)
				return
			}
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "databaseClientImage", input.Input)
			require.ErrorContains(t, err, "databaseClientImage")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDatabaseClientImageDefaultsToTheDumpsDigest(t *testing.T) {
	for _, row := range []struct {
		name                     string
		run                      func(t *testing.T) (map[string]pulumitest.Registration, error)
		dump, bootstrap, restore string
	}{
		{"dispatch", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, minimalDispatchArgs())
		}, "dispatch-backup-task/dispatch-backup-dump", "dispatch-bootstrap-task/dispatch-database-bootstrap", "dispatch-restore-task/dispatch-restore"},
		{"broker", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, minimalBrokerArgs())
		}, "agent-secrets-backup-task/agent-secrets-backup-dump", "agent-secrets-db-bootstrap-task/agent-secrets-db-bootstrap", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := row.run(t)
			require.NoError(t, err)
			images := taskImages(t, children)
			require.NotEmpty(t, images[row.dump])
			require.Equal(t, images[row.dump], images[row.bootstrap])
			if row.restore != "" {
				require.Equal(t, images[row.dump], images[row.restore])
			}
		})
	}
}
