package catchup_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/ghrename"
)

func tokenFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

const recordsSetting = "ENVOY_CATCHUP_PROGRAM_RECORDS_FILE=/etc/envoy/program-records.json"

func TestTheRenamedRepositoriesAreRead(t *testing.T) {
	t.Parallel()
	read := func(renames ...string) (catchup.Values, error) {
		return catchup.ReadSettings(append([]string{"ENVOY_CATCHUP_NATS_URLS=nats://a:4222", "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + tokenFile(t, "a-token"), recordsSetting}, renames...))
	}
	values, err := read("ENVOY_GITHUB_REPOSITORY_RENAMES=acme/old=acme/new")
	require.NoError(t, err)
	want, err := ghrename.Parse("acme/old=acme/new")
	require.NoError(t, err)
	require.Equal(t, want, values.RepositoryRenames)
	_, err = read("ENVOY_GITHUB_REPOSITORY_RENAMES=acme/old")
	require.ErrorContains(t, err, "ENVOY_GITHUB_REPOSITORY_RENAMES")
}

func TestTheSourceCheckIsRead(t *testing.T) {
	t.Parallel()
	read := func(set ...string) (catchup.Values, error) {
		return catchup.ReadSettings(append([]string{"ENVOY_CATCHUP_NATS_URLS=nats://a:4222", "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + tokenFile(t, "a-token"), recordsSetting}, set...))
	}
	values, err := read("ENVOY_CATCHUP_SOURCE_CHECK=true")
	require.NoError(t, err)
	require.True(t, values.SourceCheck)
	for _, off := range [][]string{nil, {"ENVOY_CATCHUP_SOURCE_CHECK="}, {"ENVOY_CATCHUP_SOURCE_CHECK=false"}} {
		values, err = read(off...)
		require.NoError(t, err)
		require.False(t, values.SourceCheck, off)
	}
	for _, wrong := range []string{"TRUE", "1", " true", "yes"} {
		_, err = read("ENVOY_CATCHUP_SOURCE_CHECK=" + wrong)
		require.ErrorContains(t, err, "ENVOY_CATCHUP_SOURCE_CHECK", wrong)
	}
}

func TestReadSettings(t *testing.T) {
	t.Parallel()
	token := tokenFile(t, "a-token\n")
	own := []string{"ENVOY_CATCHUP_NATS_URLS=nats://a:4222, nats://b:4222", "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + token, recordsSetting, "HOME=/home/envoy"}
	values, err := catchup.ReadSettings(own)
	require.NoError(t, err)
	require.Equal(t, catchup.Values{
		NATSURLs: []string{"nats://a:4222", "nats://b:4222"}, TokenFile: token, HealthPort: 8080, ProgramRecordsFile: "/etc/envoy/program-records.json",
	}, values, "without its setting a replica reads no old mail")
	values, err = catchup.ReadSettings(append(own, "ENVOY_CATCHUP_HEALTH_PORT=9090"))
	require.NoError(t, err)
	require.EqualValues(t, 9090, values.HealthPort)
	for value, want := range map[string]bool{"on": true, "off": false} {
		values, err = catchup.ReadSettings(append(own, "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS="+value))
		require.NoError(t, err, value)
		require.Equal(t, want, values.RecordNeedsHeartbeats, value)
	}
	for value, want := range map[string][]string{"nats://c:4222, nats://d:4222": {"nats://c:4222", "nats://d:4222"}, "": nil, " , ": nil} {
		values, err = catchup.ReadSettings(append(own, "ENVOY_CATCHUP_NATIVE_NATS_URLS="+value))
		require.NoError(t, err, value)
		require.Equal(t, []string{"nats://a:4222", "nats://b:4222"}, values.NATSURLs, value)
		require.Equal(t, want, values.NativeNATSURLs, value)
	}
	values, err = catchup.ReadSettings(append(own, "ENVOY_CATCHUP_OLD_MAIL_GIB=2"))
	require.NoError(t, err)
	require.Equal(t, 2<<30, values.OldMailBytes)

	const secret = "a-secret"
	for name, row := range map[string]struct {
		environ []string
		names   string
	}{
		"no servers":                  {own[1:], "ENVOY_CATCHUP_NATS_URLS"},
		"a blank server list":         {append([]string{"ENVOY_CATCHUP_NATS_URLS= , "}, own[1:]...), "ENVOY_CATCHUP_NATS_URLS"},
		"a server that is none":       {append([]string{"ENVOY_CATCHUP_NATS_URLS=nats://user:" + secret + "/x@a:4222"}, own[1:]...), "ENVOY_CATCHUP_NATS_URLS"},
		"a server with a user":        {append([]string{"ENVOY_CATCHUP_NATS_URLS=nats://a:4222, nats://admin:" + secret + "@b:4222"}, own[1:]...), "ENVOY_CATCHUP_NATS_URLS entry 2: it holds a credential"},
		"a server with a token":       {append([]string{"ENVOY_CATCHUP_NATS_URLS=" + secret + "@a:4222"}, own[1:]...), "ENVOY_CATCHUP_NATS_URLS entry 1: it holds a credential"},
		"a native server with a user": {append([]string{"ENVOY_CATCHUP_NATIVE_NATS_URLS=nats://c:4222, nats://admin:" + secret + "@d:4222"}, own...), "ENVOY_CATCHUP_NATIVE_NATS_URLS entry 2: it holds a credential"},
		"no token file":               {own[:1], "ENVOY_CATCHUP_NATS_TOKEN_FILE"},
		"a missing token file":        {append(own[:1:1], "ENVOY_CATCHUP_NATS_TOKEN_FILE="+token+".missing"), "ENVOY_CATCHUP_NATS_TOKEN_FILE"},
		"a blank token file":          {append(own[:1:1], "ENVOY_CATCHUP_NATS_TOKEN_FILE="+tokenFile(t, " \n")), "ENVOY_CATCHUP_NATS_TOKEN_FILE"},
		"a port that is none":         {append(own[:2:2], "ENVOY_CATCHUP_HEALTH_PORT=0"), "ENVOY_CATCHUP_HEALTH_PORT"},
		"an empty switch":             {append(own[:2:2], "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS="), "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS"},
		"a switch set to yes":         {append(own[:2:2], "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS=yes"), "ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS"},
		"too little memory":           {append(own[:2:2], "ENVOY_CATCHUP_OLD_MAIL_GIB=1"), "ENVOY_CATCHUP_OLD_MAIL_GIB"},
		"half a GiB":                  {append(own[:2:2], "ENVOY_CATCHUP_OLD_MAIL_GIB=2.5"), "ENVOY_CATCHUP_OLD_MAIL_GIB"},
		"more than a number":          {append(own[:2:2], "ENVOY_CATCHUP_OLD_MAIL_GIB=99999999999999999999"), "ENVOY_CATCHUP_OLD_MAIL_GIB"},
		"no memory":                   {append(own[:2:2], "ENVOY_CATCHUP_OLD_MAIL_GIB="), "ENVOY_CATCHUP_OLD_MAIL_GIB"},
		"no program records":          {own[:2:2], "ENVOY_CATCHUP_PROGRAM_RECORDS_FILE is required"},
	} {
		_, err := catchup.ReadSettings(row.environ)
		require.ErrorContains(t, err, row.names, name)
		require.NotContains(t, err.Error(), secret, name)
	}
}
