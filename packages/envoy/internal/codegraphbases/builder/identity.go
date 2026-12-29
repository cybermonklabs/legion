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
	podUID := getenv("POD_UID")
	if job == "" || namespace == "" || account == "" || !canonicalUUID(podUID) {
		return codegraphbases.RunResult{}, errors.New("Job must supply POD_JOB_NAME, POD_NAMESPACE, POD_SERVICE_ACCOUNT and a valid POD_UID")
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
		Job: job, PodUID: podUID, Cluster: cluster, KubernetesServiceAccount: namespace + "/" + account, GoogleAccount: googleAccount,
	}, nil
}

func resultBuckets(ctx context.Context, client *metadata.Client, pair codegraphbases.BucketPair) ([2]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	zone, err := readMetadata(ctx, client, "instance/zone")
	if err != nil {
		return [2]string{}, err
	}
	zone = zone[strings.LastIndexByte(zone, '/')+1:]
	i := strings.LastIndexByte(zone, '-')
	if i <= 0 || i != len(zone)-2 || pair[zone[:i]] == "" {
		return [2]string{}, fmt.Errorf("no result bucket for worker zone %q", zone)
	}
	region := zone[:i]
	for other, fallback := range pair {
		if other != region {
			return [2]string{pair[region], fallback}, nil
		}
	}
	return [2]string{}, errors.New("missing fallback result bucket")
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
