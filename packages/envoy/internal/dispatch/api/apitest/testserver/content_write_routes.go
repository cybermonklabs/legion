//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ContentWriteRecorder struct {
	*docs.Service
}

func noteContentWrite(ctx context.Context, document, entry string) {
	apitest.RecordedContentWrites.Lock()
	defer apitest.RecordedContentWrites.Unlock()
	apitest.RecordedContentWrites.Seen++
	route := core.RouteNameForTest(ctx)
	if route == "" {
		return
	}
	apitest.RecordedContentWrites.Calls[apitest.ContentWrite{Route: route, Document: document, Entry: entry}]++
}

func (recorder ContentWriteRecorder) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, apitest.SeedEntry)
	return recorder.Service.SeedText(ctx, artifactID, markdown, actor)
}

func (recorder ContentWriteRecorder) SeedPrepared(ctx context.Context, artifactID string, prepared docs.PreparedSeed, actor model.Actor) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, apitest.SeedEntry)
	return recorder.Service.SeedPrepared(ctx, artifactID, prepared, actor)
}

func (recorder ContentWriteRecorder) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, "ReplaceText")
	return recorder.Service.ReplaceText(ctx, artifactID, markdown, actor, precondition)
}

func (recorder ContentWriteRecorder) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	noteContentWrite(ctx, artifactID, "ApplyOps")
	return recorder.Service.ApplyOps(ctx, artifactID, ops, actor, precondition)
}

func (recorder ContentWriteRecorder) RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (docs.RebuildReport, docs.VersionResult, error) {
	noteContentWrite(ctx, artifactID, "RebuildDocument")
	return recorder.Service.RebuildDocument(ctx, artifactID, markdown, actor, precondition)
}

func (recorder ContentWriteRecorder) SetAskBlockText(ctx context.Context, artifactID, blockID string, edit docs.AskBlockEdit, actor model.Actor, precondition *model.EditPrecondition) (docs.AskBlockText, error) {
	noteContentWrite(ctx, artifactID, "SetAskBlockText")
	return recorder.Service.SetAskBlockText(ctx, artifactID, blockID, edit, actor, precondition)
}

type mountedTable struct {
	testHooks  bool
	registries core.RouteRegistries
	composed   string
}

func mountedTableOf(served *api.ServerForTest) mountedTable {
	deps := api.ServerDepsForTest(served)
	var composed strings.Builder
	for _, route := range deps.Routes {
		composed.WriteString(route.Method() + " " + route.Pattern() + "\n")
	}
	return mountedTable{testHooks: deps.TestHooks.Enabled, registries: served.Registries(), composed: composed.String()}
}

type mountedWrite struct{ writesContent, testHook bool }

var mountedWrites = struct {
	sync.Mutex
	tables  map[mountedTable]bool
	routes  map[string]mountedWrite
	writers map[string]bool
}{tables: map[mountedTable]bool{}, routes: map[string]mountedWrite{}, writers: map[string]bool{}}

func noteMountedWrites(served *api.ServerForTest) {
	table := mountedTableOf(served)
	mountedWrites.Lock()
	defer mountedWrites.Unlock()
	if mountedWrites.tables[table] {
		return
	}
	mountedWrites.tables[table] = true
	for address, route := range ServedWithRows(ServedRoutes(served)) {
		if address.Method == http.MethodGet {
			continue
		}
		name := address.Method + " " + address.Pattern
		mountedWrites.routes[name] = mountedWrite{
			writesContent: mountedWrites.routes[name].writesContent || route.WritesContent,
			testHook:      address.TestHook.Marked() || MadeUp(address),
		}
		if route.WritesContent {
			mountedWrites.writers[route.Method+" "+route.Pattern] = true
		}
	}
}

func mountedContentWrites() (names, addresses map[string]bool) {
	mountedWrites.Lock()
	defer mountedWrites.Unlock()
	names, addresses = maps.Clone(mountedWrites.writers), map[string]bool{}
	for address, route := range mountedWrites.routes {
		if route.writesContent {
			addresses[address] = true
		}
	}
	return names, addresses
}

func undeclaredContentWrites() []string {
	declared, _ := mountedContentWrites()
	apitest.RecordedContentWrites.Lock()
	defer apitest.RecordedContentWrites.Unlock()
	entries := map[string]map[string]bool{}
	for call := range apitest.RecordedContentWrites.Calls {
		if declared[call.Route] || call.Entry == apitest.SeedEntry {
			continue
		}
		if entries[call.Route] == nil {
			entries[call.Route] = map[string]bool{}
		}
		entries[call.Route][call.Entry] = true
	}
	var undeclared []string
	for _, route := range slices.Sorted(maps.Keys(entries)) {
		undeclared = append(undeclared, fmt.Sprintf("%s reached %s", route, strings.Join(slices.Sorted(maps.Keys(entries[route])), ", ")))
	}
	return undeclared
}

func takeContentWriteCensus() apitest.ContentWriteCensus {
	routes, addresses := mountedContentWrites()
	census := apitest.ContentWriteCensus{Declared: len(routes)}
	for address := range addresses {
		census.Requested += apitest.RequestsTo(address)
		census.Answered += apitest.AnsweredTo(address)
	}
	apitest.RecordedContentWrites.Lock()
	defer apitest.RecordedContentWrites.Unlock()
	census.Seen = apitest.RecordedContentWrites.Seen
	wrote := map[string]bool{}
	for call, count := range apitest.RecordedContentWrites.Calls {
		census.Routed += count
		if routes[call.Route] && call.Entry != apitest.SeedEntry {
			census.Recorded += count
			wrote[call.Route] = true
		}
	}
	census.Writing = len(wrote)
	return census
}

func RoutedDocuments(t testing.TB, served *api.ServerForTest) *docs.Service {
	t.Helper()
	return DocumentServiceIn(t, api.ServerDepsForTest(served).Docs)
}

func DocumentServiceIn(t testing.TB, documents docs.API) *docs.Service {
	t.Helper()
	service, ok := DocumentServiceOf(documents)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", documents)
	}
	return service
}

func DocumentServiceOf(documents docs.API) (*docs.Service, bool) {
	switch documents := documents.(type) {
	case *docs.Service:
		return documents, true
	case ContentWriteRecorder:
		return documents.Service, true
	}
	return nil, false
}

func unreachedUndeclaredWrites() (unreached []string, undeclared, reached int) {
	apitest.ReachedRoutes.Lock()
	defer apitest.ReachedRoutes.Unlock()
	mountedWrites.Lock()
	defer mountedWrites.Unlock()
	for name, route := range mountedWrites.routes {
		if route.writesContent || route.testHook {
			continue
		}
		undeclared++
		if apitest.ReachedRoutes.Requests[name] == 0 {
			unreached = append(unreached, name)
		}
	}
	slices.Sort(unreached)
	return unreached, undeclared, len(apitest.ReachedRoutes.Requests)
}
