package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime/imageprobe"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ImageProbe is the probe of an actor template's worker image, which the runtime runs once for each
// template in this daemon's life, before the first role start in an actor of it (judgeImage). The
// actor's launcher runs the image's own `legion probe-image` with Args, and --role-namespaces of a
// directory of its own, and the runtime judges its output as the Agent Sandbox runtime judges its
// probe pod's log (runtime/imageprobe).
type ImageProbe struct {
	Args               []string
	Env                []string
	Budget             time.Duration
	Contract           int
	RequireResumeInCWD bool
	Passed             func(template string, report bootprobe.ImageReport)
}

func (p *ImageProbe) validate() error {
	switch {
	case p == nil:
		return nil
	case len(p.Args) == 0:
		return errors.New("actor runtime: the image probe names no probe-image arguments")
	case p.Budget <= 0:
		return fmt.Errorf("actor runtime: the image probe's budget %s is not positive", p.Budget)
	case p.Contract < 1:
		return fmt.Errorf("actor runtime: the image probe's contract %d is not positive", p.Contract)
	}
	return nil
}

// ImageRefusedAlert is the kind of the alert the runtime raises once for a template whose image
// its probe refused; the alert's key is ImageRefusedAlert/<template>.
const ImageRefusedAlert = "actor-image-refused"

const imageProbeAnswerMargin = 30 * time.Second

// ErrImageUnprobed refuses a start in an actor whose launcher did not say in its hello that it
// runs the image probe: its image cannot be judged, and its launcher predates the probe.
var ErrImageUnprobed = errors.New("the actor's launcher did not say in its hello that it runs the image probe (probesImage), so its template's image cannot be judged: the image's legion predates the probe; build the template's image from this daemon's commit")

type imageVerdicts struct {
	probe *ImageProbe

	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	judged map[string]error
}

func (v *imageVerdicts) lock(template string) func() {
	v.mu.Lock()
	if v.locks == nil {
		v.locks = map[string]*sync.Mutex{}
	}
	held, ok := v.locks[template]
	if !ok {
		held = &sync.Mutex{}
		v.locks[template] = held
	}
	v.mu.Unlock()
	held.Lock()
	return held.Unlock
}

func (v *imageVerdicts) verdict(template string) (refusal error, judged bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	refusal, judged = v.judged[template]
	return refusal, judged
}

func (v *imageVerdicts) keep(template string, refusal error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.judged == nil {
		v.judged = map[string]error{}
	}
	v.judged[template] = refusal
}

func (r *Runtime) judgeImage(ctx context.Context, link *launcherconn.Link, owner Owner) error {
	p := r.images.probe
	if p == nil {
		return nil
	}
	defer r.images.lock(owner.Template)()
	if refusal, judged := r.images.verdict(owner.Template); judged {
		return refusal
	}
	if !link.ProbesImage() {
		return fmt.Errorf("actor %s: %w", owner.Name, ErrImageUnprobed)
	}
	outcome := r.probeImage(ctx, link, owner, *p)
	switch {
	case outcome.Passed:
		r.images.keep(owner.Template, nil)
		if p.Passed != nil {
			p.Passed(owner.Template, outcome.Report)
		}
		return nil
	case outcome.Refusal != nil:
		r.images.keep(owner.Template, outcome.Refusal)
		issue := ""
		if owner.Kind == OwnerIssue {
			issue = owner.Key
		}
		_ = r.alert(ctx, ImageRefusedAlert, issue, ImageRefusedAlert+"/"+owner.Template, outcome.Refusal.Error())
		return outcome.Refusal
	}
	return errors.New(outcome.Detail)
}

func (r *Runtime) probeImage(ctx context.Context, link *launcherconn.Link, owner Owner, p ImageProbe) bootprobe.Outcome {
	subject := "the probe in actor " + owner.Name
	asking, cancel := context.WithTimeout(ctx, p.Budget+imageProbeAnswerMargin)
	defer cancel()
	answer, err := link.ProbeImage(asking, shimwire.LauncherProbeImage{Args: slices.Clone(p.Args), Env: slices.Clone(p.Env), BudgetMs: p.Budget.Milliseconds()})
	switch {
	case err != nil:
		return bootprobe.Outcome{Detail: fmt.Sprintf("%s has no verdict: %v", subject, err)}
	case answer.Error != "":
		return bootprobe.Outcome{Detail: fmt.Sprintf("%s has no verdict: its launcher could not run it: %s", subject, answer.Error)}
	case answer.ExitCode < 0:
		return bootprobe.Outcome{Detail: fmt.Sprintf("%s has no verdict: it did not exit on its own (%s)", subject, answer.Ended)}
	}
	transcript := imageprobe.Transcribe(answer.Output, answer.Cut, nil, shimwire.MaxProbeImageOutputBytes, "probe output")
	exit := imageprobe.Exit{Failed: answer.ExitCode != 0, Code: int32(min(answer.ExitCode, 255))}
	if exit.Failed {
		exit.Ended = fmt.Sprintf(" (%s)", answer.Ended)
	}
	terms := imageprobe.Probe{
		Subject: subject, Named: subject, Image: "of actor template " + owner.Template, Contract: p.Contract,
		RequireResumeInCWD: p.RequireResumeInCWD,
		OverlaysSeen:       "the probe runs with runtime.actors.env as every role of an actor does",
		OverlaysFix:        "add the file to the actor template's image",
	}
	if r.start.AgentSecretsURL != "" {
		terms.SessionIDWhy = "runtime.actors.egress.cipher_api is set, so the daemon starts each new Oh My Pi role of an actor, which enrolls with Cipher,"
	}
	outcome, result := imageprobe.Judge(terms, exit, transcript, nil)
	if outcome.Passed {
		r.log.Info("actor runtime: the actor template's image passed its probe",
			append([]any{"template", owner.Template, "actor", owner.Name}, imageprobe.Passed(result, transcript.Tail)...)...)
	}
	return outcome
}
