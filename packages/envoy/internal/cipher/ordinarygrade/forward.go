package ordinarygrade

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrForwardDenied means the request or its evidence cannot authorize an upstream call.
	ErrForwardDenied = errors.New("ordinary grade forward denied")
	// ErrForwardUnknown means the upstream answer did not establish the required evidence.
	ErrForwardUnknown = errors.New("ordinary grade forward evidence unknown")
)

// UnknownEvidence is ErrForwardUnknown with the step that failed and, when there is one, its
// cause, such as GitHub's status, the mint's own error, the secret store's error without a URL
// (WithoutURL), or the class of a transport failure, so that the line a 503 or a roster logs
// tells one failure from another. A cause
// that is unknown evidence already names its own step and is returned as it is. The cause must
// never carry a token, a signed URL or an answer's body.
func UnknownEvidence(step string, cause error) error {
	switch {
	case cause == nil:
		return fmt.Errorf("%w: %s", ErrForwardUnknown, step)
	case errors.Is(cause, ErrForwardUnknown):
		return cause
	}
	return fmt.Errorf("%w: %s: %w", ErrForwardUnknown, step, cause)
}

// WithoutURL is err with the URL of a *url.Error left out, since a URL can carry a signed query:
// its operation and its cause, which the errors chain still reaches.
func WithoutURL(err error) error {
	var failed *url.Error
	if !errors.As(err, &failed) {
		return err
	}
	return fmt.Errorf("%s: %w", failed.Op, failed.Err)
}

const (
	forwardSchema      = 1
	githubAPI          = "https://api.github.com"
	forwardPageSize    = 100
	forwardMaxPages    = 10
	forwardMaxRuns     = 32
	forwardMaxTarget   = 8192
	forwardMaxJSON     = 4 << 20
	forwardMaxEnvelope = 4 << 20
	forwardMaxLog      = 256 << 10
	forwardMaxZIP      = 32 << 20
)

// ForwardScope contains only facts loaded from trusted install and observation records.
// VerifiedCallerRevisions maps exact commits to independently verified caller blob Git SHAs.
// ProtectedWorkflow is the full owner/repository/.github/workflows/file path.
// WorkflowSHA records the installation-time revision of the protected workflow.
// BoundaryPosition is the absolute position of Boundary. New installations start at 1.
// CopyLayout and CopyBucket are required for retained publication recovery.
// An observation's target activity is the newest verified activity at its cutoff.
type ForwardScope struct {
	AdmissionID, ObservationID, ExperimentID             string
	Repository                                           string
	RepositoryID                                         int64
	Ref                                                  string
	WorkflowID                                           int64
	CallerPath, CallerBlob                               string
	ProtectedWorkflow, ProtectedWorkflowRef, WorkflowSHA string
	Cutoff                                               time.Time
	Boundary                                             ForwardPush
	BoundaryPosition                                     int64
	VerifiedCallerRevisions                              map[string]string
	GradingImages                                        []string
	CopyLayout, CopyBucket                               string
}

// ForwardPush identifies an authenticated installation or continuation boundary.
type ForwardPush struct {
	ID, Before, After, Type string
	At                      time.Time
}

// ForwardContinuation identifies the position from which a later observation
// can replay exact-ref activity, along with the tip verified at this cutoff.
type ForwardContinuation struct {
	RepositoryID int64
	Ref          string
	From         ForwardPush
	FromPosition int64
	Push         ForwardPush
	Position     int64
	Tip          string
	Cutoff       time.Time
}

// ForwardRunHint is an Actions run that exact GitHub discovery listed for the target activity.
// The exact GET must confirm it before the broker authorizes any reads derived from that run.
type ForwardRunHint struct {
	// The exact GitHub Actions run ID.
	RunID int64 `json:"run_id"`
	// The latest attempt reported for the run.
	Attempt int64 `json:"attempt"`
	// The admitted numerical GitHub repository ID.
	RepositoryID int64 `json:"repository_id"`
	// The admitted full Git ref.
	Ref string `json:"ref"`
	// The revision the run grades.
	Revision string `json:"revision"`
	// The numerical ID of the admitted caller workflow.
	WorkflowID int64 `json:"workflow_id"`
	// The caller workflow path within its repository.
	Path string `json:"path"`
	// The original Actions run creation time in UTC.
	CreatedAt time.Time `json:"created_at"`
}

