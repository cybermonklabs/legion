package aws_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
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
	digest := "@sha256:" + strings.Repeat("0", 64)
	for _, row := range []struct {
		image   string
		refused bool
	}{
		{"registry-1.docker.io:443/library/postgres:16.11-alpine", true},
		{"registry-1.docker.io:0443/library/postgres:16.11-alpine", true},
		{"postgres:16.11-alpine", true},
		{"postgres:9.6-alpine", true},
		{"docker.io/library/postgres:16", true},
		{"library/postgres:16.11-alpine", true},
		{"index.docker.io/library/postgres:16.11-alpine", true},
		{"registry-1.docker.io/library/postgres:16.11-alpine", true},
		{"registry.hub.docker.com/library/postgres:16.11-alpine", true},
		{"public.ecr.aws/docker/library/postgres:15-alpine" + digest, true},
		{"registry-1.docker.io/postgres:16", true},
		{"docker.io:443/postgres:16", true},
		{"index.docker.io:443/library/postgres:16", true},
		{"registry.hub.docker.com:443/postgres:16", true},
		{"public.ecr.aws:443/docker/library/postgres:16", true},
		{"DOCKER.IO/postgres:16", true},
		{"INDEX.DOCKER.IO/postgres:16", true},
		{"ReGiStRy-1.DoCkEr.Io:443/library/postgres:16", true},
		{"REGISTRY.HUB.DOCKER.COM/library/postgres:16", true},
		{"PuBlIc.EcR.AwS:443/docker/library/postgres:16", true},
		{"postgres:16" + digest, true},
		{"registry-1.docker.io:443/library/postgres:16" + digest, true},
		{"PUBLIC.ECR.AWS:443/docker/library/postgres:16" + digest, true},
		{"postgres:17.11-alpine", false},
		{"library/postgres:17.12-alpine", false},
		{"docker.io/library/postgres:17.12-alpine", false},
		{"index.docker.io/library/postgres:17.12-alpine", false},
		{"registry-1.docker.io/library/postgres:17.12-alpine", false},
		{"registry.hub.docker.com/library/postgres:17.12-alpine", false},
		{"public.ecr.aws/docker/library/postgres:17.12-alpine", false},
		{"DOCKER.IO:443/postgres:17", false},
		{"PUBLIC.ECR.AWS:443/docker/library/postgres:17", false},
		{"registry-1.docker.io:443/library/postgres:17" + digest, false},
		{"postgres" + digest, false},
		{"registry-1.docker.io:443/library/postgres" + digest, false},
		{"postgres", false},
		{"postgres:alpine3.20", false},
		{"DOCKER.IO:443/postgres:latest", false},
		{"example.registry/postgres:16", false},
		{"registry-1.docker.io.example/library/postgres:16", false},
		{"registry-1.docker.io:444/library/postgres:16", false},
		{"public.ecr.aws:444/docker/library/postgres:16", false},
		{"public.ecr.aws/library/postgres:16", false},
		{"public.ecr.aws/postgres:16", false},
		{"docker.io/docker/library/postgres:16", false},
		{"DOCKER.IO/library/Postgres:16", false},
		{"postgres:16!", false},
	} {
		t.Run(row.image, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.DatabaseClientImage = row.image
			_, err := runDefaultDispatch(t, args)
			if !row.refused {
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
