package projectaccesstest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	membershipPrefix   = "/api/v2/projects/"
	membershipSuffix   = "/membership"
	repositoriesPath   = "/api/v2/access/projects/"
	repositoriesSuffix = "/repositories"
	personPath         = "/api/v2/access/person"
)

const (
	releasedPrefix        = "/api/v1/"
	releasedProjectPrefix = releasedPrefix + "access/projects/"
)

type Row struct {
	Visibility        string
	Owner             string
	Listed            []string
	Repositories      []string
	Resolved          []string
	SlackChannels     []string
	OmitSlackChannels bool
}

type Server struct {
	URL     string
	Token   string
	Account StaticAccount

	released     bool
	logins       *Logins
	mu           sync.Mutex
	rows         map[string]Row
	people       map[string]string
	calls        int
	projectCalls int
	down         bool
	projectsDown bool
	answer       *rawAnswer
	stall        time.Duration
	held         map[string]bool
	until        map[string]time.Time
	asOf         time.Time
	on           map[string]func()
}

type rawAnswer struct {
	status int
	body   string
}

type StaticAccount string

func (a StaticAccount) Read() (string, error) { return string(a), nil }

// NewServer refuses the old project-access routes. The candidate-broker verifier test uses it.
func NewServer(t testing.TB, rows map[string]Row, people map[string]string) *Server {
	t.Helper()
	return newServer(t, rows, people, false)
}

// NewReleasedServer supports released brokers that still use an old project-access
// route or /api/v1; current-tree tests must use NewServer to catch obsolete requests.
// For every release, the released-producer test opts into it, so
// /api/v2/projects/{key}/membership, /api/v1/projects/{key}/membership and the old
// /api/v1/access/projects/{key} read the same mutable state through one authenticated handler.
func NewReleasedServer(t testing.TB, rows map[string]Row, people map[string]string) *Server {
	t.Helper()
	return newServer(t, rows, people, true)
}

func newServer(t testing.TB, rows map[string]Row, people map[string]string, released bool) *Server {
	t.Helper()
	var bearer [16]byte
	if _, err := rand.Read(bearer[:]); err != nil {
		t.Fatalf("mint the stand-in's bearer: %v", err)
	}
	s := &Server{
		Token: "dispatch-access-" + hex.EncodeToString(bearer[:]), released: released,
		rows: map[string]Row{}, people: map[string]string{}, held: map[string]bool{}, until: map[string]time.Time{},
		on: map[string]func(){},
	}
	for key, row := range rows {
		row.Listed, row.Repositories, row.Resolved = slices.Clone(row.Listed), slices.Clone(row.Repositories), slices.Clone(row.Resolved)
		row.SlackChannels = slices.Clone(row.SlackChannels)
		s.rows[key] = row
	}
	for login, kind := range people {
		s.people[login] = kind
	}
	s.Account = StaticAccount(s.Token)
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.URL = server.URL
	s.logins = &Logins{URL: s.URL, Account: s.Account}
	return s
}

// Calls counts the questions that Dispatch was asked. The record of a login is none.
func (s *Server) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *Server) ProjectCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projectCalls
}

func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *Server) SetProjectsDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectsDown = down
}

func (s *Server) SetMemberKind(person, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.people[person] = kind
}

func (s *Server) SetRepositories(project string, list []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[project]
	row.Resolved = slices.Clone(list)
	s.rows[project] = row
}

func (s *Server) SetAnswer(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = &rawAnswer{status: status, body: body}
}

func (s *Server) SetStall(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stall = d
}

// WhileOnItsWay has run called once, when the stand-in has made its next answer about about, a project's
// key or a person's address, and before it sends it.
func (s *Server) WhileOnItsWay(about string, run func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.on[about] = run
}

