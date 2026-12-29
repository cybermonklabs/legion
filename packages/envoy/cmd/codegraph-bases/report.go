package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
)

func (o commandOptions) publish(ctx context.Context, consumer codegraphbases.Consumer, out io.Writer) error {
	if o.withdraw != "" {
		return consumer.WithdrawFixture(ctx, o.repo, o.engine, o.withdraw)
	}
	if o.list == "" {
		var row *codegraphbases.Engine
		if o.engineRow != "" {
			body, err := os.ReadFile(o.engineRow)
			if err != nil {
				return err
			}
			row = new(codegraphbases.Engine)
			if err := json.Unmarshal(body, row); err != nil {
				return fmt.Errorf("read engine row: %w", err)
			}
		}
		result, err := consumer.PublishFixture(ctx, o.repo, o.engineStore, o.generation, row)
		return errors.Join(err, json.NewEncoder(out).Encode(result))
	}
	body, err := os.ReadFile(o.list)
	if err != nil {
		return err
	}
	var sources codegraphbases.Sources
	if err := json.Unmarshal(body, &sources); err != nil {
		return err
	}
	var failures []error
	for _, region := range consumer.Buckets.Regions() {
		bucket := consumer.Buckets[region]
		updated, err := consumer.Objects.PublishSources(ctx, bucket, sources)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
			continue
		}
		_, _ = fmt.Fprintf(out, "%s revision=%d updated=%t\n", region, sources.Revision, updated)
	}
	return errors.Join(failures...)
}

func reportLag(ctx context.Context, c codegraphbases.Consumer, repo, engine string, interval time.Duration, out io.Writer) error {
	client := newLagClient()
	if interval == 0 {
		return lagSample(ctx, c, client, repo, engine, out)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		err := lagSample(ctx, c, client, repo, engine, out)
		select {
		case <-ctx.Done():
			return err
		case <-ticker.C:
		}
	}
}

func lagSample(ctx context.Context, c codegraphbases.Consumer, client *lag.Client, repo, engine string, out io.Writer) error {
	now := time.Now().UTC()
	var failures []error
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		entry, behind, err := lagInBucket(ctx, c.Objects, client, bucket, repo, engine, now)
		switch {
		case err != nil:
			_, _ = fmt.Fprintf(out, "%s %s %s %s unavailable %v\n", now.Format(time.RFC3339), repo, engine, region, err)
			failures = append(failures, fmt.Errorf("%s: %w", region, err))
		default:
			_, _ = fmt.Fprintf(out, "%s %s %s %s %s %s %d\n", now.Format(time.RFC3339), repo, engine, region, entry.Generation, entry.Commit, int64(behind/time.Second))
			if behind >= lag.Window {
				failures = append(failures, fmt.Errorf("%s: base %s is behind by %s", region, entry.Generation, behind))
			}
		}
	}
	return errors.Join(failures...)
}

func lagInBucket(ctx context.Context, store codegraphbases.Store, client *lag.Client, bucket, repo, engine string, now time.Time) (codegraphbases.Entry, time.Duration, error) {
	list, _, err := store.ReadSources(ctx, bucket)
	if err != nil {
		return codegraphbases.Entry{}, 0, err
	}
	var branch string
	for _, source := range list.Sources {
		if source.Repo == repo {
			branch = source.DefaultBranch
			break
		}
	}
	if branch == "" {
		return codegraphbases.Entry{}, 0, fmt.Errorf("%s has no default branch in the source list", repo)
	}
	entry, err := store.NewestUsable(ctx, bucket, repo, engine)
	if err != nil {
		return codegraphbases.Entry{}, 0, err
	}
	behind, err := client.Behind(ctx, repo, branch, entry.Commit, now)
	return entry, behind, err
}
