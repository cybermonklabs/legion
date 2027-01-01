//go:build e2e && composed_v87_plan_writer

package daemon

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

var obsoleteHoldsLoadedRevision string

type v87PrePlanIssue struct {
	Form       string      `json:"form"`
	Issue      string      `json:"issue"`
	Phase      phase.Phase `json:"phase"`
	Role       claim.Role  `json:"role"`
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Entry      int64       `json:"entry"`
	Task       string      `json:"entry_task"`
	Session    string      `json:"session"`
	Pull       int         `json:"pull"`
	Head       string      `json:"head"`
	Branch     string      `json:"branch"`
}

type v87PrePlan struct {
	Writer   string            `json:"writer"`
	Project  string            `json:"project"`
	Issues   []v87PrePlanIssue `json:"issues"`
	Complete bool              `json:"complete"`
}

const v87CopyReceiptWriter = "real-copy"

func readV87PrePlan(t *testing.T, dir string) v87PrePlan {
	t.Helper()
	var prior v87PrePlan
	raw, err := os.ReadFile(filepath.Join(dir, "v87-preplan-writer.json"))
	writer := "0031d91331fc7f175b75e08c1b4aee00248d3620"
	if project := os.Getenv("LEGION_E2E_COMPOSED_V87_COPY_PROJECT"); project != "" {
		writer = v87CopyReceiptWriter
	}
	if err != nil || json.Unmarshal(raw, &prior) != nil || !prior.Complete || prior.Project == "" ||
		prior.Writer != writer || len(prior.Issues) != 4 {
		t.Fatal("earlier writer chain requires the four observed issues from the pinned pre-plan writer or the real copy")
	}
	for _, f := range prior.Issues {
		project, number, ok := strings.Cut(f.Issue, "-")
		if !ok || project != prior.Project || number == "" || strings.Trim(number, "0123456789") != "" ||
			f.Claim == "" || f.Generation == 0 || f.Entry <= 0 || f.Task == "" || f.Session == "" || f.Pull == 0 || f.Branch == "" {
			t.Fatalf("pre-plan fixture %s has no exact issue, claim or entered run", f.Form)
		}
	}
	return prior
}

func openV87Writer(t *testing.T) (liveProof, *scratchDispatch, string) {
	t.Helper()
	nats, root := os.Getenv(liveNATSURLEnv), os.Getenv("LEGION_E2E_REPO_ROOT")
	dsn, dispatchDSN := os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON"), os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DISPATCH")
	dir := os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE")
	if nats == "" || root == "" || dsn == "" || dispatchDSN == "" || dir == "" {
		t.Fatal("v87 plan writer needs the isolated broker, archive, both transfer databases and evidence directory")
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: nats})
	board.stop()
	board.database = dispatchDSN
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = dsn
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	listener := httptest.NewServer(p.notices)
	t.Cleanup(listener.Close)
	p.cfg.EnvoyURL, p.js = listener.URL, workflowJetStream(t, nats)
	var err error
	if p.st, err = store.Open(t.Context(), dsn); err != nil {
		t.Fatalf("open the v87 plan writer's transfer store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the v87 plan writer's transfer store: %v", err)
	}
	return p, board, dir
}
