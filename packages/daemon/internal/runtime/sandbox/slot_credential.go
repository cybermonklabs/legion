package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	_ runtime.SlotCredentials      = (*Runtime)(nil)
	_ runtime.SlotCredentialChecks = (*Runtime)(nil)
)

// WriteSlotCredential satisfies runtime.SlotCredentials: the one-slot write of the refresh
// (refreshSlotCredential, writeSlotCredential) of the slot of token in its issue's live pod, for
// the App of the role the refresh judges for it (slotAppRole over the stored claims, read alone
// for the write, then effectiveSlotApp, which reads the runtime's ActsAs), judged on each read of
// the slot's Secret, so a step or a retro of the owner that began or ended since the read makes
// the write a conflict judged again, and minted on the issue the slot's Secret records, so a role
// a plan defines holds the App of its type. The Secret is rewritten only where it does not hold
// that render already. While a launch into the slot is in flight (markSlotLaunch), or another
// refresh of the slot commits, the write is refused, as a refresh's is (refreshUpdate): the
// launch's start waits for the very token the launch wrote, so no other write may change it until
// the start ends. The write then waits for the end of that launch or commit, never for a clock,
// and is made again on a fresh read of the pod and of the stored claims, for the App judged then.
// Where ctx ends first it answers runtime.ErrSlotCredentialPending, a wait, and writes nothing. It
// holds no lock and no transaction while it waits, so the launch it waits for needs nothing of
// it. A runtime with no bundle source wrote no slot any gh files, and an issue with no live pod has
// no slot to write: the claim's next launch writes the App runtime.SlotRole answers then, judged
// the same way.
func (r *Runtime) WriteSlotCredential(ctx context.Context, token claim.Token) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	slot, ok := token.Slot()
	if !ok {
		return fmt.Errorf("%s names no slot", token)
	}
	for {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
		}
		pod, uid, err := r.slotPod(token)
		if err != nil {
			return err
		}
		if pod == nil {
			return nil
		}
		repo, _ := fetchRepository(pod)
		_, blocked, err := r.refreshSlotCredential(ctx, pod, uid, slot, nil, repo, nil, true)
		if blocked != nil {
			select {
			case <-blocked:
				continue
			case <-ctx.Done():
				return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, ctx.Err())
			}
		}
		if !errors.Is(err, errSlotLaunching) {
			return err
		}
	}
}

// SlotHoldsCredential satisfies runtime.SlotCredentials: it renders what the slot of token holds
// once it is written for role (slotBundle, which writes nothing) and asks the slot's launcher,
// once, whether the slot's gh files hold that token now (shimwire.LauncherCredentialCheck). It
// answers nil once they do; runtime.ErrSlotCredentialPending, a wait, while the Secret or the
// files hold another credential, the issue has no live pod, no launcher of the slot is connected
// from it, or the ask reaches no answer: the launcher's connection closes before it answers, as the
// launchers of a pod being replaced close theirs, or no answer comes within apiTimeout or ctx; and
// runtime.ErrAwaitsPodUpdate where the slot's launcher said in its hello it answers no check, a
// launcher of an image before the check, which the pod's update round replaces (the daemon's
// ownerCheckDrift opens it for the act that waits). A launcher that answers with Error, or with
// another frame, is a failure of the read, and so are a read of the Sandbox, of the Secret or of
// the render that fails, and a Secret the Sandbox does not own. A slot whose gh acts as nobody,
// and a runtime with no bundle source, hold nothing to wait for.
func (r *Runtime) SlotHoldsCredential(ctx context.Context, token claim.Token, role claim.Role) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	pod, uid, err := r.slotPod(token)
	if err != nil {
		return err
	}
	if pod == nil {
		return fmt.Errorf("%s has no live pod whose slot of %s can be read: %w", SandboxName(token), token, runtime.ErrSlotCredentialPending)
	}
	session := r.launchers.credentialChecker(token, string(pod.UID))
	if session == nil {
		return fmt.Errorf("no launcher of %s is connected from the pod %s: %w", token, pod.UID, runtime.ErrSlotCredentialPending)
	}
	return r.slotHoldsCredential(ctx, token, role, pod, uid, session)
}

