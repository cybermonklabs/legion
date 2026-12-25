package api

import (
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestTokenAnswerRoutesReadsRequiredPowerMasks(t *testing.T) {
	t.Parallel()
	handler := func(*server, http.ResponseWriter, *http.Request, string) {}
	introspection := readsTokensBack
	registered := []apiRoute{
		{http.MethodPost, "/literal", accountAuth(readsTokensBack, handler)},
		{http.MethodPost, "/variable", accountAuth(introspection, handler)},
		{http.MethodPost, "/combined", bounded(time.Second, accountAuth(readsGrantLog|introspection, handler))},
		{http.MethodGet, "/other-power", accountAuth(readsGrantLog, handler)},
		{http.MethodPost, "/no-power", accountAuth(noPower, handler)},
		{http.MethodPost, "/other-auth", public(func(*server, http.ResponseWriter, *http.Request) {})},
	}
	want := [][2]string{{http.MethodPost, "/literal"}, {http.MethodPost, "/variable"}, {http.MethodPost, "/combined"}}
	if got := tokenAnswerRoutes(registered); !reflect.DeepEqual(got, want) {
		t.Fatalf("token-reading routes = %v; want %v, including variable and combined powers", got, want)
	}
}
