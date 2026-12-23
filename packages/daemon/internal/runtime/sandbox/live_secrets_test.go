//go:build e2e

// The Stage 4a harness's agent-secrets checks: two role processes of one verified pod each enroll
// with the production broker at a distinct agent-generation slot and cannot cross-use grants; a
// copied projected token for another pod, an old pod UID, and a self-enrollment from inside a pod
// all fail; the daemon's revocation ends an old pod's access when the pod is gone. The harness
// plays the daemon's part exactly as supervise.Machine does: enroll on the hello's identity with
// its recorded PodUID and agent-generation slot, hand the id to the shim over the stream, revoke on
// Gone. The rig is live_test.go.
//
// secretsBlocked and shellJoin's real logic live in live_secrets_pure_test.go; secretsBlocked here
// is the thin e2e-tagged wrapper liveChecks' `blocked` field needs.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func secretsBlocked(r *liveRig) string {
	if r.secretsBlockReason != "" {
		return r.secretsBlockReason
	}
	return agentSecretsBlockReason(r.env.agentSecretsURL, r.env.agentSecretsAutoSHA, r.env.agentSecretsBin, r.env.agentSecretsTokenFile)
}

func (r *liveRig) ensureEnrolled(c *liveClaim) (string, error) {
	if e, ok := r.enrollments[c.token]; ok && e.incarnation == c.loc.Incarnation {
		return e.id, nil
	}
	regs := r.reg.registrations(c.token)
	if len(regs) == 0 {
		return "", fmt.Errorf("%s registered no hello", c.token)
	}
	return r.enroll(c, regs[len(regs)-1])
}

func agentSecretsSlot(c *liveClaim) string {
	return fmt.Sprintf("%s-g%d", supervise.Claim{Token: c.token, Role: c.role}.Slot(), c.loc.Sandbox.Generation)
}

func (r *liveRig) enroll(c *liveClaim, reg registration) (string, error) {
	if reg.identity == nil {
		return "", fmt.Errorf("the hello of %s at generation %d carried no agent-secrets identity", c.token, reg.gen)
	}
	if err := r.revoke(c); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	enrolled, err := r.secrets.Enroll(ctx, cipher.PodEnrollment{
		PodUID: c.loc.Sandbox.PodUID, Slot: agentSecretsSlot(c), Thumbprint: reg.identity.Thumbprint, PodToken: reg.identity.PodToken,
		Session: "s4a-" + string(c.token),
	})
	if err != nil {
		return "", fmt.Errorf("enroll %s (pod %s, slot %s): %w", c.token, short(c.loc.Sandbox.PodUID), agentSecretsSlot(c), err)
	}
	note("harness", "enrolled %s pod %s slot %s as %s (thumbprint %s)", c.token, short(c.loc.Sandbox.PodUID), agentSecretsSlot(c), enrolled.ID, reg.identity.Thumbprint)
	conn, ok := r.ln.Conn(c.token)
	if !ok {
		return "", fmt.Errorf("%s has no connection to hand the enrollment to", c.token)
	}
	if err := conn.AgentSecretsEnrollment(ctx, enrolled.ID); err != nil {
		return "", fmt.Errorf("hand %s its enrollment: %w", c.token, err)
	}
	r.enrollments[c.token] = liveEnrollment{id: enrolled.ID, incarnation: c.loc.Incarnation}
	return enrolled.ID, nil
}

func (r *liveRig) revoke(c *liveClaim) error {
	e, ok := r.enrollments[c.token]
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	if err := r.secrets.Revoke(ctx, e.id); err != nil {
		return err
	}
	note("harness", "revoked %s's enrollment %s (pod %s)", c.token, e.id, short(e.incarnation))
	delete(r.enrollments, c.token)
	return nil
}

func (r *liveRig) agentSecrets(c *liveClaim, args ...string) (stdout string, code int, stderr string, err error) {
	script := "/opt/legion/bin/agent-secrets " + shellJoin(args) + " 2>/tmp/agent-secrets.err; code=$?; printf '\\n---exit %d---\\n' $code; cat /tmp/agent-secrets.err"
	out, err := r.asAgent(c, script)
	if err != nil && !strings.Contains(out, "---exit ") {
		return "", -1, "", err
	}
	head, tail, _ := strings.Cut("\n"+out, "\n---exit ")
	codeText, rest, _ := strings.Cut(tail, "---\n")
	fmt.Sscanf(codeText, "%d", &code)
	return strings.TrimSpace(head), code, strings.TrimSpace(rest), nil
}

