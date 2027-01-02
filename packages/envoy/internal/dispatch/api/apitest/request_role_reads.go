//go:build testhooks

package apitest

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// RoleRead is a read that answers from the pool that it is given.
type RoleRead = func(ctx context.Context, q *store.Pool) (any, error)

// RequireIndexesUnderRowPolicies sends each read as the tables' owner and, for person, who sees projects, as the role of
// requests, which the row policies hold. Both have to give the same answer, and an answer that isn't empty. No statement of the
// second may lose an index that the owner's plan searches by. What a function that runs as the owner reads is judged once for
// each function, not here.
func RequireIndexesUnderRowPolicies(t *testing.T, database *store.Store, person string, projects []string, reads map[string]RoleRead) {
	t.Helper()
	request := storetest.Request(t, database)
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	asRequest := store.WithViewer(judged, store.Viewer{Person: person, Sees: projects, Open: true})
	for name, read := range reads {
		want, err := read(t.Context(), database.Pool)
		if err != nil {
			t.Errorf("read %s as the owner: %v", name, err)
			continue
		}
		if answer := reflect.ValueOf(want); answer.IsZero() || answer.Kind() == reflect.Map && answer.Len() == 0 {
			t.Errorf("%s, as the owner: an empty answer, %+v, which proves nothing of the other role", name, want)
		}
		got, err := read(asRequest, request.Pool)
		if err != nil {
			t.Errorf("read %s as the role of requests: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %+v, want the owner's answer, %+v", name, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
