//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func NewClosedSettlementHandler(t *testing.T) (http.Handler, *store.Store, *docs.Service, *clocktest.Fake) {
	t.Helper()
	settles := clocktest.New(time.Now())
	handler, database, documentService := closedSettlementHandlerOn(t, storetest.Open(t), true, docs.Deps{Clock: settles})
	return handler, database, documentService, settles
}

func ClosedSettlementHandlerSettlingAfter(t *testing.T, settle time.Duration, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	return closedSettlementHandlerOn(t, storetest.Open(t), true, docs.Deps{Settle: settle}, adjust...)
}

// ClosedSettlementHandlerOnStore serves an existing fixture database. Seed adds the
// interaction people when it is starting with a fresh clone of the empty template.
func ClosedSettlementHandlerOnStore(t *testing.T, database *store.Store, seed bool, settle time.Duration, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	return closedSettlementHandlerOn(t, database, seed, docs.Deps{Settle: settle}, adjust...)
}

func closedSettlementHandlerOn(t *testing.T, database *store.Store, seed bool, deps docs.Deps, adjust ...func(*api.DepsInput)) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	var documentService *docs.Service
	handler, database, _, _ := interactionServerOn(t, database, seed, func(database *store.Store) docs.API {
		deps.Store, deps.Identity, deps.CloseMargin = database, apitest.HeaderIdentity(database), apitest.PastTheRun
		documentService = docs.New(deps)
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	}, adjust...)
	return handler, database, documentService
}

func AwaitSettledVersionHolding(t *testing.T, handler http.Handler, database *store.Store, document, part string, clocks ...*clocktest.Fake) string {
	t.Helper()
	return apitest.AwaitSettledOn(t, fmt.Sprintf("document %s to settle a version holding %q (its latest version)", document, part), func() (string, bool) {
		_, version := DocumentTexts(t, handler, document)
		return version, strings.Contains(version, part) && !apitest.DocumentOwesSettlement(t, database, document)
	}, clocks...)
}
