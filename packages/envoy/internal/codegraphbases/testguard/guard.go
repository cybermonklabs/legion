// Package testguard protects test tooling from writing to a production bucket.
package testguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"cloud.google.com/go/storage"
)

// ValidateTargets checks the configured sets before connecting to storage.
func ValidateTargets(targets, test, production map[string]string) error {
	if len(test) != 2 || len(production) != 2 || len(targets) == 0 {
		return errors.New("test tooling requires configured test and production pairs and a target")
	}
	allowed := make(map[string]bool, 2)
	for _, bucket := range test {
		allowed[bucket] = true
	}
	for _, bucket := range production {
		if allowed[bucket] {
			return fmt.Errorf("test and production buckets overlap at %q", bucket)
		}
	}
	for _, bucket := range targets {
		if !allowed[bucket] {
			return fmt.Errorf("bucket %q is outside the configured test pair", bucket)
		}
	}
	return nil
}

// VerifyMarkers confirms the targets themselves are marked for test operation.
func VerifyMarkers(ctx context.Context, client *storage.Client, targets map[string]string) error {
	for _, region := range slices.Sorted(maps.Keys(targets)) {
		bucket := targets[region]
		if err := verifyMarker(ctx, client, bucket); err != nil {
			return fmt.Errorf("bucket %q test role: %w", bucket, err)
		}
	}
	return nil
}

func verifyMarker(ctx context.Context, client *storage.Client, bucket string) error {
	reader, err := client.Bucket(bucket).Object("v1/bucket-role.json").NewReader(ctx)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(reader, 1025))
	if err = errors.Join(err, reader.Close()); err != nil {
		return err
	}
	if len(data) > 1024 {
		return errors.New("role marker exceeds 1024 bytes")
	}
	var marker struct {
		Role string `json:"role"`
	}
	if err := json.Unmarshal(data, &marker); err != nil {
		return err
	}
	if marker.Role != "test" {
		return fmt.Errorf("has role %q, expected test", marker.Role)
	}
	return nil
}
