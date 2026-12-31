package accountgate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	sessionsJobPrefix = "envoy-native-sessions-"
	sessionsBound     = 5 * time.Minute
	shownBound        = 5 * time.Minute
	shownPause        = 15 * time.Second
)

var countForm = regexp.MustCompile(`(?m)^([0-9]{1,18})\s*\z`)

// KindsRequest is what a deploy says of one login program of a clustered hub, one that answers the hub's
// sign-ins.
//
// Program is the first word of the name of the connection on which its copies do so. Deployments whose
// copies show one word are one program: they give the same request, and Rollout is the sum of theirs. Kinds
// is the setting natslayout.KindsVariable that this deploy gives the copies. OffersNative is whether they
// may offer native to a session, and AdmitsSharedLogins whether they admit one that more than one kind of
// program shares. Rollout is how long it can take until each copy has a new setting, 0 where the stack does
// not know: then Kinds may name no time. NewPathKinds are the listeners and Dispatch of the stack whose
// settings use a store or a service of the new path, and UsesRoleService is whether a daemon's do.
type KindsRequest struct {
	Hub
	Job                              Job
	Program, Kinds                   string
	OffersNative, AdmitsSharedLogins bool
	Rollout                          time.Duration
	NewPathKinds                     []string
	UsesRoleService                  bool
	NativeSessions                   *SessionsJob
}

// SessionsJob is a pod whose first container prints, as its last line, how many sessions are on native. It
// runs in Namespace, where its credentials are.
type SessionsJob struct {
	Namespace string
	Pod       corev1.PodTemplateSpec
}

// Refusals are all that is wrong with r, before anything of the hub is read.
func (r KindsRequest) Refusals() (refusals []Refusal) {
	refuse := func(input, problem string) { refusals = append(refusals, Refusal{input, problem}) }
	if !programForm.MatchString(r.Program) {
		refuse("program", "it is the first word of the name of the connection on which a copy answers the hub's sign-ins: small letters, digits and hyphens")
	}
	if _, err := natslayout.ParseKinds(r.Kinds); err != nil {
		refuse("kinds", err.Error())
	}
	refusals = append(refusals, r.Job.Refusals()...)
	if r.Rollout < 0 {
		refuse("rolloutSeconds", "it is more than 0, or not given")
	}
	for _, kind := range r.NewPathKinds {
		if !natslayout.NativeNeeds(kind) || kind == natslayout.KindSession {
			refuse("newPathKinds", fmt.Sprintf("%q is neither a listener nor Dispatch", kind))
		}
	}
	if r.NativeSessions != nil && (r.NativeSessions.Namespace == "" || len(r.NativeSessions.Pod.Spec.Containers) == 0) {
		refuse("nativeSessionsJob", "it has a namespace, and its pod a container")
	}
	return refusals
}

type kindsGate struct {
	cluster
	hub    Hub
	job    Job
	proofs proofs
	say    func(line string)
	wait   time.Duration
}

func newKindsGate(kubeconfig string, hub Hub, job Job, now clock.Clock, say func(line string), wait time.Duration) (kindsGate, error) {
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return kindsGate{}, err
	}
	return kindsGate{cluster: cluster{client, now}, hub: hub, job: job, proofs: proofs{client.CoreV1().ConfigMaps(hub.Namespace)}, say: say, wait: wait}, nil
}

// KindsGate lets a deploy give the copies of a login program the setting r.Kinds, or fails it before one of
// them has it.
//
// It takes the change from the setting of each running copy, never from the deploy before. A kind that has
// to change over before another one, or to go back before it (natslayout.KindsBefore and KindsAfter), is
// through first: at each copy of every login program and in what each was let go with, with no client left
// in the account that it leaves, and 20 minutes after a copy last let one in there. A step forward needs the
// key natsproof.LayoutKey to fit the hub's file from before the look on, and each step an answer of each
// server. It writes what it let go into natsproof.ProofsConfigMap, and takes natsproof.ApartKey away where a
// client may sign in to the global account. A refusal says each reason.
//
// On a hub whose file declares no accounts it asks nothing, and refuses a setting that names a kind.
func KindsGate(ctx context.Context, kubeconfig string, r KindsRequest, now clock.Clock, say func(line string)) error {
	return letKindsGo(ctx, kubeconfig, r, now, say, kindsWait)
}

func letKindsGo(ctx context.Context, kubeconfig string, r KindsRequest, now clock.Clock, say func(line string), wait time.Duration) error {
	if refusals := r.Refusals(); len(refusals) > 0 {
		return fmt.Errorf("%s: %s", refusals[0].Input, refusals[0].Problem)
	}
	kinds, err := natslayout.ParseKinds(r.Kinds)
	if err != nil {
		return err
	}
	g, err := newKindsGate(kubeconfig, r.Hub, r.Job, now, say, wait)
	if err != nil {
		return err
	}
	return g.letGo(ctx, r, setting{kinds: kinds, native: r.OffersNative, shared: r.AdmitsSharedLogins})
}