// ForwardRequest carries the original GitHub request target and the server clock
// after the API verifies Proof and resolves the caller's admission and observation.
type ForwardRequest struct {
	AdmissionID, ObservationID, Method, Target string
	StartedAt                                  time.Time
}

// ForwardResponse is a bounded answer from the broker's authenticated HTTP transport.
// Use the filtered response returned by Observe when answering the caller.
type ForwardResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// ForwardPermit binds a canonical GitHub GET to a specific checked envelope.
// Only Authorize creates a usable permit.
type ForwardPermit struct {
	scope, version    [sha256.Size]byte
	target            string
	kind              forwardKind
	id, attempt, step int64
	page              int
}

// Target returns the canonical origin-form request URI to send to api.github.com.
func (p ForwardPermit) Target() string { return p.target }

type forwardKind uint8

const (
	forwardActivity forwardKind = iota + 1
	forwardRef
	forwardRun
	forwardJobs
	forwardOrigin
	forwardProducer
	forwardPublisher
	forwardInventory
	forwardZIP
	forwardDiscovery
	forwardJobsReplay
)

// Forward authorizes one observation. Its envelopes belong only in broker-owned
// transactional storage. The API must serialize or reserve the active revision
// before sending an authorized request, use only its own authenticated upstream
// responses, and commit each successor by compare-and-swap before returning the
// filtered answer. Never accept an envelope from a requester.
type Forward struct {
	scope                       ForwardScope
	identity                    [sha256.Size]byte
	root, branch, protectedPath string
}

type forwardState struct {
	Schema                                int
	Scope                                 [sha256.Size]byte
	Revision                              uint64
	Predecessor                           *[sha256.Size]byte `json:",omitempty"`
	Unknown                               bool
	Activity                              []ForwardPush
	Cursors                               []string
	Next                                  string
	Pages, FirstRows                      int
	FirstHasNext, Covered, ActivityClosed bool
	LiveRefSHA                            string
	FeedSet, FeedClosed                   bool
	FeedUnavailable                       bool
	Missing                               string
	Discovered                            map[int64]ForwardRunHint
	DiscoveryOrdinals                     map[int64]int64
	Runs                                  map[int64]forwardRunEvidence
	ClosedRuns                            map[int64]bool
	Jobs, OriginJobs                      forwardPageEvidence[forwardJob]
	ReplayJobs                            forwardPageEvidence[forwardJob]
	Inventory                             forwardPageEvidence[forwardArtifact]
	ZIPRead                               bool
	ArchiveRefused                        bool
	Origin                                *forwardRunEvidence
	Publication, Producer                 *forwardBinding
}

// NewForward snapshots the server's immutable scope for an admitted observation.
func NewForward(scope ForwardScope) (*Forward, error) {
	protected := strings.SplitN(scope.ProtectedWorkflow, "/", 3)
	if !forwardHandle.MatchString(scope.AdmissionID) || !forwardHandle.MatchString(scope.ObservationID) ||
		!validForwardSegment(scope.ExperimentID) || !validForwardRepo(scope.Repository) || scope.RepositoryID <= 0 ||
		!strings.HasPrefix(scope.Ref, "refs/heads/") || !validForwardRef(scope.Ref) || scope.WorkflowID <= 0 ||
		!validForwardWorkflow(scope.CallerPath) || !forwardCommit(scope.CallerBlob) || !forwardCommit(scope.WorkflowSHA) ||
		len(protected) != 3 || !validForwardRepo(protected[0]+"/"+protected[1]) || !validForwardWorkflow(protected[2]) ||
		!strings.HasPrefix(scope.ProtectedWorkflowRef, "refs/tags/") || !validForwardRef(scope.ProtectedWorkflowRef) ||
		!forwardTime(scope.Cutoff) || !validForwardPush(scope.Boundary) || scope.Boundary.At.After(scope.Cutoff) ||
		scope.BoundaryPosition <= 0 ||
		len(scope.VerifiedCallerRevisions) > forwardMaxPages*forwardPageSize || len(scope.GradingImages) > 32 ||
		(scope.CopyLayout == "") != (scope.CopyBucket == "") ||
		(scope.CopyLayout != "" && (!validForwardSegment(scope.CopyLayout) || !validForwardSegment(scope.CopyBucket))) {
		return nil, ErrForwardDenied
	}
	revisions := make(map[string]string, len(scope.VerifiedCallerRevisions))
	for revision, blob := range scope.VerifiedCallerRevisions {
		if !forwardCommit(revision) || !forwardCommit(blob) {
			return nil, ErrForwardDenied
		}
		revisions[revision] = blob
	}
	scope.VerifiedCallerRevisions = revisions
	scope.GradingImages = slices.Clone(scope.GradingImages)
	slices.Sort(scope.GradingImages)
	for _, image := range scope.GradingImages {
		if !forwardImage.MatchString(image) {
			return nil, ErrForwardDenied
		}
	}
	scope.Cutoff, scope.Boundary.At = scope.Cutoff.UTC(), scope.Boundary.At.UTC()
	data, err := json.Marshal(scope)
	if err != nil {
		return nil, ErrForwardDenied
	}
	return &Forward{scope: scope, identity: sha256.Sum256(data), root: "/repos/" + scope.Repository,
		branch: strings.TrimPrefix(scope.Ref, "refs/heads/"), protectedPath: protected[2]}, nil
}

