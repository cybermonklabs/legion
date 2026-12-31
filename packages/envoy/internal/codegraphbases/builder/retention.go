package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

const (
	fullRetention  = 48 * time.Hour
	dailyRetention = 30
	deletionGrace  = 24 * time.Hour
)

// Prune starts the deletion grace period for each generation outside the retention windows.
func Prune(ctx context.Context, store *codegraphbases.Store, bucket, repo string, repositoryID int64, engine codegraphbases.Engine, now time.Time) error {
	now = now.UTC()
	firstDay := utcDay(now).AddDate(0, 0, 1-dailyRetention)
	recent := now.Add(-fullRetention)
	return store.UpdateIndex(ctx, bucket, repo, repositoryID, engine, func(index *codegraphbases.Index) (bool, error) {
		kept := make([]bool, len(index.Entries))
		seen := make(map[time.Time]bool)
		for i := len(index.Entries) - 1; i >= 0; i-- {
			created := index.Entries[i].Created
			day := utcDay(created)
			kept[i] = i == len(index.Entries)-1 || !created.Before(recent) || (!day.Before(firstDay) && !seen[day])
			seen[day] = true
		}
		listed := index.Entries[:0]
		for i, entry := range index.Entries {
			if kept[i] {
				listed = append(listed, entry)
				continue
			}
			index.Retired = append(index.Retired, codegraphbases.RetiredEntry{
				Generation: entry.Generation, RunSequence: entry.RunSequence, Run: entry.Run, Commit: entry.Commit, LeftAt: now,
			})
		}
		changed := len(listed) != len(index.Entries)
		index.Entries = listed
		return changed, nil
	})
}

// Retire removes every listed generation while preserving its download grace period.
func Retire(ctx context.Context, store *codegraphbases.Store, bucket, repo string, repositoryID int64, engine codegraphbases.Engine, now time.Time) error {
	return store.UpdateIndex(ctx, bucket, repo, repositoryID, engine, func(index *codegraphbases.Index) (bool, error) {
		if len(index.Entries) == 0 {
			return false, nil
		}
		for _, entry := range index.Entries {
			index.Retired = append(index.Retired, codegraphbases.RetiredEntry{
				Generation: entry.Generation, RunSequence: entry.RunSequence, Run: entry.Run, Commit: entry.Commit, LeftAt: now.UTC(),
			})
		}
		index.Entries = nil
		return true, nil
	})
}

// BucketGC prunes the index and collects eligible generation objects. It reads
// the index after listing objects so that a concurrent append can protect them.
// The count includes objects kept by the index or grace period and replacements seen at deletion.
func BucketGC(ctx context.Context, store *codegraphbases.Store, bucket, repo string, repositoryID int64, engine codegraphbases.Engine, now time.Time) (int, error) {
	prefix, err := codegraphbases.GenerationsPrefix(repo, repositoryID, engine.Hash)
	if err != nil {
		return 0, err
	}
	if err := Prune(ctx, store, bucket, repo, repositoryID, engine, now); err != nil {
		return 0, err
	}
	b := store.Client.Bucket(bucket)
	objects, err := listGenerationObjects(ctx, b, prefix)
	if err != nil {
		return 0, err
	}
	index, _, err := store.ReadIndex(ctx, bucket, repo, repositoryID, engine.Hash)
	if err != nil {
		return 0, err
	}
	listed := make(map[string]bool, len(index.Entries))
	for _, entry := range index.Entries {
		listed[entry.Generation] = true
	}
	retired := make(map[string]time.Time, len(index.Retired))
	for _, entry := range index.Retired {
		retired[entry.Generation] = entry.LeftAt
	}
	remaining := len(objects)
	cutoff := now.Add(-deletionGrace)
	for _, object := range objects {
		if listed[object.generation] {
			continue
		}
		graceStart, wasRetired := retired[object.generation]
		if !wasRetired {
			graceStart = object.attrs.Created
		}
		if graceStart.IsZero() || !graceStart.Before(cutoff) {
			continue
		}
		attrs := object.attrs
		err := b.Object(attrs.Name).If(storage.Conditions{GenerationMatch: attrs.Generation}).Delete(ctx)
		switch {
		case err == nil, errors.Is(err, storage.ErrObjectNotExist):
			remaining--
		case isGenerationPreconditionFailure(err):
			continue
		default:
			return 0, fmt.Errorf("delete gs://%s/%s generation %d: %w", bucket, attrs.Name, attrs.Generation, err)
		}
	}
	return remaining, nil
}

type generationObject struct {
	generation string
	attrs      *storage.ObjectAttrs
}

func listGenerationObjects(ctx context.Context, bucket *storage.BucketHandle, prefix string) ([]generationObject, error) {
	iter := bucket.Objects(ctx, &storage.Query{Prefix: prefix})
	var objects []generationObject
	for {
		attrs, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			return objects, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list generation objects under %s: %w", prefix, err)
		}
		name, underPrefix := strings.CutPrefix(attrs.Name, prefix)
		id, leaf, _ := strings.Cut(name, "/")
		if !underPrefix || (leaf != "manifest.json" && leaf != "codegraph.db.zst") {
			continue
		}
		if !codegraphbases.ValidGeneration(id) {
			continue
		}
		if attrs.Generation <= 0 {
			return nil, fmt.Errorf("missing object generation for %s", attrs.Name)
		}
		objects = append(objects, generationObject{generation: id, attrs: attrs})
	}
}

func utcDay(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func isGenerationPreconditionFailure(err error) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == 412
}
