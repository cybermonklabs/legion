// Package testguard protects test tooling from writing to a production bucket.
package testguard

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
)

// ValidateTargets checks the configured sets before connecting to storage.
func ValidateTargets(targets, test, production map[string]string) error {
	return buildersettings.ValidateTargets(targets, test, production)
}

// VerifyMarkers confirms the targets themselves are marked for test operation.
func VerifyMarkers(ctx context.Context, client *storage.Client, targets map[string]string) error {
	return VerifyRoles(ctx, client, targets, "test")
}

// VerifyRoles checks each target's bucket role before the caller uses the bucket.
func VerifyRoles(ctx context.Context, client *storage.Client, targets map[string]string, role string) error {
	if role != "test" && role != "production" {
		return fmt.Errorf("unknown bucket role %q", role)
	}
	if err := buildersettings.DistinctBuckets(targets); err != nil {
		return err
	}
	for _, region := range slices.Sorted(maps.Keys(targets)) {
		bucket := targets[region]
		if err := verifyMarker(ctx, client, bucket, role); err != nil {
			return fmt.Errorf("bucket %q %s role: %w", bucket, role, err)
		}
	}
	return nil
}

func verifyMarker(ctx context.Context, client *storage.Client, bucket, role string) error {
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
	var marker map[string]string
	if err := jsonv2.Unmarshal(data, &marker); err != nil {
		return err
	}
	if len(marker) != 1 || marker["role"] != role {
		return fmt.Errorf("has role %q, expected %s", marker["role"], role)
	}
	return nil
}