// InitialEnvelope returns the empty state to store when creating this observation.
func (f *Forward) InitialEnvelope() []byte {
	data, _ := json.Marshal(forwardState{Schema: forwardSchema, Scope: f.identity})
	return data
}

func (f *Forward) open(data []byte) (forwardState, error) {
	state, err := f.decodeEnvelope(data)
	if err != nil || state.Unknown {
		return forwardState{}, ErrForwardDenied
	}
	return state, nil
}

func (f *Forward) decodeEnvelope(data []byte) (forwardState, error) {
	var state forwardState
	if len(data) > forwardMaxEnvelope || !decodeForwardJSON(data, &state, true) ||
		state.Schema != forwardSchema || state.Scope != f.identity ||
		state.Pages < 0 || state.Pages > forwardMaxPages || state.FirstRows < 0 || state.FirstRows > len(state.Activity) ||
		(state.Covered && !slices.ContainsFunc(state.Activity, func(push ForwardPush) bool { return sameForwardPush(push, f.scope.Boundary) })) {
		return forwardState{}, ErrForwardDenied
	}
	return state, nil
}

// ValidateSuccessor checks that the candidate advances the exact reserved envelope.
// Error successors can be persisted even though they no longer authorize a request.
func (f *Forward) ValidateSuccessor(predecessor, successor []byte) error {
	before, err := f.open(predecessor)
	if err != nil {
		return err
	}
	after, err := f.decodeEnvelope(successor)
	if err != nil || after.Revision == 0 || after.Revision != before.Revision+1 ||
		after.Predecessor == nil || *after.Predecessor != sha256.Sum256(predecessor) {
		return ErrForwardDenied
	}
	return nil
}

func (f *Forward) save(predecessor []byte, state forwardState) ([]byte, error) {
	state.Revision++
	parent := sha256.Sum256(predecessor)
	state.Predecessor = &parent
	data, err := json.Marshal(state)
	if err != nil || len(data) > forwardMaxEnvelope || state.Revision == 0 {
		return nil, ErrForwardUnknown
	}
	return data, nil
}

// Authorize validates the original request target and derives its exact upstream GET.
// A request derived from a stale envelope must lose the storage compare-and-swap.
func (f *Forward) Authorize(envelope []byte, req ForwardRequest) (ForwardPermit, error) {
	if req.Method != http.MethodGet || req.AdmissionID != f.scope.AdmissionID || req.ObservationID != f.scope.ObservationID ||
		!forwardTime(req.StartedAt) || req.StartedAt.Before(f.scope.Cutoff) {
		return ForwardPermit{}, ErrForwardDenied
	}
	s, err := f.open(envelope)
	if err != nil {
		return ForwardPermit{}, err
	}
	path, query, ok := forwardTarget(req.Target)
	if !ok || !strings.HasPrefix(path, f.root+"/") {
		return ForwardPermit{}, ErrForwardDenied
	}
	p := f.route(&s, strings.TrimPrefix(path, f.root), query)
	if p.kind == 0 {
		return ForwardPermit{}, ErrForwardDenied
	}
	p.scope, p.version = f.identity, sha256.Sum256(envelope)
	p.target = f.root + p.target
	return p, nil
}

