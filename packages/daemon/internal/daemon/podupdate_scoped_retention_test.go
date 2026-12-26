package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestScopedPodUpdateReportsVolumeRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size string
		gone bool
	}{
		{name: "compatible", size: "1Gi"},
		{name: "destroyed", size: "2Gi", gone: true},
		{name: "blocked", size: "2Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := readyWorker(claim.RoleArchitect)
			role.state, role.inPod = supervise.StateLaunching, false
			role.round, role.reasons = podUpdateRound, podUpdateDrift
			rig := newPodUpdateRig(t, role)
			token := rig.tokens[role.role]
			stored, found, err := rig.st.ReadClaim(rig.ctx, token)
			if err != nil || !found {
				t.Fatalf("read persisted claim %s: found=%t, err=%v", token, found, err)
			}
			if stored.UpdateRound != podUpdateRound || stored.UpdateOpenedAt == nil || stored.UpdateTaskedAt == nil || stored.UpdateSignalledAt != nil {
				t.Fatalf("fixture must hold an unanswered persisted round: round=%s, opened=%v, asked=%v, answered=%v",
					stored.UpdateRound, stored.UpdateOpenedAt, stored.UpdateTaskedAt, stored.UpdateSignalledAt)
			}
			rig.s.cfg.CodexIssues = []string{podUpdateIssue}
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := rig.records.MarkProcessed(ctx, tx, codexAdmissionSource(rig.s.cfg.Project), podUpdateIssue)
				return err
			}); err != nil {
				t.Fatalf("seed the recorded scoped admission: %v", err)
			}
			policy, err := readCodexIssuePolicy(rig.ctx, rig.s.cfg, rig.pool)
			if err != nil {
				t.Fatal(err)
			}
			rig.s.plan.codexIssues = policy

			name := sandbox.SandboxName(token)
			object := keptIssueSandbox(name, "sandbox-with-retained-volume", podUpdateIssue, podUpdateIssue, "Running")
			object["metadata"].(map[string]any)["creationTimestamp"] = stored.UpdateOpenedAt.Add(-time.Minute).Format(time.RFC3339)
			templates := object["spec"].(map[string]any)["volumeClaimTemplates"].([]any)
			labels := templates[0].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
			labels["legion.dev/scoped-issue-volume"] = "true"
			cluster := newIssueSandboxAPI(object)
			originalDisk := cluster.diskID(name)
			if originalDisk == "" || !cluster.disk(name) {
				t.Fatal("fixture did not hold the original retained disk")
			}
			if tc.gone {
				cluster.deleteEverySandbox()
				if cluster.sandbox(name) != nil || cluster.disk(name) {
					t.Fatal("destroyed control still holds its Sandbox or disk")
				}
			}
			opts := issueSandboxOptions(t, rig.st, rig.log)
			opts.IssueVolume = resource.MustParse(tc.size)
			opts.Sandbox = sandbox.SandboxConfig{
				Type: sandbox.SandboxMicroVM,
				MicroVM: &sandbox.MicroVM{
					ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo",
					RuntimeClass: "microvm", DefaultMemory: 256,
				},
			}
			rt, err := sandbox.New(t.Context(), sandboxRESTConfig(cluster.serve(t)), opts)
			if err != nil {
				t.Fatal(err)
			}
			if pod, read := rt.IssuePod(podUpdateIssue); !read || pod != "" {
				t.Fatalf("fixture issue pod: uid=%q, read=%t, want a confirmed missing pod", pod, read)
			}
			rig.s.runtime = rt
			rig.tick()
			cluster.requireServed(t)
			if tc.gone {
				if cluster.disk(name) {
					t.Fatal("the sweep created a disk in the destroyed control")
				}
			} else if !cluster.disk(name) || cluster.diskID(name) != originalDisk || cluster.pod(name) {
				t.Fatal("the sweep changed the retained disk or created a pod")
			}

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("update sweep queued %d issue messages, want one about the gone pod: %q\n%s", len(messages), messages, rig.logs.String())
			}
			message := messages[0]
			if !strings.Contains(message, podUpdateRound) || !strings.Contains(message, string(token)) {
				t.Fatalf("update report does not name the round and its unanswered claim: %s", message)
			}
			switch tc.name {
			case "compatible":
				if !strings.Contains(message, podUpdateKeptVolumeStays) {
					t.Errorf("compatible retained disk: want the existing reuse report, got %s", message)
				}
			case "destroyed":
				if !strings.Contains(message, podUpdateDiskLost) {
					t.Errorf("destroyed disk: want the existing loss report, got %s", message)
				}
			case "blocked":
				text := strings.ToLower(message)
				if !strings.Contains(text, "blocked") || !strings.Contains(text, "volume") || !strings.Contains(text, "size") ||
					strings.Contains(text, "is lost") || strings.Contains(text, "went with the pod") ||
					strings.Contains(text, "mounts the volume") || strings.Contains(text, "daemon starts each role again") {
					t.Errorf("retained disk %s with incompatible size: want a blocked recovery report for the volume, got %s", originalDisk, message)
				}
				if lines := loggedLines(t, rig.logs.String(), podWentLostLine); len(lines) != 0 {
					t.Errorf("the daemon logged lost work for retained disk %s: %+v", originalDisk, lines)
				}
			}
		})
	}
}
