package seed

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
)

func annotatedOn(t *testing.T, f *fakeGCP) AnnotatedStore {
	t.Helper()
	s, err := openGCP(context.Background(), "", "", gcpConfigSource{lookupEnv: f.lookupEnv, clientOptions: f.dialOpts})
	require.NoError(t, err)
	f.closeStoreOnCleanup(s)
	f.setMode("annotated")
	return s
}

func TestGCPSetAnnotationsReplacesOnlyWhatItsEtagRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeGCP(t)
	f.annotations = map[string]string{"owner": "example"}
	serveGCP(t, f)
	s := annotatedOn(t, f)

	read, err := s.Annotations(ctx, gcpSecret)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "example"}, read.Values)
	mine := map[string]string{"owner": "example", "added": "here"}
	require.NoError(t, s.SetAnnotations(ctx, gcpSecret, Annotations{Values: mine, ETag: read.ETag}))

	err = s.SetAnnotations(ctx, gcpSecret, Annotations{Values: map[string]string{"late": "writer"}, ETag: read.ETag})
	require.EqualError(t, err, "update-secret "+gcpSecret+" failed: FailedPrecondition")
	after, err := s.Annotations(ctx, gcpSecret)
	require.NoError(t, err)
	require.Equal(t, mine, after.Values, "a write under an etag that another write followed changed the secret")
}

func TestGCPFirstReadsVersionOneByItsNumber(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		fake      func(*fakeGCP) *fakeGCP
		want      string
		notServed bool
		err       string
	}{
		{name: "no version", fake: func(f *fakeGCP) *fakeGCP { return f }, notServed: true,
			err: "access-secret-version " + gcpSecret + "/versions/1 failed: NotFound"},
		{name: "a later version is the latest", want: "example-first",
			fake: func(f *fakeGCP) *fakeGCP { return f.with("example-first", enabled).with("example-second", enabled) }},
		{name: "disabled", fake: func(f *fakeGCP) *fakeGCP { return f.with("example-first", disabled).with("example-second", enabled) },
			err: "access-secret-version " + gcpSecret + "/versions/1 failed: FailedPrecondition"},
		{name: "destroyed", fake: func(f *fakeGCP) *fakeGCP { return f.with("", destroyed) },
			err: "access-secret-version " + gcpSecret + "/versions/1 failed: FailedPrecondition"},
		{name: "denied", fake: func(f *fakeGCP) *fakeGCP {
			f.failures = map[string]codes.Code{"AccessSecretVersion 1": codes.PermissionDenied}
			return f
		}, err: "access-secret-version " + gcpSecret + "/versions/1 failed: PermissionDenied"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := row.fake(newFakeGCP(t))
			serveGCP(t, f)
			value, err := annotatedOn(t, f).First(context.Background(), gcpSecret)
			require.Equal(t, row.want, string(value))
			require.Equal(t, row.notServed, errors.Is(err, ErrNotServed))
			if row.err == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, row.err)
		})
	}
}

// refusingTokens refuses its first fetches, as GKE's metadata server refuses a pod whose IAM member
// has not applied yet.
type refusingTokens struct{ refusals int }

func (r *refusingTokens) Token() (*oauth2.Token, error) {
	if r.refusals > 0 {
		r.refusals--
		return nil, errors.New("the platform refuses this identity a token")
	}
	return &oauth2.Token{AccessToken: gcpToken}, nil
}

func TestGCPTellsAnIdentityNotAdmittedFromEveryOtherRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code        codes.Code
		notAdmitted bool
	}{{codes.PermissionDenied, true}, {codes.Unauthenticated, false}, {codes.NotFound, false}, {codes.Internal, false}} {
		t.Run("Secret Manager answers "+row.code.String(), func(t *testing.T) {
			f := newFakeGCP(t)
			f.failures = map[string]codes.Code{"GetSecret": row.code}
			serveGCP(t, f)
			_, err := annotatedOn(t, f).Annotations(context.Background(), gcpSecret)
			require.EqualError(t, err, "get-secret "+gcpSecret+" failed: "+row.code.String())
			require.Equal(t, row.notAdmitted, errors.Is(err, ErrNotAdmitted))
			require.Equal(t, []string{"GetSecret"}, f.recorded())
		})
	}

	t.Run("the platform refuses a token, then gives one", func(t *testing.T) {
		f := newFakeGCP(t)
		serveGCP(t, f)
		delete(f.env, "GOOGLE_OAUTH_ACCESS_TOKEN")
		f.dialOpts = append(f.dialOpts, option.WithTokenSource(&refusingTokens{refusals: 1}))
		s := annotatedOn(t, f)
		_, err := s.Annotations(context.Background(), gcpSecret)
		require.EqualError(t, err, "get-secret "+gcpSecret+" failed: Unauthenticated")
		require.ErrorIs(t, err, ErrNotAdmitted)
		require.Empty(t, f.recorded(), "a call with no token reached Secret Manager")
		_, err = s.Annotations(context.Background(), gcpSecret)
		require.NoError(t, err)
	})
}
