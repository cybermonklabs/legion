//go:build e2e

package daemon

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	swapPullInstallation    = "/installation/repositories"
	swapPullWorkflow        = "/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml"
	swapPullPushWorkflow    = "/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml"
	swapPullMissingWorkflow = `{"message":"Fixture omitted GET ` + swapPullWorkflow + `"}`
	swapPullAttribution     = "issue.pull_request_attribution_changed"
	swapPullStream          = "ENVOY_NOTIFICATIONS"
)

type swapPullGitHubRead struct {
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type swapPullGitHub struct {
	omit  string
	reads sync.Map
}

func (g *swapPullGitHub) serve(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	read := swapPullGitHubRead{Path: r.URL.Path, Status: http.StatusOK}
	switch read.Path {
	case swapPullInstallation:
		read.Body = `{"total_count":2,"repositories":[{"full_name":"` + composedSourceRepo + `"},{"full_name":"example-org/contributor"}]}`
	case swapPullWorkflow, swapPullPushWorkflow,
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml":
		_, file, _ := strings.Cut(read.Path, "/actions/workflows/")
		read.Body = fmt.Sprintf(`{"path":%q,"state":"active"}`, file)
	default:
		return false
	}
	if read.Path == g.omit {
		read.Status, read.Body = http.StatusNotFound, swapPullMissingWorkflow
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(read.Status)
	_, _ = io.WriteString(w, read.Body)
	g.reads.Store(read.Path, read)
	return true
}

type swapPullSnapshot struct {
	Status   int                     `json:"http_status"`
	Refusal  string                  `json:"refusal,omitempty"`
	Issue    string                  `json:"issue"`
	Project  string                  `json:"project"`
	Revision int64                   `json:"revision"`
	Pulls    []dispatch.WorkflowPull `json:"pull_requests"`
}

func observeSwapPullSnapshot(t *testing.T, f *composedOutside, issue string, takeFence ...<-chan struct{}) *atomic.Pointer[swapPullSnapshot] {
	t.Helper()
	target, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatal(err)
	}
	route := "/api/v2/issues/" + issue + "/workflow"
	var latest atomic.Pointer[swapPullSnapshot]
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
		},
		ModifyResponse: func(response *http.Response) error {
			req := response.Request
			if req.Method != http.MethodGet || req.URL.Path != route ||
				req.Header.Get(dispatch.DaemonContractHeader) == "" || !strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ") {
				return nil
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			switch coding := response.Header.Get("Content-Encoding"); coding {
			case "", "identity":
			case "gzip":
				decoded, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					return err
				}
				body, err = io.ReadAll(decoded)
				_ = decoded.Close()
				if err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported workflow response content encoding %q", coding)
			}
			read := swapPullSnapshot{Status: response.StatusCode}
			if response.StatusCode != http.StatusOK {
				read.Refusal = string(body)
			} else if err := json.Unmarshal(body, &read); err != nil {
				read.Refusal = err.Error()
			}
			latest.Store(&read)
			return nil
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(takeFence) != 0 && r.Method == http.MethodPost &&
			strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+issue+"/tasks/") &&
			strings.HasSuffix(r.URL.Path, "/take") && !strings.HasSuffix(r.URL.Path, "/@plan/take") {
			select {
			case <-r.Context().Done():
				return
			case <-takeFence[0]:
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.proxy.forward(server.URL)
	return &latest
}

type composedPullIntake struct {
	Attribution  scratchEvent     `json:"attribution"`
	Snapshot     swapPullSnapshot `json:"daemon_snapshot"`
	Sequence     uint64           `json:"stream_sequence"`
	Acknowledged uint64           `json:"ack_floor"`
}

func awaitComposedPullIntake(t *testing.T, f *composedOutside, pull composedPull, want dispatch.WorkflowPull, snapshots *atomic.Pointer[swapPullSnapshot], bound bool) composedPullIntake {
	t.Helper()
	stream, event, sequence := observeSwapPullAttribution(t, f, pull, want)
	t.Logf("Dispatch attributed %s#%d at %s in event %d (issue revision %d, stream sequence %d)",
		want.Repository, want.Number, want.Head, event.ID, event.Seq, sequence)
	durable := consumernames.DaemonConsumerName(f.home.cfg.Project, consumernames.DaemonDispatch)
	ctx := testwait.Context(t)
	consumer, err := stream.Consumer(ctx, durable)
	if err != nil {
		t.Fatalf("read the source daemon's Dispatch consumer %s: %v", durable, err)
	}
	var read swapPullSnapshot
	var observation jetstream.ConsumerInfo
	seen := testwait.Holds(time.Minute, testwait.Poll, func() bool {
		info, err := consumer.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		observation = *info
		if observed := snapshots.Load(); observed != nil {
			read = *observed
		}
		if info.AckFloor.Stream < sequence || read.Status != http.StatusOK || read.Refusal != "" ||
			read.Issue != pull.issue || read.Project != f.home.cfg.Project || read.Revision < event.Seq {
			return false
		}
		if !bound {
			return len(read.Pulls) == 0
		}
		return slices.ContainsFunc(read.Pulls, func(observed dispatch.WorkflowPull) bool {
			return observed.Repository == want.Repository && observed.RepositoryID == want.RepositoryID &&
				observed.PullID == want.PullID && observed.Number == want.Number && observed.Head == want.Head &&
				observed.State == want.State && observed.Base == want.Base
		})
	})
	intake := composedPullIntake{Attribution: event, Snapshot: read, Sequence: sequence, Acknowledged: observation.AckFloor.Stream}
	label := "-source-pull-intake.json"
	if !bound {
		label = "-source-pull-intake-before-binding.json"
	}
	composedCapture(t, f.name+label, intake)
	if !seen {
		t.Fatalf("the source daemon did not acknowledge and read Dispatch event %d (revision %d, sequence %d) with the expected pull binding (%t). Snapshot %+v; filter %q %v; delivered %+v; acknowledged %+v",
			event.ID, event.Seq, sequence, bound, read, observation.Config.FilterSubject, observation.Config.FilterSubjects, observation.Delivered, observation.AckFloor)
	}
	t.Logf("source daemon read revision %d and acknowledged event %d through stream sequence %d", read.Revision, event.ID, intake.Acknowledged)
	return intake
}

func swapPullIdentity(t *testing.T, pull composedPull) dispatch.WorkflowPull {
	t.Helper()
	base, _ := pull.object["base"].(map[string]any)
	repo, _ := base["repo"].(map[string]any)
	head, _ := pull.object["head"].(map[string]any)
	repository, _ := repo["full_name"].(string)
	repositoryID, _ := repo["id"].(float64)
	pullID, _ := pull.object["id"].(float64)
	if repository != composedSourceRepo || repositoryID != 81 || pull.number < 1 || pullID != float64(810000+pull.number) ||
		head["sha"] != pull.head || head["ref"] != pull.branch || base["ref"] != pull.base {
		t.Fatalf("the opened GitHub pull did not carry the expected repository and commit: %+v", pull.object)
	}
	return dispatch.WorkflowPull{Repository: repository, RepositoryID: int64(repositoryID), PullID: int64(pullID),
		Number: pull.number, Head: pull.head, Base: pull.base, State: "open"}
}

func observeSwapPullAttribution(t *testing.T, f *composedOutside, pull composedPull, want dispatch.WorkflowPull) (jetstream.Stream, scratchEvent, uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(testnats.Connect(t, f.board.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, swapPullStream)
	if err != nil {
		t.Fatal(err)
	}
	providerSubject := fmt.Sprintf("notifications.github.example-org.source.pr.%d", pull.number)
	provider := testwait.Until(t, "the listener's opened pull on "+providerSubject, func() (*jetstream.RawStreamMsg, bool) {
		message, err := stream.GetLastMsgForSubject(ctx, providerSubject)
		return message, err == nil
	})
	var envelope struct {
		Source  string `json:"source"`
		Payload string `json:"payload"`
	}
	var raw map[string]string
	if err := json.Unmarshal(provider.Data, &envelope); err != nil || envelope.Source != "github" ||
		json.Unmarshal([]byte(envelope.Payload), &raw) != nil || raw["action"] != "opened" || raw["repo"] != want.Repository ||
		raw["number"] != strconv.Itoa(want.Number) || raw["head_sha"] != want.Head ||
		raw["pull_repository_id"] != strconv.FormatInt(want.RepositoryID, 10) || raw["pull_request_id"] != strconv.FormatInt(want.PullID, 10) {
		t.Fatalf("the listener published the wrong opened pull on %s: %s", providerSubject, provider.Data)
	}
	composedCapture(t, f.name+"-opened-listener-envelope.json", envelope)
	subject := "notifications.dispatch.issue." + pull.issue + "." + swapPullAttribution
	message := testwait.Until(t, "the Dispatch attribution on "+subject, func() (*jetstream.RawStreamMsg, bool) {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		return message, err == nil
	})
	var event scratchEvent
	var attribution struct {
		Repo   string  `json:"repo"`
		Number int     `json:"number"`
		From   *string `json:"from"`
		To     string  `json:"to"`
		Source string  `json:"source"`
		Reason string  `json:"reason"`
	}
	if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.Source != "dispatch" ||
		json.Unmarshal([]byte(envelope.Payload), &event) != nil || event.Type != swapPullAttribution ||
		event.ID <= 0 || event.Seq <= 0 || event.Actor != (scratchActor{Kind: "system", ID: "delivery-attribution"}) ||
		json.Unmarshal(event.Payload, &attribution) != nil || attribution.Repo != want.Repository || attribution.Number != want.Number ||
		attribution.From != nil || attribution.To != pull.issue || attribution.Source == "" || attribution.Reason == "" {
		t.Fatalf("Dispatch published the wrong pull attribution on %s: %s", subject, message.Data)
	}
	events := scratchEventsOf(t, f.board.base, pull.issue)
	if !slices.ContainsFunc(events, func(recorded scratchEvent) bool {
		return recorded.ID == event.ID && recorded.Seq == event.Seq && recorded.Type == event.Type && recorded.Actor == event.Actor
	}) {
		t.Fatalf("Dispatch did not read back attribution event %d at revision %d for %s", event.ID, event.Seq, pull.issue)
	}
	return stream, event, message.Sequence
}