func (f *Forward) route(s *forwardState, path string, query url.Values) ForwardPermit {
	if s.FeedUnavailable && path != "/activity" && path != "/git/ref/heads/"+f.branch {
		return ForwardPermit{}
	}
	switch path {
	case "/activity":
		return f.activityRoute(s, query)
	case "/git/ref/heads/" + f.branch:
		if len(query) == 0 && s.Covered && s.LiveRefSHA == "" {
			return ForwardPermit{kind: forwardRef, target: path}
		}
	case fmt.Sprintf("/actions/workflows/%d/runs", f.scope.WorkflowID):
		if want := f.discoveryQuery(s); want != nil && equalForwardQuery(query, want) {
			return ForwardPermit{kind: forwardDiscovery, target: path + "?" + want.Encode()}
		}
	default:
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		if len(parts) < 3 || parts[0] != "actions" {
			break
		}
		id := forwardID(parts[2])
		if id == 0 {
			break
		}
		switch parts[1] {
		case "runs":
			return f.runRoute(s, parts, id, path, query)
		case "jobs":
			if len(parts) == 6 && parts[3] == "steps" && parts[5] == "logs" && len(query) == 0 && s.LiveRefSHA == "" {
				step := forwardID(parts[4])
				evidence := f.allowedStep(s)
				if evidence.kind != 0 && evidence.id == id && evidence.step == step {
					evidence.target = path
					return evidence
				}
			}
		case "artifacts":
			if len(parts) == 4 && parts[3] == "zip" && len(query) == 0 && s.LiveRefSHA == "" &&
				s.archiveAuthorized(s.Runs[f.selectedRun(s)]) && s.downloadable(id) {
				return ForwardPermit{kind: forwardZIP, id: id, target: path}
			}
		}
	}
	return ForwardPermit{}
}

func (f *Forward) runRoute(s *forwardState, parts []string, id int64, path string, query url.Values) ForwardPermit {
	run, seen := s.Runs[id]
	needsReplay := needsForwardJobsReplay(s, run)
	canClose := seen && s.ActivityClosed && s.FeedClosed && !s.ClosedRuns[id] &&
		(!needsReplay || s.ReplayJobs.complete())
	if len(parts) == 3 && len(query) == 0 && s.hasHint(id) &&
		((!seen && s.LiveRefSHA == "") || canClose) {
		return ForwardPermit{kind: forwardRun, id: id, target: path}
	}
	if !seen || s.LiveRefSHA != "" || id != f.selectedRun(s) ||
		f.scope.VerifiedCallerRevisions[run.Head] != f.scope.CallerBlob ||
		!(run.Status == "completed" || (activeForwardGrading(run.Status) && run.WorkflowSHA != "")) {
		return ForwardPermit{}
	}
	if len(parts) == 4 && parts[3] == "artifacts" && s.archiveAuthorized(run) {
		return numberedPermit(forwardInventory, id, 0, path, query, s.Inventory.next())
	}
	if len(parts) < 5 || parts[3] != "attempts" {
		return ForwardPermit{}
	}
	attempt := forwardID(parts[4])
	if len(parts) == 5 && len(query) == 0 && attempt > 0 && attempt == f.nextOriginAttempt(s, run) {
		return ForwardPermit{kind: forwardOrigin, id: id, attempt: attempt, target: path}
	}
	if len(parts) == 6 && parts[5] == "jobs" {
		switch {
		case attempt == run.Attempt && needsReplay:
			return numberedPermit(forwardJobsReplay, id, attempt, path, query, s.ReplayJobs.next())
		case attempt == run.Attempt:
			return numberedPermit(forwardJobs, id, attempt, path, query, s.Jobs.next())
		case s.Origin != nil && s.Origin.Attempt == attempt:
			return numberedPermit(forwardJobs, id, attempt, path, query, s.OriginJobs.next())
		}
	}
	return ForwardPermit{}
}

func needsForwardJobsReplay(s *forwardState, run forwardRunEvidence) bool {
	return s.Producer != nil && s.Producer.RunID == run.ID && activeForwardGrading(run.Status)
}

func (s *forwardState) archiveAuthorized(run forwardRunEvidence) bool {
	return s.Producer != nil && s.Producer.RunID == run.ID && !s.ArchiveRefused && s.ReplayJobs.Pages == 0 &&
		(run.Attempt == 1 || forwardTime(run.StartedAt))
}

