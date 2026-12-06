package privacy

//ci:reads packages/contracts/fixtures/github-repository-read/* TestTheDaemonsIdReadReadsEachCapturedAnswer serves each answer captured from GitHub
//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json newAdmissionRig serves answers captured from Dispatch's real router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// admissionToken is the daemon's own GitHub token in these tests, which the fake GitHub requires,
// and admissionClaim the claim each start is for.
const (
	admissionToken = "ghs_daemon_admission"
	admissionClaim = "legion-legion-priv-1-implementer"
)

// capturedAnswer is one captured HTTP answer of the contract fixtures: Dispatch's privacy answers
// (status, code, body) and GitHub's repository reads (status, headers, body).
type capturedAnswer struct {
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

func readCaptured(t *testing.T, dir, file string) capturedAnswer {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", dir, file))
	if err != nil {
		t.Fatal(err)
	}
	var answer capturedAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Status < 100 || len(answer.Body) == 0 {
		t.Fatalf("capture %s/%s has no HTTP status or body", dir, file)
	}
	return answer
}

// admissionRig is a gate of project PRIV over a fake Dispatch, which serves one captured privacy
// answer and each issue's row, and a fake GitHub, which answers each repository's read: the reads
// the start rule makes, each through the daemon's real client of that service.
type admissionRig struct {
	t      *testing.T
	gate   *Gate
	github string
	log    testlog.Buffer

	mu           sync.Mutex
	privacy      capturedAnswer
	resolved     map[string]string
	recorded     map[string]string
	issueStatus  int
	issueReads   int
	privacyReads int
	repositories map[string]func(http.ResponseWriter)
	githubReads  []string
}

func newAdmissionRig(t *testing.T, fixture string) *admissionRig {
	t.Helper()
	r := &admissionRig{t: t, privacy: readCaptured(t, "dispatch-privacy", fixture), resolved: map[string]string{}, recorded: map[string]string{},
		repositories: map[string]func(http.ResponseWriter){}}
	board := httptest.NewServer(http.HandlerFunc(r.serveDispatch))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, board.Client().Transport)
	r.github = githubtest.Server(t, githubtest.Spec{Token: admissionToken, Handle: r.serveGitHub})
	r.gate = New("PRIV", client, Options{})
	if read := r.gate.Refresh(t.Context()); read.Err != nil {
		t.Fatal(read.Err)
	}
	r.gate.SetRepositoryReads(RepositoryReads{
		Issues: client,
		Recorded: func(_ context.Context, issue string) (ghrepo.Repository, error) {
			r.mu.Lock()
			name := r.recorded[issue]
			r.mu.Unlock()
			if name == "" {
				return ghrepo.Repository{}, errors.New("the record of the issue did not answer")
			}
			return ghrepo.Parse("the record's repository", name)
		},
		GitHub: func(_ context.Context, repository ghrepo.Repository) (githubrest.Client, error) {
			return githubrest.Client{Token: admissionToken, API: githubrest.RepositoryAPI(r.github, repository)}, nil
		},
		Log: slog.New(slog.NewJSONHandler(&r.log, nil)),
	})
	return r
}

func (r *admissionRig) serveDispatch(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/PRIV/privacy":
		r.privacyReads++
		w.WriteHeader(r.privacy.Status)
		_, _ = w.Write(r.privacy.Body)
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") && req.URL.Query().Get("exclude") == "artifacts":
		r.issueReads++
		if r.issueStatus != 0 {
			w.WriteHeader(r.issueStatus)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "DATABASE_UNAVAILABLE", "error": "database unavailable"})
			return
		}
		key := strings.TrimPrefix(req.URL.Path, "/api/v2/issues/")
		row := map[string]any{"key": key, "project": "PRIV", "title": "admission work", "status": "in_progress", "labels": []string{}, "last_seq": 1, "resolved_repo": nil}
		if resolved := r.resolved[key]; resolved != "" {
			row["resolved_repo"] = resolved
		}
		_ = json.NewEncoder(w).Encode(row)
	default:
		r.t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (r *admissionRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.githubReads = append(r.githubReads, req.URL.Path)
	answer, ok := r.repositories[strings.ToLower(req.URL.Path)]
	r.mu.Unlock()
	if req.Method != http.MethodGet || !ok {
		githubtest.Unexpected(r.t, w, req)
		return
	}
	answer(w)
}