func (r *liveRig) checkSecretsTwoRolesEnrolled() error {
	root, worker := r.claim("root"), r.claim("worker")
	for _, c := range []*liveClaim{root, worker} {
		if err := r.ensureRunning(c); err != nil {
			return err
		}
	}
	ids := map[claim.Token]string{}
	for _, c := range []*liveClaim{root, worker} {
		id, err := r.ensureEnrolled(c)
		if err != nil {
			return err
		}
		ids[c.token] = id
		pod, err := r.getPod(SandboxName(c.token))
		if err != nil {
			return err
		}
		tokens := 0
		for _, v := range pod.Spec.Volumes {
			if v.Projected != nil {
				for _, s := range v.Projected.Sources {
					if s.ServiceAccountToken != nil && s.ServiceAccountToken.Audience == r.env.agentSecretsAudience {
						tokens++
						if len(v.Projected.Sources) != 1 {
							return fmt.Errorf("pod %s: the agent-secrets token shares its volume %s with %d other sources", pod.Name, v.Name, len(v.Projected.Sources)-1)
						}
					}
				}
			}
		}
		if tokens != 1 {
			return fmt.Errorf("pod %s carries %d agent-secrets tokens, want one", pod.Name, tokens)
		}
		mode, err := r.exec(c, "sh", "-c", "stat -c '%a %U' "+AgentSecretsKeyDir+"/key.pem && cat "+AgentSecretsKeyDir+"/enrollment")
		if err != nil {
			return err
		}
		lines := strings.Split(mode, "\n")
		if len(lines) != 2 || lines[0] != "600 legion" || lines[1] != id {
			return fmt.Errorf("pod %s key dir: %q, want a 0600 key owned by legion and enrollment %s", pod.Name, mode, id)
		}
		note("operator", "exec stat %s/key.pem: %s; enrollment file holds %s", AgentSecretsKeyDir, lines[0], id)
		self, code, stderr, err := r.agentSecrets(c, "self", "--json")
		if err != nil || code != 0 {
			return fmt.Errorf("agent-secrets self in %s: exit %d: %s (%v)", c.token, code, stderr, err)
		}
		var answer struct {
			EnrollmentID string `json:"enrollment_id"`
			Kind         string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(self), &answer); err != nil || answer.EnrollmentID != id || answer.Kind != "pod" {
			return fmt.Errorf("agent-secrets self in %s answered %q, want enrollment %s of kind pod", c.token, self, id)
		}
		note("runtime", "%s: agent-secrets self → %s (pod)", c.token, answer.EnrollmentID)
	}
	if ids[root.token] == ids[worker.token] {
		return fmt.Errorf("both role slots enrolled as %s", ids[root.token])
	}
	if root.loc.Sandbox.PodUID != worker.loc.Sandbox.PodUID {
		return fmt.Errorf("root and worker enrolled on different pod UIDs %s and %s, want one issue pod", root.loc.Sandbox.PodUID, worker.loc.Sandbox.PodUID)
	}
	return nil
}

func (r *liveRig) checkSecretsAutomaticGrant() error {
	root, worker := r.claim("root"), r.claim("worker")
	out, code, stderr, err := r.agentSecrets(root, "LEGION_E2E_AUTO", "--", "sh", "-c", `printf %s "$LEGION_E2E_AUTO" | sha256sum | cut -d' ' -f1`)
	if err != nil || code != 0 {
		return fmt.Errorf("agent-secrets LEGION_E2E_AUTO -- … in the root: exit %d: %s (%v)", code, stderr, err)
	}
	if out != r.env.agentSecretsAutoSHA {
		return fmt.Errorf("the root's command saw a value hashing to %s, want %s", out, r.env.agentSecretsAutoSHA)
	}
	note("runtime", "root: agent-secrets LEGION_E2E_AUTO -- sha256sum → %s (matches the operator's hash)", out[:12])
	rootGrant, _, _, err := r.agentSecrets(root, "request", "LEGION_E2E_AUTO", "--json")
	if err != nil {
		return err
	}
	workerGrant, code, stderr, err := r.agentSecrets(worker, "request", "LEGION_E2E_AUTO", "--json")
	if err != nil || code != 0 {
		return fmt.Errorf("the worker's request: exit %d: %s (%v)", code, stderr, err)
	}
	var a, b struct {
		State     string `json:"state"`
		RequestID string `json:"request_id"`
		GrantID   string `json:"grant_id"`
	}
	if err := errors.Join(json.Unmarshal([]byte(rootGrant), &a), json.Unmarshal([]byte(workerGrant), &b)); err != nil {
		return err
	}
	if a.State != "granted" || b.State != "granted" || a.GrantID == "" || a.GrantID == b.GrantID || a.RequestID == "" {
		return fmt.Errorf("root %+v, worker %+v: want two distinct automatic grants", a, b)
	}
	r.grants = map[claim.Token]string{root.token: a.GrantID, worker.token: b.GrantID}
	r.requests = map[claim.Token]string{root.token: a.RequestID, worker.token: b.RequestID}
	note("runtime", "root grant %s (request %s), worker grant %s", a.GrantID, a.RequestID, b.GrantID)
	return nil
}