func numberedPermit(kind forwardKind, id, attempt int64, path string, query url.Values, page int) ForwardPermit {
	if page == 0 || !equalForwardQuery(query, forwardPageQuery(page)) {
		return ForwardPermit{}
	}
	return ForwardPermit{kind: kind, id: id, attempt: attempt, page: page,
		target: path + "?per_page=100&page=" + strconv.Itoa(page)}
}

// Observe checks the authorized upstream response and returns its successor envelope.
// Persist a nonempty successor even on ErrForwardUnknown. A refused run,
// discovery or active roster replay seals scoring while preserving the independent activity checks.
// A stale or crossed permit returns ErrForwardDenied and no successor.
func (f *Forward) Observe(envelope []byte, p ForwardPermit, response ForwardResponse) ([]byte, ForwardResponse, error) {
	s, err := f.open(envelope)
	if err != nil || p.kind == 0 || p.scope != f.identity || p.version != sha256.Sum256(envelope) {
		return nil, ForwardResponse{}, ErrForwardDenied
	}
	safe, err := f.observe(&s, p, response)
	if err != nil {
		switch {
		case p.kind == forwardDiscovery || p.kind == forwardRun || p.kind == forwardJobsReplay:
			s.FeedUnavailable = true
		case (p.kind == forwardInventory || p.kind == forwardZIP) &&
			needsForwardJobsReplay(&s, s.Runs[f.selectedRun(&s)]):
			s.ArchiveRefused = true
		default:
			s.Unknown = true
		}
		data, _ := f.save(envelope, s)
		return data, ForwardResponse{}, err
	}
	data, err := f.save(envelope, s)
	if err != nil {
		return nil, ForwardResponse{}, err
	}
	return data, safe, nil
}

// RunDiscovery reports whether the permit belongs to the broker's typed run discovery.
func (p ForwardPermit) RunDiscovery() bool { return p.kind == forwardDiscovery }

// ResponseLimit is the maximum admitted body size for this authorized GET.
func (p ForwardPermit) ResponseLimit() int64 {
	switch p.kind {
	case forwardZIP:
		return forwardMaxZIP
	case forwardProducer, forwardPublisher:
		return forwardMaxLog
	default:
		return forwardMaxJSON
	}
}

func (f *Forward) observe(s *forwardState, p ForwardPermit, response ForwardResponse) (ForwardResponse, error) {
	if response.Status == http.StatusNotFound && p.kind == forwardRef && s.Activity[0].After == forwardZero {
		s.LiveRefSHA = forwardZero
		return ForwardResponse{Status: response.Status}, nil
	}
	if p.kind == forwardZIP && (response.Status == http.StatusNotFound || response.Status == http.StatusGone) {
		s.ZIPRead = true
		return ForwardResponse{Status: response.Status}, nil
	}
	if response.Status != http.StatusOK || len(response.Body) == 0 || int64(len(response.Body)) > p.ResponseLimit() ||
		len(forwardHeaderValues(response.Header, "Location")) > 0 {
		return ForwardResponse{}, ErrForwardUnknown
	}
	safe := ForwardResponse{Status: http.StatusOK, Header: make(http.Header), Body: response.Body}
	contentType := "application/json"
	var link string
	var ok bool
	switch p.kind {
	case forwardActivity:
		link, ok = f.observeActivity(s, response, &safe)
	case forwardRef:
		ok = f.observeRef(s, response.Body)
	case forwardRun, forwardOrigin:
		ok = f.observeRun(s, p, response.Body)
	case forwardJobs, forwardJobsReplay:
		link, ok = f.observeJobs(s, p, response, &safe)
	case forwardProducer, forwardPublisher:
		contentType = "text/plain"
		ok = f.observeBinding(s, p, response.Body)
	case forwardInventory:
		link, ok = f.observeInventory(s, p, response)
	case forwardZIP:
		contentType = "application/zip"
		digest := sha256.Sum256(response.Body)
		ok = s.downloadable(p.id) && fmt.Sprintf("%x", digest) == s.Producer.ZIPDigest
		s.ZIPRead = ok
	case forwardDiscovery:
		ok = f.observeDiscovery(s, response)
	}
	if !ok {
		return ForwardResponse{}, ErrForwardUnknown
	}
	safe.Header.Set("Content-Type", contentType)
	if link != "" {
		safe.Header.Set("Link", link)
	}
	return safe, nil
}
