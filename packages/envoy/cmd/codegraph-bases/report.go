package main

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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
		row, err := readFixtureEngineRow(o.engineRow)
		if err != nil {
			return fmt.Errorf("read engine row: %w", err)
		}
		result, err := consumer.PublishFixture(ctx, o.repo, o.engineStore, o.generation, row)
		return errors.Join(err, json.NewEncoder(out).Encode(result))
	}
	var list struct {
		codegraphbases.Sources
		Test     bool   `json:"test"`
		Revision *int64 `json:"revision"`
	}
	if err := readFixtureJSON(o.list, &list); err != nil {
		return fmt.Errorf("read source list: %w", err)
	}
	if !list.Test {
		return errors.New(`source list requires "test": true`)
	}
	if list.Revision == nil {
		return errors.New("source list requires revision")
	}
	if list.Sources.Sources == nil {
		return errors.New("source list requires sources")
	}
	list.Sources.Revision = *list.Revision
	var failures []error
	for _, region := range consumer.Buckets.Regions() {
		bucket := consumer.Buckets[region]
		updated, err := consumer.Objects.PublishSources(ctx, bucket, list.Sources)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", bucket, err))
			continue
		}
		_, _ = fmt.Fprintf(out, "%s revision=%d updated=%t\n", region, list.Sources.Revision, updated)
	}
	return errors.Join(failures...)
}

func readFixtureEngineRow(path string) (*codegraphbases.Engine, error) {
	if path == "" {
		return nil, nil
	}
	var input struct {
		Hash     string             `json:"hash"`
		Release  string             `json:"release"`
		Settings map[string]*string `json:"settings"`
	}
	if err := readFixtureJSON(path, &input); err != nil {
		return nil, err
	}
	row := &codegraphbases.Engine{Hash: input.Hash, Release: input.Release}
	if input.Settings != nil {
		row.Settings = make(map[string]string, len(input.Settings))
		for key, value := range input.Settings {
			if value == nil {
				return nil, fmt.Errorf("setting %q must be a string", key)
			}
			row.Settings[key] = *value
		}
	}
	return row, nil
}

func readFixtureJSON(path string, out any) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	body = bytes.Trim(body, " \t\r\n")
	if len(body) == 0 || body[0] != '{' {
		return errors.New("expected one JSON object")
	}
	return jsonv2.Unmarshal(body, out, jsonv2.RejectUnknownMembers(true))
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
	read := make(map[int64]codegraphbases.RepositoryIndexes)
	indexes := func(repositoryID int64) (codegraphbases.RepositoryIndexes, error) {
		if known, ok := read[repositoryID]; ok {
			return known, nil
		}
		known, err := c.Objects.ReadRepositoryIndexes(ctx, c.Buckets, repo, repositoryID, engine)
		if err != nil {
			return codegraphbases.RepositoryIndexes{}, err
		}
		read[repositoryID] = known
		for _, reason := range known.Withdrawals.Unread {
			_, _ = fmt.Fprintln(out, reason)
		}
		return known, nil
	}
	for _, region := range c.Buckets.Regions() {
		bucket := c.Buckets[region]
		entry, behind, err := lagInBucket(ctx, c.Objects, client, bucket, repo, now, indexes)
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

func lagInBucket(ctx context.Context, store codegraphbases.Store, client *lag.Client, bucket, repo string, now time.Time, indexes func(int64) (codegraphbases.RepositoryIndexes, error)) (codegraphbases.Entry, time.Duration, error) {
	list, _, err := store.ReadSources(ctx, bucket)
	if err != nil {
		return codegraphbases.Entry{}, 0, err
	}
	var selected codegraphbases.Source
	for _, source := range list.Sources {
		if source.Repo == repo {
			selected = source
			break
		}
	}
	if selected.Repo == "" {
		return codegraphbases.Entry{}, 0, fmt.Errorf("%s has no default branch in the source list", repo)
	}
	known, err := indexes(selected.RepositoryID)
	if err != nil {
		return codegraphbases.Entry{}, 0, err
	}
	entry, err := store.NewestUsable(ctx, bucket, repo, selected.RepositoryID, known)
	if err != nil {
		return codegraphbases.Entry{}, 0, withheldIndexText(bucket, err)
	}
	behind, err := client.Behind(ctx, repo, selected.RepositoryID, selected.DefaultBranch, entry.Commit, now)
	return entry, behind, err
}

type withheldText struct {
	text string
	err  error
}

func (e *withheldText) Error() string { return e.text }
func (e *withheldText) Unwrap() error { return e.err }

func withheldIndexText(bucket string, err error) error {
	switch {
	case errors.Is(err, codegraphbases.ErrIndexPartial):
		return &withheldText{text: "read index in gs://" + bucket + ": read only partly", err: err}
	case errors.Is(err, codegraphbases.ErrObjectIntegrity):
		return &withheldText{text: "read index in gs://" + bucket + ": the index or an object it lists failed verification", err: err}
	}
	return err
}