// issue makes Dispatch resolve key to resolved and the record hold recorded ("" for none).
func (r *admissionRig) issue(key, resolved, recorded string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved[key], r.recorded[key] = resolved, recorded
}

// repository makes GitHub answer the read of name with id under fullName.
func (r *admissionRig) repository(name string, id int64, fullName string) {
	r.answer("/repos/"+name, func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": fullName, "name": fullName[strings.Index(fullName, "/")+1:]})
	})
}

func (r *admissionRig) answer(path string, answer func(http.ResponseWriter)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repositories[strings.ToLower(path)] = answer
}

func (r *admissionRig) reads() (issues, privacy int, github []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.issueReads, r.privacyReads, append([]string(nil), r.githubReads...)
}

// TestTheDaemonsIdReadReadsEachCapturedAnswer serves each file of
// packages/contracts/fixtures/github-repository-read from the fake GitHub, at the read of the name
// its capture asked, to a start whose issue resolves to that name and whose project admitted that
// name at the captured repository's id. The 301's Location is rewritten to the fake's own
// /repositories/<id>, which serves redirect-target-200.json, so no request leaves the test. Only
// own-200.json admits: the read follows the old name's redirect to the renamed repository, whose
// full_name is not the name asked, and the redirect target served for the old name directly holds
// for the same full_name; the missing repository is a read that did not answer. A file with no row
// fails the test.
func TestTheDaemonsIdReadReadsEachCapturedAnswer(t *testing.T) {
	t.Parallel()
	const id = 1146927990
	rows := map[string]struct {
		asked string
		want  Reason
		code  string
	}{
		"own-200.json":             {"cybermonklabs/legion", "", ""},
		"old-name-301.json":        {"sjawhar/legion", RepositoryNotAdmitted, "GITHUB_NAMES_ANOTHER_REPOSITORY"},
		"redirect-target-200.json": {"sjawhar/legion", RepositoryNotAdmitted, "GITHUB_NAMES_ANOTHER_REPOSITORY"},
		"missing-404.json":         {"cybermonklabs/no-such-repository-infra-8102", RepositoryUnread, "GITHUB_404"},
	}
	files, err := os.ReadDir(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-repository-read"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		row, ok := rows[file.Name()]
		if !ok {
			t.Errorf("captured GitHub read %s has no row", file.Name())
			continue
		}
		seen[file.Name()] = true
		t.Run(file.Name(), func(t *testing.T) {
			t.Parallel()
			captured := readCaptured(t, "github-repository-read", file.Name())
			target := readCaptured(t, "github-repository-read", "redirect-target-200.json")
			var github string
			var mu sync.Mutex
			var paths []string
			github = githubtest.Server(t, githubtest.Spec{Token: admissionToken, Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				serve := func(answer capturedAnswer) {
					for name, value := range answer.Headers {
						if strings.EqualFold(name, "location") {
							value = fmt.Sprintf("/repositories/%d", id)
						}
						w.Header().Set(name, value)
					}
					w.WriteHeader(answer.Status)
					_, _ = w.Write(answer.Body)
				}
				switch r.URL.Path {
				case "/repos/" + row.asked:
					serve(captured)
				case fmt.Sprintf("/repositories/%d", id):
					serve(target)
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			g := New("PRIV", readerFunc(func(context.Context, string) (dispatch.Privacy, error) {
				return dispatch.Privacy{Project: "PRIV", State: dispatch.PrivacyPrivate, AdmittedRepositories: []dispatch.AdmittedRepository{{Repository: row.asked, RepositoryID: id}}}, nil
			}), Options{})
			g.Refresh(t.Context())
			var log testlog.Buffer
			g.SetRepositoryReads(RepositoryReads{
				Issues: issueFunc(func(_ context.Context, key string) (dispatch.Issue, error) {
					return dispatch.Issue{Key: key, ResolvedRepo: row.asked}, nil
				}),
				Recorded: func(context.Context, string) (ghrepo.Repository, error) {
					return ghrepo.Parse("the record's repository", row.asked)
				},
				GitHub: func(_ context.Context, repository ghrepo.Repository) (githubrest.Client, error) {
					return githubrest.Client{Token: admissionToken, API: githubrest.RepositoryAPI(github, repository)}, nil
				},
				Log: slog.New(slog.NewJSONHandler(&log, nil)),
			})
			if got := g.AdmitsRepository(t.Context(), "PRIV-1"); got != row.want {
				t.Fatalf("captured %s for %s: hold %q, want %q", file.Name(), row.asked, got, row.want)
			}
			if row.code != "" && !strings.Contains(log.String(), `"code":"`+row.code+`"`) {
				t.Fatalf("captured %s: the hold's line %s names no code %s", file.Name(), log.String(), row.code)
			}
			mu.Lock()
			defer mu.Unlock()
			redirected := len(paths) == 2 && paths[1] == fmt.Sprintf("/repositories/%d", id)
			if file.Name() == "old-name-301.json" && !redirected {
				t.Fatalf("the old name's read reached %v, want its redirect followed to the fake's own repository by id", paths)
			}
			if file.Name() != "old-name-301.json" && len(paths) != 1 {
				t.Fatalf("captured %s: GitHub was asked %v, want the one read of %s", file.Name(), paths, row.asked)
			}
		})
	}
	for name := range rows {
		if !seen[name] {
			t.Errorf("captured GitHub read %s is missing", name)
		}
	}
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("uncaptured-%d", status), func(t *testing.T) {
			t.Parallel()
			r := newAdmissionRig(t, "private.json")
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.answer("/repos/example/privacy-fixture", func(w http.ResponseWriter) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded or service unavailable"}`))
			})
			if got := r.gate.AdmitsRepository(t.Context(), "PRIV-1"); got != RepositoryUnread {
				t.Fatalf("GitHub's %d holds %q, want %q", status, got, RepositoryUnread)
			}
		})
	}
}