func (r *liveRig) checkSecretsCrossPodNegative() error {
	root, worker := r.claim("root"), r.claim("worker")
	for _, attempt := range [][]string{{"status", r.requests[root.token]}, {"revoke", r.grants[root.token]}} {
		out, code, stderr, err := r.agentSecrets(worker, attempt...)
		if err != nil {
			return err
		}
		if code == 0 || !strings.Contains(stderr, "NOT_YOURS") {
			return fmt.Errorf("the worker's agent-secrets %s %s (the root's; root enrollment %s, worker enrollment %s): exit %d, stdout %q, stderr %q; want NOT_YOURS",
				attempt[0], attempt[1], r.enrollments[root.token].id, r.enrollments[worker.token].id, code, out, stderr)
		}
		note("runtime", "worker: agent-secrets %s <root's> → exit %d NOT_YOURS", attempt[0], code)
	}
	if out, code, stderr, err := r.agentSecrets(root, "LEGION_E2E_AUTO", "--", "sh", "-c", `printf %s "$LEGION_E2E_AUTO" | sha256sum | cut -d' ' -f1`); err != nil || code != 0 || out != r.env.agentSecretsAutoSHA {
		return fmt.Errorf("the root's grant no longer works after the worker's attempts: exit %d %s (%v)", code, stderr, err)
	}
	note("runtime", "root: its grant still works after the worker's attempts")
	rootID := r.enrollments[root.token].id
	script := fmt.Sprintf("mkdir -p /tmp/swapped && cp %s/key.pem /tmp/swapped/ && printf '%%s\\n' %s >/tmp/swapped/enrollment && AGENT_SECRETS_KEY_DIR=/tmp/swapped /opt/legion/bin/agent-secrets self 2>&1; echo \"---exit $?---\"", AgentSecretsKeyDir, rootID)
	out, err := r.asAgent(worker, script)
	if err != nil && !strings.Contains(out, "---exit ") {
		return err
	}
	if !strings.Contains(out, "PROOF_INVALID") || strings.Contains(out, "---exit 0---") {
		return fmt.Errorf("the worker's key with the root's enrollment id was accepted: %s", out)
	}
	note("runtime", "worker: own key + root's enrollment id → PROOF_INVALID")
	return nil
}

func (r *liveRig) checkSecretsCopiedTokenNegative() error {
	root, worker := r.claim("root"), r.claim("worker")
	rootRegs, workerRegs := r.reg.registrations(root.token), r.reg.registrations(worker.token)
	rootID, workerID := rootRegs[len(rootRegs)-1].identity, workerRegs[len(workerRegs)-1].identity
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	_, err := r.secrets.Enroll(ctx, cipher.PodEnrollment{
		PodUID: "another-pod-uid", Slot: agentSecretsSlot(worker), Thumbprint: workerID.Thumbprint, PodToken: rootID.PodToken, Session: "s4a-copied",
	})
	var api *cipher.APIError
	if !errors.As(err, &api) || api.Status != 403 || api.Code != "POD_IDENTITY_MISMATCH" {
		return fmt.Errorf("enrolling another pod uid with the root's token: %v, want 403 POD_IDENTITY_MISMATCH", err)
	}
	note("harness", "POST /v1/enrollments (another pod uid, root token) → 403 POD_IDENTITY_MISMATCH")
	return nil
}

