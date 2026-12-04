package record

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// GatewayClass reconciles the gateway-class mark (`legion.dev/gateway-class`) and its fencing
// counter annotation (`legion.dev/gateway-class-seq`) on one Sandbox pod template
// (dispatch://INFRA-7650).
//
// Exactly one target is set:
//   - Issue names a Dispatch issue key, of this project or of another project (an operator's spawn).
//   - Controller targets the project controller's Sandbox.
//   - Sandbox names a Kubernetes Sandbox resource of this project directly: an issue Sandbox that
//     maps to no key, or a repository-cache or image-probe Sandbox.
//
// SandboxUID, when set, pins the row to the Kubernetes uid of the Sandbox its writer read: a row
// queued by PutIssue carries no uid and its run pins the Sandbox it reads before any patch; a row
// queued by the boot scan, the launch's refusal callback or a follow-up carries the uid read, so a
// replacement Sandbox created later under the same name is never written by a stale row.
type GatewayClass struct {
	Issue      string `json:"issue,omitempty"`
	Controller bool   `json:"controller,omitempty"`
	Sandbox    string `json:"sandbox,omitempty"`
	SandboxUID string `json:"sandboxUid,omitempty"`
}

// OutboxKind returns OutboxKindGatewayClass.
func (GatewayClass) OutboxKind() OutboxKind { return OutboxKindGatewayClass }

// Validate reports an error when g does not name exactly one target, or carries leading or
// trailing whitespace in any identifier.
func (g GatewayClass) Validate() error {
	targets := 0
	if g.Issue != "" {
		targets++
	}
	if g.Controller {
		targets++
	}
	if g.Sandbox != "" {
		targets++
	}
	if targets == 0 {
		return fmt.Errorf("a gateway-class row requires one target: an issue key, the controller, or a Sandbox name")
	}
	if targets > 1 {
		return fmt.Errorf("a gateway-class row names more than one target (issue %q, controller %t, sandbox %q)", g.Issue, g.Controller, g.Sandbox)
	}
	if g.Issue != "" && strings.TrimSpace(g.Issue) != g.Issue {
		return fmt.Errorf("a gateway-class row's issue %q carries leading or trailing whitespace", g.Issue)
	}
	if g.Sandbox != "" && strings.TrimSpace(g.Sandbox) != g.Sandbox {
		return fmt.Errorf("a gateway-class row's sandbox %q carries leading or trailing whitespace", g.Sandbox)
	}
	if g.SandboxUID != "" && strings.TrimSpace(g.SandboxUID) != g.SandboxUID {
		return fmt.Errorf("a gateway-class row's sandboxUid %q carries leading or trailing whitespace", g.SandboxUID)
	}
	return nil
}

// GatewayClassKey is the outbox key (OutboxRow.Issue) of a gateway_class row for target under
// project, the daemon's bare Dispatch project key (D6 of dispatch://INFRA-7650): the issue key
// itself where target is an issue of project (claim.KeyOfProject, as pause.StopKey decides), and
// project otherwise — for the controller, for an issue of another project and for a Sandbox named
// by its name. The outbox runs only the rows whose key names its own project (dueRowsSQL's
// split_part scope), and projectRecords.Enqueue refuses any row keyed by another project's issue.
func GatewayClassKey(project string, target GatewayClass) string {
	if target.Issue != "" && claim.KeyOfProject(project, target.Issue) {
		return target.Issue
	}
	return project
}
