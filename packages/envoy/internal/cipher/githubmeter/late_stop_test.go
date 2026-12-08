// packages/envoy/internal/cipher/githubmeter/late_stop_test.go
package githubmeter_test

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubmeter"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// quotaHold is next, but each GET /rate_limit waits until release is closed, the first one
// closing started as it begins to wait: a quota read GitHub has not answered yet.
type quotaHold struct {
	next             http.RoundTripper
	once             *sync.Once
	started, release chan struct{}
}

func (h quotaHold) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Path == "/rate_limit" {
		h.once.Do(func() { close(h.started) })
		<-h.release
	}
	return h.next.RoundTrip(request)
}

// TestTheStopLineCoversAnInstallationFirstServedDuringTheDrain: the stop pass reads the
// installations it knows when its reads start, and one the process first mints for and serves
// after that, while the airlock drains, gets a stop line too, which finish writes with the others:
// the pass's quota read of installation 11, the one installation its source lists, is held until
// installation 22's token has been minted and an airlock POST made
// with it, and released before finish runs. 22's line is final with seq 1, names the App and owner
// its minter registered, counts the POST's call and write and the token request, as the stand
// counted them, and holds error in place of every quota field, since no read of it fits the stop's
// bound. 11's line is the read line it is without 22: final with seq 1, GitHub's quota, no error.
// Each installation has one line. A finish that writes only the installations its reads started
// with writes no line of 22.
func TestTheStopLineCoversAnInstallationFirstServedDuringTheDrain(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{
			AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}, "1002": {"other-org": 22}},
			DistinctTokens:   true,
		})
		hold := quotaHold{next: r.minter, once: &sync.Once{}, started: make(chan struct{}), release: make(chan struct{})}
		r.meter = githubmeter.New(githubmeter.Options{
			Base: api,
			Sources: func(context.Context) (githubmeter.Sources, error) {
				return githubmeter.Sources{Apps: []githubmeter.App{{ID: "1001", Key: key}}}, nil
			},
			Transport: hold,
			Log:       slog.New(slog.NewJSONHandler(r.log, nil)),
		})
		finish := r.meter.BeginLast()
		<-hold.started
		token := r.mint("1002", 22, "other-org")
		r.airlockCall(writer, token, http.MethodPost, "/repos/other-org/proofs/statuses/"+proxyrulestest.GitHubCommitSHA, `{"state":"success","context":"drain"}`)
		close(hold.release)
		finish()

		lines := r.log.readings()
		if len(lines) != 2 {
			t.Fatalf("the stop pass wrote %d lines; want two, installation 11's and installation 22's: %+v", len(lines), lines)
		}
		late := lineOf(t, lines, "22")
		if !late.Final || late.Seq != 1 || late.AppID != "1002" || late.Owner != "other-org" {
			t.Errorf("installation 22's line is final %t, seq %d, app %q, owner %q; want the stop line, seq 1, of App 1002 on other-org", late.Final, late.Seq, late.AppID, late.Owner)
		}
		windows := r.windows("22")
		if len(windows) != 1 || windows[0].Calls != 1 || windows[0].Writes != 1 || windows[0].Mints != 1 {
			t.Fatalf("the stand counted installation 22's windows %+v; want one, with the POST's call and write and one token request", windows)
		}
		want := map[string]int{writer: 1}
		if !maps.Equal(late.CoreOwn, want) || !maps.Equal(late.CoreOwnWrites, want) || len(late.GraphQLOwn) != 0 || late.Mints == nil || *late.Mints != 1 {
			t.Errorf("installation 22's line counts core calls %v and writes %v, graphql calls %v, mints %v; want the POST's call and write under %s, %v and %v, no graphql call, and the one token request",
				late.CoreOwn, late.CoreOwnWrites, late.GraphQLOwn, late.Mints, writer, want, want)
		}
		if !strings.Contains(late.Error, "first served after the stop pass's reads started") {
			t.Errorf("installation 22's line holds error %q; want one saying it was first served after the stop pass's reads started", late.Error)
		}
		for _, field := range quotaFields {
			if late.has(field) {
				t.Errorf("installation 22's line holds %s beside its error; want no quota field", field)
			}
		}

		read := lineOf(t, lines, "11")
		if !read.Final || read.Seq != 1 || read.has("error") {
			t.Errorf("installation 11's line is final %t, seq %d, error %q; want the stop line, seq 1, with no error", read.Final, read.Seq, read.Error)
		}
		for _, field := range quotaFields {
			if !read.has(field) {
				t.Errorf("installation 11's line lacks %s; want GitHub's quota, as its read answered it", field)
			}
		}
	})
}