func (r *liveRig) checkSecretsSelfEnrollNegative() error {
	root := r.claim("root")
	script := `mkdir -p /tmp/second && tp=$(/opt/legion/bin/agent-secrets keygen --out /tmp/second) && /opt/legion/bin/agent-secrets enroll --runtime-id "$POD_UID" --thumbprint "$tp" 2>&1; echo "---exit $?---"`
	out, err := r.asAgent(root, script)
	if err != nil && !strings.Contains(out, "---exit ") {
		return err
	}
	if strings.Contains(out, "---exit 0---") || !strings.Contains(out, "--helper is required") {
		return fmt.Errorf("a self-enrollment from inside the pod was not refused by the CLI boundary: %s", out)
	}
	self, code, _, err := r.agentSecrets(root, "self", "--json")
	if err != nil || code != 0 || !strings.Contains(self, r.enrollments[root.token].id) {
		return fmt.Errorf("after the attempt, agent-secrets self answered %q (exit %d): the pod's own enrollment must be unchanged", self, code)
	}
	note("runtime", "root: direct agent-secrets enroll refused before broker access; the pod's enrollment is unchanged")
	return nil
}

const anyoneApprover = "anyone"

func (r *liveRig) checkSecretsApprovalAsk() (rerr error) {
	worker := r.claim("worker")
	if err := r.ensureRunning(worker); err != nil {
		return err
	}
	if _, err := r.ensureEnrolled(worker); err != nil {
		return err
	}
	out, code, stderr, err := r.agentSecrets(worker, "request", "LEGION_E2E_APPROVAL", "--reason", "s4a approval probe", "--json")
	if err != nil || code != 75 {
		return fmt.Errorf("the worker's approval request: exit %d (want 75, pending): %s (%v)", code, stderr, err)
	}
	var pending struct {
		RequestID string  `json:"request_id"`
		State     string  `json:"state"`
		RecordID  *string `json:"record_id"`
		Approver  *string `json:"approver"`
	}
	if err := json.Unmarshal([]byte(out), &pending); err != nil || pending.State != "pending" || pending.RecordID == nil || *pending.RecordID == "" {
		return fmt.Errorf("pending request %q, want state pending with a non-empty record_id", out)
	}
	settledByCheck := false
	defer func() {
		if settledByCheck {
			return
		}
		out, code, stderr, err := r.agentSecrets(worker, "cancel", pending.RequestID)
		if err == nil && code == 0 {
			return
		}
		failed := fmt.Errorf("cancelling request %s on the way out: exit %d: %s%s (%v); the request is still pending until it expires", pending.RequestID, code, out, stderr, err)
		if rerr == nil {
			rerr = failed
			return
		}
		rerr = fmt.Errorf("%w (and %w)", rerr, failed)
	}()
	if pending.Approver == nil || *pending.Approver == "" {
		return fmt.Errorf("pending request %s names no approver; a pending human-tier request waits on one", pending.RequestID)
	}
	if *pending.Approver == anyoneApprover {
		return fmt.Errorf("request %s for LEGION_E2E_APPROVAL waits on %q: the secret reads as shared, so its card is on every signed-in person's page instead of its one owner's", pending.RequestID, *pending.Approver)
	}
	note("runtime", "worker: request LEGION_E2E_APPROVAL → pending, request %s, record %s, approver %s (not %q: one owner's page, not everyone's)", pending.RequestID, *pending.RecordID, *pending.Approver, anyoneApprover)
	if out, code, stderr, err := r.agentSecrets(worker, "cancel", pending.RequestID); err != nil || code != 0 {
		return fmt.Errorf("cancelling request %s: exit %d: %s%s (%v)", pending.RequestID, code, out, stderr, err)
	}
	settledByCheck = true
	out, code, stderr, err = r.agentSecrets(worker, "status", pending.RequestID, "--json")
	if err != nil || code != 0 {
		return fmt.Errorf("status %s after the cancel: exit %d %s (%v)", pending.RequestID, code, stderr, err)
	}
	var settled struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(out), &settled); err != nil || settled.State != "cancelled" {
		return fmt.Errorf("after the cancel, request %s reads %q, want state cancelled", pending.RequestID, out)
	}
	note("runtime", "worker: cancelled request %s; it reads cancelled, so the run leaves no pending card behind", pending.RequestID)
	return nil
}

