package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func runIdentity(ctx context.Context, client *metadata.Client, getenv func(string) string) (codegraphbases.RunResult, error) {
	job := getenv("POD_JOB_NAME")
	namespace, account := getenv("POD_NAMESPACE"), getenv("POD_SERVICE_ACCOUNT")
	if job == "" || namespace == "" || account == "" {
		return codegraphbases.RunResult{}, errors.New("Job must supply POD_JOB_NAME, POD_NAMESPACE and POD_SERVICE_ACCOUNT")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cluster, err := readMetadata(ctx, client, "instance/attributes/cluster-name")
	if err != nil {
		return codegraphbases.RunResult{}, err
	}
	googleAccount, err := readMetadata(ctx, client, "instance/service-accounts/default/email")
	if err != nil {
		return codegraphbases.RunResult{}, err
	}
	return codegraphbases.RunResult{
		Job: job, Cluster: cluster, KubernetesServiceAccount: namespace + "/" + account, GoogleAccount: googleAccount,
	}, nil
}

func readMetadata(ctx context.Context, client *metadata.Client, path string) (string, error) {
	value, err := client.GetWithContext(ctx, path)
	if err != nil {
		return "", fmt.Errorf("read Google metadata %s: %w", path, err)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("Google metadata %s is empty", path)
	}
	return value, nil
}
