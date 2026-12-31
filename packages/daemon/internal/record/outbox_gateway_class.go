package record

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

type GatewayClass struct {
	Issue      string `json:"issue,omitempty"`
	Controller bool   `json:"controller,omitempty"`
	Sandbox    string `json:"sandbox,omitempty"`
	SandboxUID string `json:"sandboxUid,omitempty"`
}

func (GatewayClass) OutboxKind() OutboxKind { return OutboxKindGatewayClass }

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

func GatewayClassKey(project string, target GatewayClass) string {
	if target.Issue != "" && claim.KeyOfProject(project, target.Issue) {
		return target.Issue
	}
	return project
}