func (r *liveRig) checkSecretsOldUIDAndRevocation() error {
	worker := r.claim("orphan")
	if err := r.ensureRunning(worker); err != nil {
		return err
	}
	oldDisk, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	current, err := r.ensureEnrolled(worker)
	if err != nil {
		return err
	}
	copied := filepath.Join(r.env.work, "worker-keydir-"+short(worker.loc.Incarnation))
	if err := os.MkdirAll(copied, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"key.pem", "enrollment"} {
		raw, err := r.exec(worker, "cat", AgentSecretsKeyDir+"/"+name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(copied, name), []byte(raw+"\n"), 0o600); err != nil {
			return err
		}
	}
	devbox := func() (string, int) {
		out, code := runAgentSecretsOnDevbox(r, copied, "self", "--json")
		return out, code
	}
	if out, code := devbox(); code != 0 || !strings.Contains(out, current) {
		return fmt.Errorf("the copied key directory did not work from the devbox before the pod delete (exit %d: %s); the check cannot show the revocation", code, out)
	}
	note("harness", "devbox: agent-secrets self with the orphan's copied key → its enrollment (the accepted boundary: the key is the pod)")
	oldUID, oldIncarnation := worker.loc.Sandbox.PodUID, worker.loc.Incarnation
	mark := r.obs.mark()
	if _, err := r.kubectl("delete", "pod", SandboxName(worker.token), "--wait=false"); err != nil {
		return err
	}
	gone, ok := r.obs.await(mark, liveGoneLimit, func(o runtime.Observation) bool {
		return o.Locator.Claim == worker.token && o.Locator.Incarnation == oldIncarnation && (o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess)
	})
	if !ok {
		return fmt.Errorf("no gone observation for %s (pod uid %s) within %s", worker.token, short(oldUID), liveGoneLimit)
	}
	note("runtime", "observed %s process %s in pod uid %s: %s", worker.token, short(oldIncarnation), short(oldUID), gone.Kind)
	if err := r.revoke(worker); err != nil {
		return err
	}
	if out, code := devbox(); code == 0 || !strings.Contains(out, "PROOF_INVALID") {
		return fmt.Errorf("the dead pod's key still works after revocation: exit %d: %s", code, out)
	}
	note("harness", "devbox: the same copied key after DELETE /v1/enrollments → PROOF_INVALID")
	worker.state = stateDead
	since := time.Now()
	loc, err := r.resume(worker, worker.session)
	if err != nil {
		return err
	}
	worker.state, worker.loc = stateRunning, &loc
	reg, err := r.awaitRunning(worker, since)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	_, err = r.secrets.Enroll(ctx, cipher.PodEnrollment{
		PodUID: oldUID, Slot: agentSecretsSlot(worker), Thumbprint: reg.identity.Thumbprint, PodToken: reg.identity.PodToken, Session: "s4a-old-uid",
	})
	var api *cipher.APIError
	if !errors.As(err, &api) || api.Status != 403 || api.Code != "POD_IDENTITY_MISMATCH" {
		return fmt.Errorf("enrolling the replacement pod's key under the old uid %s: %v, want 403 POD_IDENTITY_MISMATCH", short(oldUID), err)
	}
	note("harness", "POST /v1/enrollments (old pod uid %s, replacement pod token) → 403 POD_IDENTITY_MISMATCH", short(oldUID))
	if _, err := r.enroll(worker, reg); err != nil {
		return err
	}
	newDisk, err := r.assertPodOwnedDisk(worker)
	if err != nil {
		return err
	}
	if newDisk.uid == oldDisk.uid {
		return fmt.Errorf("the replacement pod's disk %s is the deleted pod's own uid %s: a pod's disk goes with the pod", newDisk.name, oldDisk.uid)
	}
	out, code, stderr, err := r.agentSecrets(worker, "LEGION_E2E_AUTO", "--", "sh", "-c", `printf %s "$LEGION_E2E_AUTO" | sha256sum | cut -d' ' -f1`)
	if err != nil || code != 0 || out != r.env.agentSecretsAutoSHA {
		return fmt.Errorf("the resumed worker (pod uid %s) could not use its new enrollment: exit %d %s %s (%v)", short(loc.Sandbox.PodUID), code, out, stderr, err)
	}
	note("runtime", "the resumed worker (pod uid %s), resumed from its recorded session %s, is enrolled anew and gets the automatic secret", short(loc.Sandbox.PodUID), worker.session)
	note("operator", "the disk %s is uid %s after the replacement, not the deleted pod's %s, and is owned by %s", newDisk.name, short(newDisk.uid), short(oldDisk.uid), newDisk.owner)
	return nil
}

func runAgentSecretsOnDevbox(r *liveRig, keyDir string, args ...string) (string, int) {
	cmd := exec.CommandContext(testwait.Context(r.t), r.env.agentSecretsBin, args...)
	cmd.Env = append(os.Environ(), "AGENT_SECRETS_URL="+r.env.agentSecretsURL, "AGENT_SECRETS_KEY_DIR="+keyDir)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		code = -1
	}
	return strings.TrimSpace(string(out)), code
}