func (g kindsGate) letGo(ctx context.Context, r KindsRequest, asked setting) error {
	hub, err := g.liveHub(ctx)
	if err != nil {
		return err
	}
	if hub.accounts == NoAccounts {
		if strings.TrimSpace(r.Kinds) != "" {
			return fmt.Errorf("the hub's file declares no accounts, so no kind has one of its own to change over to: take each word out of %s, or deploy the hub with its accounts first", natslayout.KindsVariable)
		}
		return nil
	}
	before, err := g.read(ctx)
	if err != nil {
		return err
	}
	look, err := g.lookAt(ctx)
	if err != nil {
		return err
	}
	var sessions *string
	var refusals []string
	err = g.change(ctx, func(data map[string]string, held records) (map[string]string, error) {
		held = held.noting(look, g.wait)
		q := question{
			program: r.Program, asked: asked, rollout: r.Rollout, newPath: r.NewPathKinds, roleService: r.UsesRoleService,
			fits:       before.Data[natsproof.LayoutKey] == hub.accounts && data[natsproof.LayoutKey] == hub.accounts,
			fileShared: hub.users.count(ClientShared), look: look, records: held, wait: g.wait,
		}
		given := q.answer()
		if refusals = given.refusals; len(refusals) == 0 && given.countsSessions {
			if sessions == nil {
				sessions = new(g.nativeSessions(ctx, r))
			}
			if *sessions != "" {
				refusals = []string{*sessions}
			}
		}
		closes := look.closes()
		if len(refusals) == 0 {
			next := held.logins[r.Program]
			if len(next.let) == 0 || !next.last().same(asked) {
				next.let = append(slices.Clone(next.let), asked)
			}
			next.rollout = r.Rollout
			held.logins[r.Program] = next
			closes = closes && asked.closes(look.now())
		}
		if !closes {
			data = natsproof.WithoutApart(data)
		}
		return held.into(data)
	})
	if err != nil {
		return err
	}
	if len(refusals) > 0 {
		return fmt.Errorf("the deploy ends here, before a copy of %s has another setting of the kinds:\n- %s", r.Program, strings.Join(refusals, "\n- "))
	}
	return nil
}

type liveHub struct {
	accounts string
	users    fileUsers
}

func (g kindsGate) liveHub(ctx context.Context) (liveHub, error) {
	file, err := hubfile.Now(ctx, g.client, g.hub.Namespace, g.hub.StatefulSet)
	if err != nil {
		return liveHub{}, err
	}
	accounts, err := AccountsOf([]byte(file.AuthConf))
	if err != nil || accounts == NoAccounts {
		return liveHub{accounts: accounts}, err
	}
	users, err := fileUsersOf([]byte(file.AuthConf))
	return liveHub{accounts, users}, err
}

func (g kindsGate) read(ctx context.Context) (natsproof.ConfigMap, error) {
	held, err := g.proofs.Get(ctx)
	if err != nil {
		return held, fmt.Errorf("the ConfigMap %s/%s: %w", g.hub.Namespace, natsproof.ProofsConfigMap, err)
	}
	return held, nil
}

func (g kindsGate) change(ctx context.Context, next func(data map[string]string, held records) (map[string]string, error)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		object, err := g.read(ctx)
		if err != nil {
			return err
		}
		held, err := recordsOf(object.Data)
		if err != nil {
			return err
		}
		data, err := next(object.Data, held)
		if err != nil || maps.Equal(data, object.Data) {
			return err
		}
		if _, err = g.proofs.Update(ctx, natsproof.ConfigMap{Version: object.Version, Data: data}); err != nil {
			return fmt.Errorf("write to the ConfigMap %s/%s: %w", g.hub.Namespace, natsproof.ProofsConfigMap, err)
		}
		return nil
	})
}

func (g kindsGate) lookAt(ctx context.Context) (ClientsLook, error) {
	output, failure, err := g.runJob(ctx, g.job.look(g.hub))
	if err != nil {
		return ClientsLook{}, err
	}
	look, err := lookOf(output)
	if failure == nil && err == nil {
		return look, nil
	}
	if findings := findingsOf(clientsCommand, output); findings != "" {
		return ClientsLook{}, errors.New(findings)
	}
	return ClientsLook{}, errors.Join(failure, err)
}