// slotHoldsCredential is SlotHoldsCredential's read of the slot of token in pod, owned by the
// Sandbox uid, through session, the slot's connected launcher.
func (r *Runtime) slotHoldsCredential(ctx context.Context, token claim.Token, role claim.Role, pod *corev1.Pod, uid types.UID, session *launcherSession) error {
	if !session.credentialCheck {
		return fmt.Errorf("the launcher of %s in the pod %s cannot say what its slot's gh files hold: %w", token, pod.UID, runtime.ErrAwaitsPodUpdate)
	}
	slot, ok := token.Slot()
	if !ok {
		return fmt.Errorf("read the slot of %s: the token names no slot", token)
	}
	launcher := launcherOf(slot)
	reading, cancel := call(ctx)
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(reading, roleSecretName(pod.Name, launcher), metav1.GetOptions{})
	cancel()
	if err != nil {
		return fmt.Errorf("read the slot of %s: %w", token, err)
	}
	if !ownedBySandbox(secret.OwnerReferences, uid) {
		return errSecretNotOwned
	}
	repo, _ := fetchRepository(pod)
	_, served, err := r.slotBundle(ctx, pod, slot, secret, role, repo, r.newGitHubBundles())
	if err != nil {
		return fmt.Errorf("render the slot of %s for %s: %w", token, role, err)
	}
	owner := string(secret.Data[GitHubDefaultKey])
	if owner == "" {
		return nil
	}
	want := served[owner]
	wantToken, err := ghconfig.TokenFromHosts([]byte(want.Hosts))
	if err != nil {
		return fmt.Errorf("render the slot of %s for %s: %w", token, role, err)
	}
	if held, _ := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); held != wantToken {
		return fmt.Errorf("the Secret of the slot of %s does not hold %s's credential yet: %w", token, role, runtime.ErrSlotCredentialPending)
	}
	check := shimwire.LauncherCredentialCheck{ID: "credential-check-" + rand.Text(), HostsFile: owner + "/" + ghconfig.HostsFile,
		TokenDigest: shimwire.GitHubTokenDigest(wantToken)}
	asking, cancel := call(ctx)
	answer, _, err := r.launchers.requestSession(asking, session, check, check.ID)
	cancel()
	if err != nil {
		return fmt.Errorf("ask the launcher of %s what its slot's gh files hold: %w: %w", token, err, runtime.ErrSlotCredentialPending)
	}
	result, ok := answer.(shimwire.LauncherCredentialCheckResult)
	switch {
	case !ok:
		return fmt.Errorf("the launcher of %s answered a credential check with %T", token, answer)
	case result.Error != "":
		return fmt.Errorf("the launcher of %s refused the credential check: %s", token, result.Error)
	case !result.OK:
		return fmt.Errorf("the gh files of the slot of %s do not hold %s's credential yet: %w", token, role, runtime.ErrSlotCredentialPending)
	}
	return nil
}

// slotPod is the live pod of token's issue (livePod), with the uid of the Sandbox that owns it,
// and nil where the issue has no Sandbox or no live pod. It reads the informers' stores alone; a
// Sandbox the store cannot read is the error.
func (r *Runtime) slotPod(token claim.Token) (*corev1.Pod, types.UID, error) {
	name := SandboxName(token)
	sandbox, err := r.storedSandbox(name)
	if err != nil || sandbox == nil {
		return nil, "", err
	}
	pod := r.storedPod(name)
	if pod == nil || !r.livePod(sandbox, pod) {
		return nil, "", nil
	}
	return pod, sandbox.UID, nil
}

// SlotChecksCredential satisfies runtime.SlotCredentialChecks: the uid of the issue's pod whose
// launcher of slot is connected and said in its hello it answers no credential check
// (launchers.helloOf), and false; "" and true where that launcher answers one, or where no
// launcher of the slot is connected. A slot no claim token of the issue carries, and a project no
// token spells, is the error: no launcher serves such a slot. It reads the launchers this runtime
// accepted and makes no API call.
func (r *Runtime) SlotChecksCredential(issue string, slot claim.Agent) (string, bool, error) {
	token, err := r.slotToken(issue, slot)
	if err != nil {
		return "", false, fmt.Errorf("the credential check of the slot %s of %s: %w", slot, issue, err)
	}
	hello, connected := r.launchers.helloOf(token)
	if !connected || hello.credentialCheck {
		return "", true, nil
	}
	return hello.podUID, false, nil
}

// slotToken is the token of the claim that runs in slot of issue in this runtime's project
// (claim.AgentToken), the key its launcher is held by.
func (r *Runtime) slotToken(issue string, slot claim.Agent) (claim.Token, error) {
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return "", err
	}
	return claim.AgentToken(project, issue, slot)
}
