//go:build unix

package natscallout

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestADispatchAnswerWithoutHoldFieldsUpdatesTheKeptMemberKind(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	const person = "person@example.com"
	newer := time.Now().UTC().Truncate(time.Microsecond)
	for _, asOf := range []time.Time{newer.Add(-time.Second), newer} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","as_of":%q}`, person, asOf.Format(time.RFC3339Nano))
		}))
		t.Cleanup(server.Close)
		client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
		client.Keep(st, nil, nil)
		kind, err := client.MemberKind(t.Context(), person)
		require.NoError(t, err)
		require.Equal(t, projectaccess.MemberFull, kind)
		require.NoError(t, client.AwaitKept(t.Context()))
		kept, found, err := st.KeptMemberKind(t.Context(), person)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, projectaccess.MemberFull, kept.Kind)
		require.True(t, kept.AsOf.Equal(asOf), "stored member kind is dated %s, want %s", kept.AsOf, asOf)
	}
}