type issueFunc func(context.Context, string) (dispatch.Issue, error)

func (f issueFunc) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	return f(ctx, key)
}

// The start rule over decision 25's captured answers, each read through the daemon's real clients:
// a closing project's admitted name at its id admits, and so does a name Dispatch admitted twice
// after a reuse, at either id; a third id under that name, a repository only an open join names
// (pending or ready), an issue with no resolved repository and a record that names another
// repository hold as not admitted; and a failed read of the issue, of the record, of the privacy
// answer, an answer with no admitted set and a gate with no reads hold as unread. Names are
// compared without case, and through the deployment's renames where they are given (Same,
// Serving), GitHub being asked the name it serves the repository under.
func TestTheStartRuleAdmitsOnlyAnAdmittedNameAtItsId(t *testing.T) {
	t.Parallel()
	const fixtureID, reusedID = 2375513209798212, 810202
	for _, row := range []struct {
		name    string
		fixture string
		arrange func(*admissionRig)
		want    Reason
	}{
		{"admittedNameAtItsId", "closing-with-joins.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.repository("example/privacy-fixture", fixtureID, "example/privacy-fixture")
		}, ""},
		{"reusedNameAtEitherAdmittedId", "closing-with-joins.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/reused-fixture", "example/reused-fixture")
			r.repository("example/reused-fixture", reusedID, "example/reused-fixture")
		}, ""},
		{"reusedNameAtAThirdId", "closing-with-joins.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/reused-fixture", "example/reused-fixture")
			r.repository("example/reused-fixture", 810203, "example/reused-fixture")
		}, RepositoryNotAdmitted},
		{"pendingJoinIsNoAdmission", "closing-with-joins.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/pending-fixture", "example/pending-fixture")
		}, RepositoryNotAdmitted},
		{"readyJoinIsNoAdmission", "closing-with-joins.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/ready-fixture", "example/ready-fixture")
		}, RepositoryNotAdmitted},
		{"namesComparedWithoutCase", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "Example/Privacy-Fixture", "example/privacy-fixture")
			r.repository("example/privacy-fixture", fixtureID, "example/privacy-fixture")
		}, ""},
		{"noResolvedRepository", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "", "example/privacy-fixture")
		}, RepositoryNotAdmitted},
		{"recordNamesAnotherRepository", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/other")
		}, RepositoryNotAdmitted},
		{"issueUnread", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.mu.Lock()
			r.issueStatus = http.StatusServiceUnavailable
			r.mu.Unlock()
		}, RepositoryUnread},
		{"recordUnread", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "")
		}, RepositoryUnread},
		{"privacyUnread", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.mu.Lock()
			r.privacy = readCaptured(r.t, "dispatch-privacy", "unavailable.json")
			r.mu.Unlock()
		}, RepositoryUnread},
		{"answerNoLongerClosingOrPrivate", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.mu.Lock()
			r.privacy = readCaptured(r.t, "dispatch-privacy", "public.json")
			r.mu.Unlock()
		}, RepositoryUnread},
		{"noAdmittedSet", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.mu.Lock()
			var body map[string]any
			_ = json.Unmarshal(r.privacy.Body, &body)
			delete(body, "admitted_repositories")
			r.privacy.Body, _ = json.Marshal(body)
			r.mu.Unlock()
		}, RepositoryUnread},
		{"noReads", "closing.json", func(r *admissionRig) {
			r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
			r.gate.SetRepositoryReads(RepositoryReads{})
		}, RepositoryUnread},
		{"renamedThroughTheDeploymentsRenames", "closing.json", func(r *admissionRig) {
			// Dispatch still resolves the name the repository had and admitted, the record holds
			// the name it moved to, and GitHub serves it under that name alone: the rule compares
			// the two names as one repository and asks GitHub the name it serves.
			renames := ghrepo.MustRenames(ghrepo.MustRename("example/privacy-fixture", "moved/privacy-fixture"))
			r.issue("PRIV-1", "example/privacy-fixture", "moved/privacy-fixture")
			r.repository("moved/privacy-fixture", fixtureID, "moved/privacy-fixture")
			r.gate.mu.Lock()
			r.gate.repositories.Same = renames.Same
			r.gate.repositories.Serving = func(repository ghrepo.Repository) ghrepo.Repository {
				return renames.Serving(repository, func(served ghrepo.Repository) bool {
					return strings.EqualFold(served.String(), "moved/privacy-fixture")
				})
			}
			r.gate.mu.Unlock()
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdmissionRig(t, row.fixture)
			row.arrange(r)
			if got := r.gate.AdmitsRepository(t.Context(), "PRIV-1"); got != row.want {
				t.Fatalf("hold %q, want %q; GitHub asked %v; log %s", got, row.want, r.githubReadsNow(), r.log.String())
			}
		})
	}
}

