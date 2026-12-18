package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// labelStand is GitHub's issue labels as the airlock proxy carries a call to them: GET
// /repos/{repo} answers 200, POST .../issues/{n}/labels adds, DELETE .../labels/{name} removes or
// answers 404, each answering the issue's labels after it, to a token of GITHUB_MERGE_WINDOW_LABEL
// alone, and 401 to any other token. It records the profile of each write's token.
type labelStand struct {
	rig    *accountsessiontest.Rig
	mu     sync.Mutex
	labels map[string][]string
	writes []string
}

func (s *labelStand) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	profile := s.rig.TokenProfile(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	if profile != brokertokens.GITHUB_MERGE_WINDOW_LABEL {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(req.URL.EscapedPath(), "/repos/")
	issue, rest, labelled := strings.Cut(path, "/labels")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case req.Method == http.MethodGet && !labelled:
		_ = json.NewEncoder(w).Encode(map[string]string{"full_name": path})
		return
	case req.Method == http.MethodPost && labelled && rest == "":
		var body struct {
			Labels []string `json:"labels"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, label := range body.Labels {
			if !slices.Contains(s.labels[issue], label) {
				s.labels[issue] = append(s.labels[issue], label)
			}
		}
	case req.Method == http.MethodDelete && labelled && rest == "/merge-window:held":
		at := slices.Index(s.labels[issue], mergewindow.HeldLabel)
		if at < 0 {
			http.Error(w, `{"message":"Label does not exist"}`, http.StatusNotFound)
			return
		}
		s.labels[issue] = slices.Delete(s.labels[issue], at, at+1)
	default:
		http.Error(w, "unexpected "+req.Method+" "+req.URL.Path, http.StatusBadRequest)
		return
	}
	s.writes = append(s.writes, req.Method+" "+issue)
	answer := make([]map[string]string, len(s.labels[issue]))
	for i, label := range s.labels[issue] {
		answer[i] = map[string]string{"name": label}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func labelRig(t *testing.T) (*accountsessiontest.Rig, *labelStand, brokertokens.Config) {
	t.Helper()
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	stand := &labelStand{rig: rig, labels: map[string][]string{"acme/widgets/issues/7": {"priority"}}}
	rig.Upstream("api.github.test", stand)
	return rig, stand, brokertokens.Config{BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, IAMCredentialsURL: rig.IAMURL}
}

// The window's label writer adds and removes merge-window:held through the airlock proxy with the
// token of GITHUB_MERGE_WINDOW_LABEL, answers the labels GitHub holds after each write, and answers
// a removal of a label the pull request does not hold as mergewindow.ErrHeldLabelAbsent.
func TestMergeWindowLabelsWriteThroughTheLabelProfile(t *testing.T) {
	// Not parallel: accountsessiontest.NewRig points the metadata host at its stand with t.Setenv.
	_, stand, broker := labelRig(t)
	labels, err := newMergeWindowLabels(t.Context(), broker, "https://api.github.test", []string{"acme/widgets"})
	if err != nil {
		t.Fatalf("the label writer of a gated window: %v", err)
	}
	added, err := labels.AddHeld(t.Context(), "acme/widgets", 7)
	if err != nil || !slices.Equal(added, []string{"priority", mergewindow.HeldLabel}) {
		t.Fatalf("AddHeld = %v, %v; want [priority %s]", added, err, mergewindow.HeldLabel)
	}
	removed, err := labels.RemoveHeld(t.Context(), "acme/widgets", 7)
	if err != nil || !slices.Equal(removed, []string{"priority"}) {
		t.Fatalf("RemoveHeld = %v, %v; want [priority]", removed, err)
	}
	if _, err := labels.RemoveHeld(t.Context(), "acme/widgets", 7); !errors.Is(err, mergewindow.ErrHeldLabelAbsent) {
		t.Fatalf("RemoveHeld of a label the pull request does not hold = %v; want ErrHeldLabelAbsent", err)
	}
	stand.mu.Lock()
	defer stand.mu.Unlock()
	if want := []string{"POST acme/widgets/issues/7", "DELETE acme/widgets/issues/7"}; !slices.Equal(stand.writes, want) {
		t.Fatalf("GitHub took the writes %v; want %v", stand.writes, want)
	}
}

// A gated window needs the profile served: a deployment with no broker, and a broker that refuses
// GITHUB_MERGE_WINDOW_LABEL, stop the start naming what is missing; a broker that serves it does
// not.
func TestMergeWindowLabelsNeedTheLabelProfileAtStart(t *testing.T) {
	// Not parallel: accountsessiontest.NewRig points the metadata host at its stand with t.Setenv.
	if _, err := newMergeWindowLabels(t.Context(), brokertokens.Config{}, "https://api.github.test", []string{"acme/widgets"}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_BROKER_URL") {
		t.Fatalf("a gate with no broker = %v; want a refusal naming DISPATCH_BROKER_URL", err)
	}
	rig, _, broker := labelRig(t)
	rig.Refuse(brokertokens.GITHUB_MERGE_WINDOW_LABEL, "requester-not-listed")
	if _, err := newMergeWindowLabels(t.Context(), broker, "https://api.github.test", []string{"acme/widgets"}); err == nil ||
		!strings.Contains(err.Error(), brokertokens.GITHUB_MERGE_WINDOW_LABEL) || !strings.Contains(err.Error(), "requester-not-listed") {
		t.Fatalf("a gate whose profile the broker refuses = %v; want a refusal naming %s and the broker's reason", err, brokertokens.GITHUB_MERGE_WINDOW_LABEL)
	}
}