func (g kindsGate) nativeSessions(ctx context.Context, r KindsRequest) (refusal string) {
	const not = "whether a session is on native cannot be told: "
	if r.NativeSessions == nil {
		return not + "the input nativeSessionsJob is not given"
	}
	meta := metav1.ObjectMeta{GenerateName: sessionsJobPrefix, Namespace: r.NativeSessions.Namespace}
	output, failure, err := g.runJob(ctx, jobOf(meta, sessionsBound, r.NativeSessions.Pod))
	if err = errors.Join(err, failure); err != nil {
		return not + err.Error()
	}
	found := countForm.FindStringSubmatch(output)
	if found == nil {
		return not + "the last line of what nativeSessionsJob printed is no number"
	}
	if count, _ := strconv.ParseInt(found[1], 10, 64); count > 0 {
		return fmt.Sprintf("%d sessions are on native, and a kind that they need may not go back while one is", count)
	}
	return ""
}

func (s setting) closes(now time.Time) bool { return s.lets(now) == "" }

func (l ClientsLook) closes() bool {
	return !slices.ContainsFunc(l.running(), func(c loginCopy) bool { return c.Unreadable || !c.setting.closes(l.now()) })
}

// KindsShown waits until each running copy of a login program shows the setting that the last deploy let go,
// and writes down that they do. A copy that does not is no failure: say names the program then.
func KindsShown(ctx context.Context, kubeconfig string, r KindsRequest, now clock.Clock, say func(line string)) error {
	g, err := newKindsGate(kubeconfig, r.Hub, r.Job, now, say, kindsWait)
	if err != nil {
		return err
	}
	hub, err := g.liveHub(ctx)
	if err != nil || hub.accounts == NoAccounts {
		return err
	}
	bounded, cancel := g.clock.WithTimeout(ctx, shownBound)
	defer cancel()
	for {
		look, err := g.lookAt(ctx)
		if err != nil {
			return err
		}
		shown := false
		if err := g.change(ctx, func(data map[string]string, held records) (map[string]string, error) {
			held = held.noting(look, g.wait)
			program := held.logins[r.Program]
			shown = program.shown != nil && len(program.let) == 1
			return held.into(data)
		}); err != nil || shown {
			return err
		}
		if g.clock.Sleep(bounded, shownPause) != nil {
			g.say(fmt.Sprintf("After %s, not each running copy of %s shows the setting of the kinds that this deploy gave it, or a server did not answer. The next deploy counts with both settings.", shownBound, r.Program))
			return ctx.Err()
		}
	}
}

// KindsForget takes away what KindsGate wrote down of a login program that has left the stack for good.
func KindsForget(ctx context.Context, kubeconfig string, hub Hub, program string, now clock.Clock) error {
	g, err := newKindsGate(kubeconfig, hub, Job{}, now, func(string) {}, kindsWait)
	if err != nil {
		return err
	}
	err = g.change(ctx, func(data map[string]string, _ records) (map[string]string, error) {
		next := maps.Clone(data)
		delete(next, loginPrefix+program)
		return next, nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// TimesLook is what a deploy of the hub asks before it changes the hub. It writes down the times that lie
// ahead in the running copies of each login program, which Withdraw and Gate go by, and takes
// natsproof.ApartKey away where such a copy lets a client into the global account. It refuses nothing: say
// names each server that did not answer. A hub that is not there, or that has no accounts, is asked nothing.
func TimesLook(ctx context.Context, kubeconfig string, hub Hub, job Job, now clock.Clock, say func(line string)) error {
	if refusals := job.Refusals(); len(refusals) > 0 {
		return fmt.Errorf("%s: %s", refusals[0].Input, refusals[0].Problem)
	}
	g, err := newKindsGate(kubeconfig, hub, job, now, say, kindsWait)
	if err != nil {
		return err
	}
	live, err := g.liveHub(ctx)
	if apierrors.IsNotFound(err) || err == nil && live.accounts == NoAccounts {
		return nil
	}
	if err != nil {
		return err
	}
	look, err := g.lookAt(ctx)
	if err != nil {
		return err
	}
	if silent := look.silent(); len(silent) > 0 {
		say(fmt.Sprintf("%s did not answer. Whether a kind changes over at a time that lies ahead is decided by the servers that did, and by what each login program was last let go with.", strings.Join(silent, " and ")))
	}
	return g.change(ctx, func(data map[string]string, held records) (map[string]string, error) {
		held = held.noting(look, g.wait)
		held.ahead = nil
		for _, c := range look.running() {
			held.ahead = appendAhead(held.ahead, c.setting, look.now())
		}
		if !look.closes() {
			data = natsproof.WithoutApart(data)
		}
		return held.into(data)
	})
}

func appendAhead(ahead []moment, s setting, now time.Time) []moment {
	for _, kind := range natslayout.ChangingKinds() {
		at := s.of(kind, now.Add(-clocksApart))
		if next := (moment{Kind: kind, At: at.until, Back: at.own}); at.timed() && !slices.Contains(ahead, next) {
			ahead = append(ahead, next)
		}
	}
	return ahead
}