func (r *admissionRig) githubReadsNow() []string {
	_, _, github := r.reads()
	return github
}

// After a last read of public no start reads anything new (R5): the start rule holds nothing and
// asks neither Dispatch nor GitHub, and a gate with no reader holds nothing either. Each start of a
// closing project makes its own three reads, none of them kept from the start before it.
func TestTheStartRuleReadsAfreshForEachStartAndNothingAfterPublic(t *testing.T) {
	t.Parallel()
	t.Run("public", func(t *testing.T) {
		t.Parallel()
		r := newAdmissionRig(t, "public.json")
		r.issue("PRIV-1", "example/elsewhere", "example/elsewhere")
		_, before, _ := r.reads()
		if got := r.gate.AdmitsRepository(t.Context(), "PRIV-1"); got != "" {
			t.Fatalf("a public project's start held %q", got)
		}
		if issues, privacy, github := r.reads(); issues != 0 || privacy != before || len(github) != 0 {
			t.Fatalf("a public project's start read %d issues, %d privacy answers and GitHub %v, want nothing", issues, privacy-before, github)
		}
		if got := New("PRIV", nil, Options{}).AdmitsRepository(t.Context(), "PRIV-1"); got != "" {
			t.Fatalf("a gate with no reader held %q", got)
		}
	})
	t.Run("closing", func(t *testing.T) {
		t.Parallel()
		r := newAdmissionRig(t, "closing.json")
		r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
		r.repository("example/privacy-fixture", 2375513209798212, "example/privacy-fixture")
		_, before, _ := r.reads()
		for range 2 {
			if got := r.gate.AdmitsRepository(t.Context(), "PRIV-1"); got != "" {
				t.Fatalf("the admitted start held %q", got)
			}
		}
		if issues, privacy, github := r.reads(); issues != 2 || privacy-before != 2 || len(github) != 2 {
			t.Fatalf("two starts read %d issues, %d privacy answers and GitHub %v, want each read once per start", issues, privacy-before, github)
		}
	})
}

