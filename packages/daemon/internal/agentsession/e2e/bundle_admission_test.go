package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestABundleSkillAppearsInTheFirstProviderRequest(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		const description = "Bundle-only skill index entry."
		r.mkdir("bundle/.claude-plugin")
		r.mkdir("bundle/skills/inspect")
		r.file("bundle/.claude-plugin/plugin.json", `{"name":"audit"}`)
		r.file("bundle/skills/inspect/SKILL.md", "---\nname: inspect\ndescription: "+description+"\n---\nInspect the input.\n")
		cfg := r.file("bundles.yaml", fmt.Sprintf("harness:\n  extensions:\n    bundles: [%q]\n", filepath.Join(r.dir, "bundle")))
		cfg, err := filepath.Rel(r.workDir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		r.gatewayArgs = append(r.gatewayArgs, "--config", cfg)
		if m == apart {
			r.driverArgs = append(r.driverArgs, "--config", cfg)
		}
		r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\nbundles: [audit]\nskills: ['audit:inspect']\n---\nA role that uses an installed bundle.\n")
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		end, err := c.prompt(sid, "e2e-definition-source", "").end(time.Minute)
		if err != nil {
			var refused *acp.RequestError
			if errors.As(err, &refused) {
				t.Fatalf("the first prompt with a bundle-only skill was refused: %+v, data=%+v", refused, refused.Data)
			}
			t.Fatalf("the first prompt with a bundle-only skill failed: %v", err)
		}
		if end.Code != string(event.CodeDone) {
			t.Fatalf("the first prompt ended %+v, want done", end)
		}
		requests := r.model.requests(t)
		if len(requests) != 1 || requests[0].Model != "mock-model" {
			t.Fatalf("first prompt requests = %+v, want one with mock-model", requests)
		}
		var request struct {
			System json.RawMessage `json:"system"`
		}
		if err := json.Unmarshal(requests[0].Request, &request); err != nil {
			t.Fatal(err)
		}
		system := string(request.System)
		if !strings.Contains(system, description) || !strings.Contains(system, "A role that uses an installed bundle.") {
			t.Fatalf("first provider system = %s, want role and installed bundle skill", system)
		}
		t.Logf("first provider model=%s system=%s", requests[0].Model, system)
	})
}

func TestBundleSkillAdmissionKeepsTheActorAndSizeChecks(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := startWithLargeBundleSkill(t, m, "bundle")
		owner := r.dial()
		peer := r.dialAs("peer")
		sid := r.session(owner)
		denied := func(rg *rig, c *client, target uuid.UUID, deliveryID, code, detail string) {
			t.Helper()
			before, err := rg.log.Head(rg.ctx, target)
			if err != nil || before.CheckpointSeq != 0 {
				t.Fatalf("need a cold session: %+v, %v", before, err)
			}
			wake := true
			_, err = c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
				SessionID: target.String(), DeliveryID: deliveryID, Wake: &wake,
				Prompt: []acp.ContentBlock{acp.TextBlock("short fixture prompt")},
			})
			var refusal *acp.RequestError
			if !errors.As(err, &refusal) {
				t.Fatalf("submit %q answered %v, want %s", deliveryID, err, code)
			}
			var data legionacp.ErrorData
			raw, decodeErr := json.Marshal(refusal.Data)
			if decodeErr == nil {
				decodeErr = json.Unmarshal(raw, &data)
			}
			if decodeErr != nil || data.Code != code || !strings.Contains(data.Detail, detail) {
				t.Fatalf("submit %q returned code %q and detail %q (%v), want %q containing %q", deliveryID, data.Code, data.Detail, decodeErr, code, detail)
			}
			after, err := rg.log.Head(rg.ctx, target)
			if err != nil || after.HeadSeq != before.HeadSeq || len(rg.model.requests(t)) != 0 {
				t.Fatalf("refused %q advanced the session from %d to %d or sent a provider request: %v", deliveryID, before.HeadSeq, after.HeadSeq, err)
			}
			t.Logf("submit %q refused as %s; no input or provider request", deliveryID, data.Code)
		}
		denied(r, peer, sid, "other-actor", legionacp.ErrForbidden, "may not")
		denied(r, owner, sid, "large-skill-index", legionacp.ErrPromptTooLarge, "largest window is 500")
		open := func(agent, cwd string) uuid.UUID {
			t.Helper()
			request := acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}}
			if err := request.Meta.Set(legionacp.KeyAgent, agent); err != nil {
				t.Fatal(err)
			}
			created, err := owner.conn.NewSession(owner.ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			return uuid.MustParse(string(created.SessionId))
		}
		denied(r, owner, open("disabled", r.workDir), "unselected-skill", legionacp.ErrInternal, `skill "audit:large" is in none of`)
		// A session's workspace must be its executor's workdir, so the bundle goes inside that
		// workdir in a second rig.
		inside := startWithLargeBundleSkill(t, m, "work/bundle")
		insideOwner := inside.dial()
		denied(inside, insideOwner, inside.session(insideOwner), "workspace-bundle", legionacp.ErrInternal, "inside workspace")
	})
}

// startWithLargeBundleSkill starts a rig whose harness configuration installs the audit bundle from
// dir, relative to the rig's root. The bundle's one skill is too large for mock/image-window.
func startWithLargeBundleSkill(t *testing.T, m mode, dir string) *rig {
	t.Helper()
	r := newRig(t, m)
	r.mkdir(dir + "/.claude-plugin")
	r.mkdir(dir + "/skills/large")
	r.file(dir+"/.claude-plugin/plugin.json", `{"name":"audit"}`)
	r.file(dir+"/skills/large/SKILL.md", "---\nname: large\ndescription: "+strings.Repeat("length probe ", 2000)+"\n---\nRead the input.\n")
	cfg := r.file("bundles.yaml", fmt.Sprintf("harness:\n  extensions:\n    bundles: [%q]\n", filepath.Join(r.dir, dir)))
	r.gatewayArgs = append(r.gatewayArgs, "--config", cfg)
	if m == apart {
		r.driverArgs = append(r.driverArgs, "--config", cfg)
	}
	r.file("agents/worker.md", "---\nname: worker\nmodel: mock/image-window\nbundles: [audit]\nskills: ['audit:large']\n---\nKeep prompt admission bounded.\n")
	r.file("agents/disabled.md", "---\nname: disabled\nmodel: mock/mock-model\nbundles: []\nskills: ['audit:large']\n---\nThis definition selected no bundles.\n")
	r.startAll()
	return r
}
