package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestCheckBlockIgnoresOnlyTheBranchesAttribute(t *testing.T) {
	t.Parallel()
	const before = `:::check{#k1 run="env branches='before' go test ./..." branches="work"}` + "\nRun with branches=before.\n:::"
	for _, row := range []struct {
		name, after string
		equal       bool
	}{
		{"branches only", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=before.\n:::", true},
		{"attribute value", `:::check{#k1 run="env branches='after' go test ./..."}` + "\nRun with branches=before.\n:::", false},
		{"body text", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=after.\n:::", false},
		{"malformed block", `:::check{#k1 run="env branches='before' go test ./..."` + "\nRun with branches=before.\n:::", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := equalCheckWords(before, row.after); got != row.equal {
				t.Errorf("equalCheckWords = %t, want %t", got, row.equal)
			}
		})
	}
}

func TestAHistoricalCheckTextReadErrorDoesNotBecomeAComparison(t *testing.T) {
	t.Parallel()
	check := &displaymodel.CheckBlock{ArtifactID: "a", BlockID: "k1", Version: 2, SHA256: refs.BlockTextSum(checkWordsCurrent)}
	result := &displaymodel.CheckResult{CheckVersion: 1, CheckSHA256: refs.BlockTextSum(checkWordsHistorical)}
	readFailure := errors.New("historical check text read failed")
	q := &checkWordsQueryer{historicalError: readFailure}
	var memo checkWordsMemo
	moved, err := memo.checkWordsMoved(t.Context(), q, check, result)
	if !errors.Is(err, readFailure) {
		t.Fatalf("moved %t, error %v; want the historical read error", moved, err)
	}
	q.historicalError = nil
	moved, err = memo.checkWordsMoved(t.Context(), q, check, result)
	if err != nil || moved {
		t.Fatalf("after retry: moved %t, error %v; want false and no error", moved, err)
	}
}

const (
	checkWordsBody       = "\nThe server builds.\n:::"
	checkWordsHistorical = `:::check{#k1 run="go test ./..."}` + checkWordsBody
	checkWordsCurrent    = `:::check{#k1 run="go test ./..." branches="work"}` + checkWordsBody
)

type checkWordsQueryer struct {
	historicalError error
}

func (*checkWordsQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected row-set query")
}

func (q *checkWordsQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	version := args[2].(int)
	return checkWordsRow(func(dest ...any) error {
		var text string
		switch version {
		case 1:
			if q.historicalError != nil {
				return q.historicalError
			}
			text = checkWordsHistorical
		case 2:
			text = checkWordsCurrent
		default:
			return errors.New("unexpected check version")
		}
		if got, want := args[3], refs.BlockTextSum(text); got != want {
			return errors.New("unexpected check digest")
		}
		*dest[0].(*string) = text
		return nil
	})
}

type checkWordsRow func(...any) error

func (r checkWordsRow) Scan(dest ...any) error {
	return r(dest...)
}
