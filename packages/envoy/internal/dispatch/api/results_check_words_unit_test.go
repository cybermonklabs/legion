package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	check := &displaymodel.CheckBlock{ArtifactID: "a", BlockID: "k1", Version: 2, SHA256: "digest-2"}
	result := &displaymodel.CheckResult{CheckVersion: 1, CheckSHA256: "digest-1"}
	readFailure := errors.New("historical check text read failed")
	q := &checkWordsQueryer{historicalError: readFailure}
	var memo checkWordsMemo
	moved, err := memo.checkWordsMoved(t.Context(), q, check, result)
	if !errors.Is(err, readFailure) || !slices.Equal(q.versions, []int{2, 1}) {
		t.Fatalf("moved %t, error %v, read versions %v; want the historical read error after reading [2 1]", moved, err, q.versions)
	}
	q.historicalError = nil
	moved, err = memo.checkWordsMoved(t.Context(), q, check, result)
	if err != nil || moved || !slices.Equal(q.versions, []int{2, 1, 1}) {
		t.Fatalf("after retry: moved %t, error %v, read versions %v; want false, no error and [2 1 1]", moved, err, q.versions)
	}
}

type checkWordsQueryer struct {
	historicalError error
	versions        []int
}

func (*checkWordsQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected row-set query")
}

func (q *checkWordsQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	version := args[2].(int)
	q.versions = append(q.versions, version)
	return checkWordsRow(func(dest ...any) error {
		const body = "\nThe server builds.\n:::"
		var text string
		switch version {
		case 1:
			if q.historicalError != nil {
				return q.historicalError
			}
			text = `:::check{#k1 run="go test ./..."}` + body
		case 2:
			text = `:::check{#k1 run="go test ./..." branches="work"}` + body
		default:
			return errors.New("unexpected check version")
		}
		earliest := 1
		*dest[0].(*bool) = true
		*dest[1].(*bool) = true
		*dest[2].(**int) = &earliest
		*dest[3].(**string) = &text
		*dest[4].(**int) = &version
		*dest[5].(**int) = nil
		return nil
	})
}

type checkWordsRow func(...any) error

func (r checkWordsRow) Scan(dest ...any) error {
	return r(dest...)
}
