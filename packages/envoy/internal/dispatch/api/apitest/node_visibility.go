//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const PrivateNodePhrase = "wolfram tangerine"

type PrivateNodeFixture struct {
	Handler                       http.Handler
	Database                      *store.Store
	Issue                         string
	SpecID                        string
	RefKey                        string
	First, Private, Last          string
	Comment                       string
	PrivateComment, PublicComment string
	Broker                        *ciphertokentest.StubBroker
}

func PrivateNodeAuthor() model.Actor { return model.Actor{Kind: "user", ID: "alice"} }
func PrivateNodeReader() model.Actor { return model.Actor{Kind: "user", ID: "bob"} }

func RecordedReader(t testing.TB, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.RecordedViewer(context.Background(), q, who)
	if err != nil {
		t.Fatalf("resolve what %s %q sees: %v", who.Kind, who.ID, err)
	}
	who.Viewer = &viewer
	return who
}

func ResolvedReader(t testing.TB, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.Resolve(context.Background(), q, who)
	if err != nil {
		t.Fatalf("resolve what %s %q sees: %v", who.Kind, who.ID, err)
	}
	who.Viewer = &viewer
	return who
}

const PrivateBlockID = "private"

const SharedCommentLength = len("01234567-89ab")

func (f PrivateNodeFixture) SharedCommentPrefix() string {
	return f.PublicComment[:SharedCommentLength]
}

func DispatchReferences(t *testing.T, handler http.Handler, reference, login string) *httptest.ResponseRecorder {
	t.Helper()
	return ReferencesAt(t, handler, "to", reference, login)
}