// A hold's line is written once for each claim while its hold and code stay the same, naming the
// project, the issue, the claim, the repository, the hold and its code and nothing of the answers'
// text (AdmitsClaim): a second claim of the same issue writes its own line, and an admitted start
// forgets the claim's hold, so its next hold is written again. A start that names no claim
// (AdmitsRepository) writes its hold once for its issue.
func TestTheStartRuleLogsEachHoldOnceForEachClaim(t *testing.T) {
	t.Parallel()
	const tester = "legion-legion-priv-1-tester"
	r := newAdmissionRig(t, "closing.json")
	r.issue("PRIV-1", "example/pending-fixture", "example/pending-fixture")
	for range 2 {
		if got := r.gate.AdmitsClaim(t.Context(), "PRIV-1", admissionClaim); got != RepositoryNotAdmitted {
			t.Fatalf("hold %q, want %q", got, RepositoryNotAdmitted)
		}
	}
	lines := strings.Split(strings.TrimSpace(r.log.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("two holds of one claim wrote %d lines: %s", len(lines), r.log.String())
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"project": "PRIV", "issue": "PRIV-1", "claim": admissionClaim, "repository": "example/pending-fixture",
		"reason": string(RepositoryNotAdmitted), "code": "NOT_ADMITTED"} {
		if line[key] != want {
			t.Fatalf("the hold's line %s = %v, want %s", key, line[key], want)
		}
	}
	if got := r.gate.AdmitsClaim(t.Context(), "PRIV-1", tester); got != RepositoryNotAdmitted {
		t.Fatalf("the second claim's hold %q, want %q", got, RepositoryNotAdmitted)
	}
	if got := strings.Count(r.log.String(), "\n"); got != 2 || !strings.Contains(r.log.String(), `"claim":"`+tester+`"`) {
		t.Fatalf("the second claim of the issue wrote %d lines in all, want its own: %s", got, r.log.String())
	}
	r.issue("PRIV-1", "example/privacy-fixture", "example/privacy-fixture")
	r.repository("example/privacy-fixture", 2375513209798212, "example/privacy-fixture")
	if got := r.gate.AdmitsClaim(t.Context(), "PRIV-1", admissionClaim); got != "" {
		t.Fatalf("the admitted start held %q", got)
	}
	r.issue("PRIV-1", "example/pending-fixture", "example/pending-fixture")
	r.gate.AdmitsClaim(t.Context(), "PRIV-1", admissionClaim)
	r.gate.AdmitsClaim(t.Context(), "PRIV-1", tester)
	if got := strings.Count(r.log.String(), "\n"); got != 3 {
		t.Fatalf("holds after the first claim's admitted start wrote %d lines in all, want 3: %s", got, r.log.String())
	}
	for range 2 {
		if got := r.gate.AdmitsRepository(t.Context(), "PRIV-1"); got != RepositoryNotAdmitted {
			t.Fatalf("the issue's hold %q, want %q", got, RepositoryNotAdmitted)
		}
	}
	if got := strings.Count(r.log.String(), "\n"); got != 4 || !strings.Contains(r.log.String(), `"claim":""`) {
		t.Fatalf("two holds of the issue with no claim wrote %d lines in all, want one more: %s", got, r.log.String())
	}
}
