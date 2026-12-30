package daemon

import (
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func recordedIssueRuntime(t *testing.T, github string, installs *installations) (*workflowRuntime, *detailDispatch) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-301", Tree: "LEGION-301", Project: "LEGION", Title: "existing", Phase: phase.Done,
		Generation: 1, Status: "done", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("zeta/tools"))
	client := &detailDispatch{resolved: map[string]string{"LEGION-301": "zeta/tools"}}
	return &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, installs: installs, log: quietLogger(),
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github, defaultBranchTTL, time.Now)}, client
}

func refusingGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("GitHub was asked %s %s; an event prepared from the record alone reads GitHub nothing", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
}

func TestARecordedIssuesEventIsPreparedFromItsRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	w, client := recordedIssueRuntime(t, refusingGitHub(t), installs)
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
		want  intake.DispatchIssue
	}{
		{
			name:  "an event on the repository the record holds",
			event: intake.DispatchIssue{Key: "LEGION-301", Seq: 2, Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets"},
			want: intake.DispatchIssue{Key: "LEGION-301", Seq: 2, Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets",
				PreparedAgainst: "acme/widgets"},
		},
		{
			name:  "a retained event, which names no repository",
			event: intake.DispatchIssue{Key: "LEGION-301", Seq: 3, Status: "todo", HandedOver: true, ResolvedRepoMissing: true},
			want: intake.DispatchIssue{Key: "LEGION-301", Seq: 3, Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets",
				PreparedAgainst: "acme/widgets"},
		},
		{
			name:  "an event on the record's repository in another spelling",
			event: intake.DispatchIssue{Key: "LEGION-301", Seq: 4, Status: "todo", HandedOver: true, ResolvedRepo: "Acme/Widgets"},
			want: intake.DispatchIssue{Key: "LEGION-301", Seq: 4, Status: "todo", HandedOver: true, ResolvedRepo: "Acme/Widgets",
				PreparedAgainst: "acme/widgets"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := w.prepareRepository(ctx, tc.event)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("prepareRepository of %#v = %#v, %v; want %#v applied", tc.event, got, err, tc.want)
			}
		})
	}
	if reads := client.readCount(); reads != 0 {
		t.Fatalf("Dispatch was read %d times for a recorded issue, want none", reads)
	}
	if asked := installs.asks(); len(asked) != 0 {
		t.Fatalf("GitHub's installations were read %v, want none: nothing changed", asked)
	}
}

func TestARecordedIssuesEventOnAnotherRepositoryCarriesGitHubsReadOfIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	w, client := recordedIssueRuntime(t, newNamedGitHub(t, map[string]string{"zeta/tools": "Zeta/Tools@trunk"}).url, installs)
	if kept, held := w.repositories.lookup("zeta/tools"); !held || kept.DefaultBranch != "main" {
		t.Fatalf("the repository state keeps %+v for zeta/tools (%t), want its read at main; this test proves nothing", kept, held)
	}

	event := intake.DispatchIssue{Key: "LEGION-301", Seq: 2, Status: "todo", HandedOver: true, ResolvedRepo: "zeta/tools"}
	got, err := w.prepareRepository(ctx, event)
	if err != nil {
		t.Fatalf("prepareRepository of an event resolving elsewhere = %v, want it prepared", err)
	}
	want := ghbranch.Repository{Name: ghrepo.MustParse("Zeta/Tools"), DefaultBranch: "trunk"}
	if got.RepositoryRead == nil || *got.RepositoryRead != want || got.RepositoryRefusal != "" {
		t.Fatalf("the prepared event carries the read %+v and the refusal %q, want GitHub's answer %+v and no refusal", got.RepositoryRead, got.RepositoryRefusal, want)
	}
	for _, role := range []string{"implement zeta/tools", "review zeta/tools"} {
		if reads := installs.reads(role); reads != 1 {
			t.Fatalf("the preparation made %d reads of %q, want one: a correction reads the installations at its preparation", reads, role)
		}
	}
	if reads := client.readCount(); reads != 0 {
		t.Fatalf("Dispatch was read %d times for a recorded issue, want none", reads)
	}
}