func (s *Server) takeOnItsWay(r *http.Request) func() {
	about := r.URL.Query().Get("person")
	if key, project := strings.CutPrefix(r.URL.Path, membershipPrefix); project {
		about = strings.TrimSuffix(key, membershipSuffix)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.on[about]
	delete(s.on, about)
	return run
}

func (s *Server) SetHeld(person string, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held[person] = held
}

func (s *Server) SetNotHeldUntil(person string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if until.IsZero() {
		delete(s.until, person)
		return
	}
	s.until[person] = until
}

func (s *Server) standing(person string) (bool, time.Time, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	asOf := time.Now().UTC().Truncate(time.Microsecond)
	if !asOf.After(s.asOf) {
		asOf = s.asOf.Add(time.Microsecond)
	}
	s.asOf = asOf
	if s.held[person] {
		return true, asOf, time.Time{}
	}
	return false, asOf, s.until[person]
}

func (s *Server) SetRow(key string, row Row) {
	row.Listed, row.Repositories, row.Resolved = slices.Clone(row.Listed), slices.Clone(row.Repositories), slices.Clone(row.Resolved)
	row.SlackChannels = slices.Clone(row.SlackChannels)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[key] = row
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	run := s.takeOnItsWay(r)
	if run == nil {
		s.answerTo(w, r)
		return
	}
	made := httptest.NewRecorder()
	s.answerTo(made, r)
	run()
	maps.Copy(w.Header(), made.Header())
	w.WriteHeader(made.Code)
	_, _ = made.Body.WriteTo(w)
}

func (s *Server) answerTo(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if s.released {
		if key, old := strings.CutPrefix(path, releasedProjectPrefix); old {
			path = membershipPrefix + key + membershipSuffix
		} else if route, old := strings.CutPrefix(path, releasedPrefix); old {
			path = "/api/v2/" + route
		}
	}
	if path == oauthwire.IssuedLoginPath {
		s.takeLogin(w, r)
		return
	}
	s.mu.Lock()
	s.calls++
	projectRoute := strings.HasPrefix(path, membershipPrefix) || strings.HasPrefix(path, repositoriesPath)
	if projectRoute {
		s.projectCalls++
	}
	down, canned, stall := s.down || projectRoute && s.projectsDown, s.answer, s.stall
	s.mu.Unlock()
	if down {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the stand-in is down"})
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"code": "METHOD_NOT_ALLOWED", "error": r.Method})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.Token {
		writeJSON(w, http.StatusForbidden, map[string]any{"code": "ACCESS_ACCOUNT_REQUIRED", "error": "the stand-in takes its own bearer alone"})
		return
	}
	if stall > 0 {
		select {
		case <-time.After(stall):
		case <-r.Context().Done():
			return
		}
	}
	if canned != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(canned.status)
		_, _ = w.Write([]byte(canned.body))
		return
	}
	person := r.URL.Query().Get("person")
	key, project := strings.CutPrefix(path, membershipPrefix)
	if project {
		key, project = strings.CutSuffix(key, membershipSuffix)
	}
	repositoriesKey, repositories := strings.CutPrefix(path, repositoriesPath)
	if repositories {
		repositoriesKey, repositories = strings.CutSuffix(repositoriesKey, repositoriesSuffix)
	}
	switch {
	case path == personPath:
		if person == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": "INVALID_QUERY", "error": "person is required"})
			return
		}
		held, asOf, until := s.standing(person)
		answer := map[string]any{"person": person, "member_kind": s.kind(person), "held": held, "as_of": asOf.Format(time.RFC3339Nano)}
		if !until.IsZero() {
			answer["not_held_until"] = until.UTC().Format(time.RFC3339Nano)
		}
		writeJSON(w, http.StatusOK, answer)
	case repositories:
		row, held := s.row(repositoriesKey)
		if !held || repositoriesKey == "" || strings.Contains(repositoriesKey, "/") {
			writeJSON(w, http.StatusNotFound, map[string]any{"code": "PROJECT_NOT_FOUND", "error": "no such project"})
			return
		}
		resolved := append([]string{}, row.Resolved...)
		slices.Sort(resolved)
		writeJSON(w, http.StatusOK, map[string]any{"project": repositoriesKey, "repositories": resolved})
	case project:
		row, held := s.row(key)
		if !held || key == "" || strings.Contains(key, "/") {
			writeJSON(w, http.StatusNotFound, map[string]any{"code": "PROJECT_NOT_FOUND", "error": "no such project"})
			return
		}
		answer := map[string]any{
			"project":     key,
			"visibility":  row.Visibility,
			"owner":       row.Owner,
			"person":      person,
			"member_kind": s.kind(person),
			"visible":     s.visible(row, person),
		}
		if !row.OmitSlackChannels {
			channels := row.SlackChannels
			if channels == nil {
				channels = []string{}
			}
			answer["slack_channels"] = channels
		}
		writeJSON(w, http.StatusOK, answer)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "error": r.URL.Path})
	}
}

func (s *Server) takeLogin(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	down := s.down
	s.mu.Unlock()
	if down {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the stand-in is down"})
		return
	}
	s.logins.serve(w, r)
}

func (s *Server) row(key string) (Row, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, held := s.rows[key]
	return row, held
}

func (s *Server) kind(person string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind, held := s.people[person]; held && person != "" {
		return kind
	}
	return "none"
}

func (s *Server) visible(row Row, person string) bool {
	if person == "" {
		return row.Visibility == "public"
	}
	if person == row.Owner || slices.Contains(row.Listed, person) {
		return true
	}
	return row.Visibility == "public" && s.kind(person) != "restricted"
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
