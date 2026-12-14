package daemon

//ci:reads packages/contracts/fixtures/dispatch-privacy-confirm/*.json TestTheDaemonConfirmsWithTheClosingStateItRead serves every actual router confirmation capture
//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json the confirmation loop reads actual router privacy captures

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheDaemonConfirmsWithTheClosingStateItRead(t *testing.T) {
	t.Parallel()
	expected := map[string]struct{ returning, stale, refused bool }{
		"accepted.json": {}, "stale.json": {stale: true}, "refused.json": {refused: true},
		"return-accepted.json": {returning: true}, "return-stale.json": {returning: true, stale: true},
	}
	dir := filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-privacy-confirm")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		row, ok := expected[file.Name()]
		if !ok {
			t.Errorf("actual confirmation capture %s has no consumer row", file.Name())
			continue
		}
		seen[file.Name()] = true
		t.Run(file.Name(), func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var captured privacyCapturedAnswer
			if err := json.Unmarshal(body, &captured); err != nil {
				t.Fatal(err)
			}
			state := privacyFixture(t, "closing")
			if row.returning {
				state = privacyFixture(t, "returned")
			}
			var p dispatch.Privacy
			if err := json.Unmarshal(state.Body, &p); err != nil {
				t.Fatal(err)
			}
			stamp := p.ClosingSince
			if row.returning {
				stamp = p.PublicSince
			}
			if stamp == nil {
				t.Fatal("captured state has no transition epoch")
			}
			var gets, puts atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer own-daemon" {
					t.Error("the daemon used another credential")
				}
				if r.Method == http.MethodGet {
					n := gets.Add(1)
					if row.stale && n > 1 {
						privacyFixture(t, "public").serve(w)
					} else {
						state.serve(w)
					}
					return
				}
				want := "/api/v2/projects/" + p.Project + "/privacy/confirmations/daemon"
				key := "closing_since"
				if row.returning {
					want = "/api/v2/projects/" + p.Project + "/privacy/return-confirmations/daemon"
					key = "public_since"
				}
				if r.Method != http.MethodPut || r.URL.Path != want {
					t.Errorf("confirmation = %s %s, want PUT %s", r.Method, r.URL.Path, want)
				}
				var input map[string]time.Time
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input) != 1 || !input[key].Equal(*stamp) {
					t.Errorf("confirmation did not carry exactly its read epoch: %v, %v", input, err)
				}
				puts.Add(1)
				captured.serve(w)
			}))
			defer server.Close()
			client := dispatch.New(server.URL, dispatch.BearerTransport("own-daemon", server.Client().Transport))
			gate := privacy.New(p.Project, client, privacy.Options{})
			gate.Refresh(context.Background())
			stampNow := time.Now().UTC()
			rig := newTransitionRig(t, dispatch.PrivacyClosing, &stampNow, false)
			round := newPodUpdateRig(t)
			round.s.runtime = rig.runtime
			round.s.cfg.Project, round.s.cfg.DispatchTokenBroker = p.Project, true
			var logged testlog.Buffer
			round.s.log = slog.New(slog.NewJSONHandler(&logged, nil))
			ctx, cancel := context.WithCancel(rig.ctx)
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); round.s.privacyReads(ctx, gate, client) }()
			testwait.Eventually(t, "the captured confirmation response to be consumed", func() bool { return puts.Load() == 1 })
			if row.stale {
				testwait.Eventually(t, "a stale confirmation to cause a new privacy read", func() bool { return gets.Load() >= 2 })
			} else if row.refused {
				testwait.Eventually(t, "an identifier-only authorized refusal diagnostic", func() bool { return strings.Contains(logged.String(), captured.Code) })
				gate.Refresh(ctx)
				testwait.Eventually(t, "a refused confirmation to retry on the next read", func() bool { return puts.Load() == 2 })
			} else {
				gate.Refresh(ctx)
			}
			cancel()
			testwait.Receive(t, "the confirmation loop to stop", done)
			want := int64(1)
			if row.refused {
				want = 2
			}
			if puts.Load() != want {
				t.Fatalf("confirmation attempts = %d, want %d", puts.Load(), want)
			}
		})
	}
	for name := range expected {
		if !seen[name] {
			t.Errorf("required actual confirmation capture %s is missing", name)
		}
	}
}