func TestARecordedIssuesEventCarriesWhatGitHubAnsweredForItsNewRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		missing  map[string]bool
		refusal  string
		kind     intake.RepositoryRefusalKind
		branches map[string]string
	}{
		{name: "a role App not installed", missing: map[string]bool{"review zeta/tools": true},
			refusal: "the review App is not installed on zeta/tools", kind: intake.RefusedByGitHub,
			branches: map[string]string{"zeta/tools": "zeta/tools@trunk"}},
		{name: "a name GitHub answers 404 for", branches: map[string]string{"acme/widgets": "acme/widgets@main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := recordedIssueRuntime(t, newNamedGitHub(t, tc.branches).url, &installations{missing: tc.missing})
			event := intake.DispatchIssue{Key: "LEGION-301", Seq: 2, Status: "todo", HandedOver: true, ResolvedRepo: "zeta/tools"}
			got, err := w.prepareRepository(ctx, event)
			if err != nil {
				t.Fatalf("prepareRepository = %v, want the event applied", err)
			}
			if got.RepositoryRead != nil || got.RepositoryRefusal != tc.refusal || got.RepositoryRefusalKind != tc.kind {
				t.Fatalf("the prepared event carries the read %+v and the refusal %q (%v), want no read and %q (%v)",
					got.RepositoryRead, got.RepositoryRefusal, got.RepositoryRefusalKind, tc.refusal, tc.kind)
			}
			if asked, want := w.followRequested.Load(), tc.refusal == ""; (asked != 0) != want {
				t.Fatalf("the preparation asked for %d follows, want one only for a read GitHub did not answer (%t)", asked, want)
			}
		})
	}
}

func TestRepositoryCorrectionRevalidatesTheDefaultBranch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		branch     string
		redirect   bool
		revision   int64
		elapsed    time.Duration
		tokenDelay time.Duration
		event      bool
		missingApp bool
		wantHeader string
		want304    int32
	}{
		{name: "unchanged response", branch: "trunk", revision: 2, elapsed: time.Minute, wantHeader: `"trunk"`, want304: 1},
		{name: "unannounced default branch edit", branch: "main", revision: 2, elapsed: time.Minute, wantHeader: `"trunk"`},
		{name: "redirect with a matching validator at its destination", branch: "main", redirect: true, revision: 2, elapsed: time.Minute, wantHeader: `"trunk"`},
		{name: "different revision", branch: "main", revision: 3, elapsed: time.Minute},
		{name: "expired preparation", branch: "trunk", revision: 2, elapsed: 2 * time.Minute},
		{name: "expires during token acquisition", branch: "trunk", revision: 2, elapsed: 119 * time.Second, tokenDelay: 2 * time.Second},
		{name: "role App no longer installed", branch: "main", revision: 2, elapsed: time.Minute, missingApp: true},
		{name: "repository event", branch: "main", revision: 2, elapsed: time.Minute, event: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const name = "zeta/tools"
			var now atomic.Int64
			var reads, hits atomic.Int32
			api := githubtest.Server(t, githubtest.Spec{Token: "implement-app-token-for-zeta", Handle: func(out http.ResponseWriter, req *http.Request) {
				header := req.Header.Get("If-None-Match")
				branch, etag := tc.branch, `"`+tc.branch+`"`
				switch reads.Add(1) {
				case 1:
					if req.URL.Path != "/repos/"+name || header != "" {
						t.Errorf("first request to %s has validator %q, want a cold request", req.URL.Path, header)
					}
					branch, etag = "trunk", `"trunk"`
				case 2:
					if req.URL.Path != "/repos/"+name || header != tc.wantHeader {
						t.Errorf("retry to %s has validator %q, want %q", req.URL.Path, header, tc.wantHeader)
					}
					now.Add(int64(5 * time.Second))
					if tc.redirect {
						http.Redirect(out, req, "/repositories/7", http.StatusMovedPermanently)
						return
					}
				case 3:
					if !tc.redirect || req.URL.Path != "/repositories/7" || header != "" {
						t.Errorf("third request to %s has validator %q, want only an unconditional redirect", req.URL.Path, header)
					}
					etag = `"trunk"`
				default:
					t.Errorf("unexpected additional GitHub request to %s", req.URL.Path)
				}
				out.Header().Set("ETag", etag)
				if header == etag {
					hits.Add(1)
					out.WriteHeader(http.StatusNotModified)
					return
				}
				_, _ = out.Write([]byte(`{"id":7,"full_name":"zeta/tools","default_branch":"` + branch + `"}`))
			}})
			repos := newRepositories("LEGION", ghrepo.Renames{})
			installs := &installations{}
			board := &repositoryDispatch{}
			tokens := &repositoryValidatorTokens{onRequest: func(count int) {
				if count == 2 {
					now.Add(int64(tc.tokenDelay))
				}
			}}
			w := &workflowRuntime{dispatch: board, repositories: repos, installs: installs, log: quietLogger(),
				defaultBranches: newDefaultBranches(tokens, repos, api, defaultBranchTTL, func() time.Time {
					return time.Unix(1, now.Load())
				})}
			recorded := &record.Issue{Repo: "acme/widgets"}
			event := intake.DispatchIssue{Key: "LEGION-301", Seq: 2, ResolvedRepo: name}
			prepare := func(want string) {
				t.Helper()
				got, follow := w.prepareRecorded(t.Context(), event, recorded, false, nil)
				if follow || got.RepositoryRead == nil || got.RepositoryRead.DefaultBranch != want {
					t.Fatalf("correction carried %+v (follow %t), want branch %s", got.RepositoryRead, follow, want)
				}
			}
			prepare("trunk")
			now.Store(int64(tc.elapsed))
			if tc.event {
				w.repositoryCacheEvent(repositoryCacheMessage(t, `{"repository":"zeta/tools","repository_id":"7"}`))
			}
			event.Seq = tc.revision
			wantChecks := 2
			if tc.missingApp {
				installs.setMissing(true, "review "+name)
				got, follow := w.prepareRecorded(t.Context(), event, recorded, false, nil)
				if follow || got.RepositoryRead != nil || got.RepositoryRefusalKind != intake.RefusedByGitHub {
					t.Fatalf("correction with a missing role installation = %+v (follow %t), want GitHub's refusal", got, follow)
				}
				wantChecks = 1
			} else {
				prepare(tc.branch)
			}
			wantReads := int32(2)
			if tc.redirect {
				wantReads++
			}

			now.Store(int64(tc.elapsed + 24*time.Hour + 3*time.Second))
			repos.recordRepository(name, ghbranch.Repository{Name: ghrepo.MustParse(name), DefaultBranch: "before-correction", ID: 7})
			admission := intake.DispatchIssue{Key: "LEGION-302", Seq: 1, Status: "todo", HandedOver: true, ResolvedRepo: name}
			if _, err := w.prepareUnrecorded(t.Context(), admission, false); err != nil {
				t.Fatalf("prepare the next issue for admission: %v", err)
			}
			got, ok := repos.lookup(name)
			if !ok || got.DefaultBranch != tc.branch {
				t.Fatalf("a subsequent issue gets branch %q (known %t), want %q", got.DefaultBranch, ok, tc.branch)
			}
			if reads.Load() != wantReads || hits.Load() != tc.want304 {
				t.Errorf("GitHub sent %d replies (%d not modified), want %d replies (%d not modified)", reads.Load(), hits.Load(), wantReads, tc.want304)
			}
			if len(installs.asks()) != 4 || len(board.webhookChecks()) != wantChecks || tokens.requests != 2 {
				t.Errorf("role installations = %d, webhook installations = %d, token requests = %d, want 4, %d, 2",
					len(installs.asks()), len(board.webhookChecks()), tokens.requests, wantChecks)
			}
		})
	}
}

type repositoryValidatorTokens struct {
	roleTokens
	requests  int
	onRequest func(int)
}

func (t *repositoryValidatorTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.requests++
	t.onRequest(t.requests)
	lease, err := t.roleTokens.Token(ctx, role, owner)
	lease.Installation, lease.Minted = "42", time.Unix(1, 0)
	return lease, err
}
