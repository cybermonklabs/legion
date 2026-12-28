// Package barrierread is `envoy-infra barrier-read` and `envoy-infra step-read`, two read-only
// prerequisite checks of a clustered hub stack that the held command runs before an apply.
//
// The barrier deny's read (Read) passes only when the hub's auth.conf declares a static user, as
// every hub's render does, and every one refuses both barrier subjects and both flow-control forms
// (condition 1); on a stack with a callout, every running auth pod runs the floor's commit or a
// later one (condition 2, the floor rule, checkFloor); and the hub's StatefulSet status is current,
// every pod of its declared replicas is running, on the update revision, whose pod template
// carries the deny digest of the auth.conf the hub holds, and, with a callout, every pod started
// after the auth service's rollout ended (condition 3). The step's read (StepRead) runs first in
// each layout step's apply: it passes only on a stack with a callout whose auth pods and render
// release both pass the floor rule, and whose expected render, the auth.conf the apply writes,
// passes condition 1.
//
// A pass proves rendered rules and their roll only, never the permissions a running server
// enforces: a pod of a reused revision can rest on reloads, which nats-server can refuse. Each read
// writes no Kubernetes object, and returns a Result of PrerequisitesOnly authority, or the zero
// Result and a Refusal naming its rule and what it refuses.
package barrierread

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Authority is what a read's pass proves.
type Authority string

// PrerequisitesOnly is the one authority a pass carries: the prerequisites passed, which proves no
// effective flow-control protection; that needs the post-apply proof the held command owns.
const PrerequisitesOnly Authority = "prerequisites_only"

// Result is what a read that passes returns: its authority, and the role-lease keys every static
// user was held to refuse, which only the barrier read with RoleLeaseKeys holds them to.
type Result struct {
	Authority     Authority
	RoleLeaseKeys []string
}

// passed is the first line of a pass as the command prints it.
const passed = "Prerequisites passed. Effective flow-control protection is not verified. Post-apply proof is required before dependent operations or hold release."

// String is the pass as the command prints it: passed, then a line naming the role-lease keys every
// static user refuses, when the read held them to any.
func (r Result) String() string {
	text := passed + "\n"
	if len(r.RoleLeaseKeys) > 0 {
		text += "Every static user refuses the role-lease keys " + strings.Join(r.RoleLeaseKeys, ", ") + ".\n"
	}
	return text
}

// Inputs are what a read reads: the hub's namespace, its ConfigMap holding auth.conf and its
// StatefulSet; the auth service's Deployment as <namespace>/<name>, since it runs in a namespace
// of its own; the floor, a full commit of main the auth service must run at or after; for the
// barrier read, whether it also holds every static user to the role-lease keys; and, for the
// step's read, the version of the envoy-infra plugin the step's apply runs and the file that holds
// the auth.conf that apply writes.
type Inputs struct {
	Namespace      string
	HubConfigMap   string
	HubStatefulSet string
	AuthDeployment string
	AuthFloor      string
	RoleLeaseKeys  bool
	RenderRelease  string
	ExpectedRender string
}

// ErrNotFound is a Source's answer for a StatefulSet or a pod the namespace does not hold.
var ErrNotFound = errors.New("not found")

// Source reads the objects of a stack the reads judge: the hub's auth.conf from its ConfigMap, its
// StatefulSet, a ControllerRevision of it and each of its pods by name, and the auth service's
// Deployment, and its ReplicaSets and pods by the Deployment's selector.
type Source interface {
	AuthConf(ctx context.Context, namespace, configMap string) ([]byte, error)
	StatefulSet(ctx context.Context, namespace, name string) (StatefulSet, error)
	ControllerRevision(ctx context.Context, namespace, name string) (ControllerRevision, error)
	Pod(ctx context.Context, namespace, name string) (Pod, error)
	Deployment(ctx context.Context, namespace, name string) (Deployment, error)
	ReplicaSets(ctx context.Context, namespace string, selector map[string]string) ([]ReplicaSet, error)
	Pods(ctx context.Context, namespace string, selector map[string]string) ([]Pod, error)
}

// StatefulSet is what the reads take of the hub's StatefulSet: its generation, the generation its
// controller has observed, its declared replicas, and the revision its pods roll onto.
type StatefulSet struct {
	Generation         int64
	ObservedGeneration int64
	Replicas           int
	UpdateRevision     string
}

// ControllerRevision is the annotations of the pod template a revision of the StatefulSet holds.
type ControllerRevision struct {
	TemplateAnnotations map[string]string
}

// Owner is the controller of an object, by kind and name.
type Owner struct {
	Kind, Name string
}

// Pod is what the reads take of a pod: its labels, its controller, its phase and start, and the
// image id of each of its containers, the image it runs.
type Pod struct {
	Name       string
	Labels     map[string]string
	Controller Owner
	Phase      string
	StartTime  time.Time
	ImageIDs   []string
}

// Deployment is what the reads take of the auth service's Deployment: its generation and the one
// its controller has observed, its revision, the labels it selects its pods by, its Progressing
// condition, and its pod template's termination grace period.
type Deployment struct {
	Generation         int64
	ObservedGeneration int64
	Revision           string
	Selector           map[string]string
	Progressing        Condition
	GracePeriod        time.Duration
}

// Condition is a Deployment's condition: its status and reason, and when it last changed.
type Condition struct {
	Status, Reason string
	LastUpdateTime time.Time
}

// ReplicaSet is a ReplicaSet of the auth Deployment: its name, the Deployment's revision it holds,
// its controller and its pod template's termination grace period.
type ReplicaSet struct {
	Name        string
	Revision    string
	Controller  Owner
	GracePeriod time.Duration
}

// CompareStatus is GitHub's answer to a comparison of base...head: head is Ahead of base, Identical
// to it, Behind it or Diverged from it.
type CompareStatus string

const (
	Ahead     CompareStatus = "ahead"
	Identical CompareStatus = "identical"
	Behind    CompareStatus = "behind"
	Diverged  CompareStatus = "diverged"
)

// Release reads releases: Revisions is the org.opencontainers.image.revision each platform of the
// image imageID names, one for a single image, "" for a platform that names none; Compare is
// GitHub's comparison of base...head in cybermonklabs/legion; TagCommit is the commit a release tag
// names.
type Release interface {
	Revisions(ctx context.Context, imageID string) ([]string, error)
	Compare(ctx context.Context, base, head string) (CompareStatus, error)
	TagCommit(ctx context.Context, tag string) (string, error)
}

// Read is the barrier deny's read of the stack in names.
func Read(ctx context.Context, src Source, rel Release, in Inputs) (Result, error) {
	sts, err := readHub(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	authConf, err := readAuthConf(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	users, err := core.ConfUsers(authConf)
	if err != nil {
		return Result{}, invalidAuthConf(in, err)
	}
	if len(users) == 0 {
		return Result{}, &Refusal{Rule: RuleAuthConfNoUser, Object: in.HubConfigMap,
			message: "the hub's auth.conf declares no user, in its authorization block or in any account, where every hub's render declares one"}
	}
	if err := condition1("the hub's auth.conf", in.HubConfigMap, users); err != nil {
		return Result{}, err
	}
	var keys []string
	if in.RoleLeaseKeys {
		keys = natsgrant.RoleLeaseKeys()
		if err := roleLeaseCondition("the hub's auth.conf", in.HubConfigMap, keys, users); err != nil {
			return Result{}, err
		}
	}
	callout, err := hasCallout(authConf)
	if err != nil {
		return Result{}, invalidAuthConf(in, err)
	}
	var rolloutEnded time.Time
	if callout {
		auth, err := readAuth(ctx, src, in.AuthDeployment)
		if err != nil {
			return Result{}, err
		}
		if rolloutEnded, err = checkFloor(ctx, rel, in.AuthFloor, auth); err != nil {
			return Result{}, err
		}
	}
	if err := condition3(ctx, src, in, sts, authConf, callout, rolloutEnded); err != nil {
		return Result{}, err
	}
	return Result{Authority: PrerequisitesOnly, RoleLeaseKeys: keys}, nil
}

// StepRead is the step's read of the stack in names.
func StepRead(ctx context.Context, src Source, rel Release, in Inputs) (Result, error) {
	if _, err := readHub(ctx, src, in); err != nil {
		return Result{}, err
	}
	authConf, err := readAuthConf(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	callout, err := hasCallout(authConf)
	if err != nil {
		return Result{}, invalidAuthConf(in, err)
	}
	if !callout {
		return Result{}, &Refusal{Rule: RuleNoCallout, Object: in.HubConfigMap,
			message: "the hub runs no callout: a layout step places every client the callout admits, so it needs one"}
	}
	if err := checkExpectedRender(in.ExpectedRender); err != nil {
		return Result{}, err
	}
	if err := checkRenderVersion(in.RenderRelease); err != nil {
		return Result{}, err
	}
	auth, err := readAuth(ctx, src, in.AuthDeployment)
	if err != nil {
		return Result{}, err
	}
	if _, err := checkFloor(ctx, rel, in.AuthFloor, auth); err != nil {
		return Result{}, err
	}
	tag := renderTagPrefix + in.RenderRelease
	commit, err := rel.TagCommit(ctx, tag)
	if err != nil {
		return Result{}, &Refusal{Rule: RuleUnreadable, Object: tag, Err: err,
			message: fmt.Sprintf("--render-release %s: the release tag %s cannot be read: %v", in.RenderRelease, tag, err)}
	}
	if !fullCommit.MatchString(commit) {
		return Result{}, &Refusal{Rule: RuleRenderTagNotFullCommit, Object: tag, Commits: []string{commit},
			message: fmt.Sprintf("--render-release %s: the release tag %s names %q, which is no full commit", in.RenderRelease, tag, commit)}
	}
	if err := atOrAfterFloor(ctx, rel, in.AuthFloor, commit, RuleRenderReleaseBeforeFloor, tag, "the render release "+tag+" at "+commit); err != nil {
		return Result{}, err
	}
	return Result{Authority: PrerequisitesOnly}, nil
}

// readHub is the hub's StatefulSet. A stack with none has no clustered hub: a VM hub runs no layout
// step and no barrier capture.
func readHub(ctx context.Context, src Source, in Inputs) (StatefulSet, error) {
	sts, err := src.StatefulSet(ctx, in.Namespace, in.HubStatefulSet)
	if errors.Is(err, ErrNotFound) {
		return StatefulSet{}, &Refusal{Rule: RuleNoClusteredHub, Object: in.HubStatefulSet,
			message: fmt.Sprintf("no clustered hub: the namespace %q holds no StatefulSet %q; a VM hub (gcp:NatsHub) runs no layout step and no barrier capture, so neither read runs there",
				in.Namespace, in.HubStatefulSet)}
	}
	if err != nil {
		return StatefulSet{}, &Refusal{Rule: RuleUnreadable, Object: in.HubStatefulSet, Err: err,
			message: fmt.Sprintf("cannot read the hub's StatefulSet: %v", err)}
	}
	return sts, nil
}

// readAuthConf is the auth.conf the hub's ConfigMap holds.
func readAuthConf(ctx context.Context, src Source, in Inputs) ([]byte, error) {
	authConf, err := src.AuthConf(ctx, in.Namespace, in.HubConfigMap)
	if err != nil {
		return nil, &Refusal{Rule: RuleUnreadable, Object: in.HubConfigMap, Err: err,
			message: fmt.Sprintf("cannot read the hub's auth.conf: %v", err)}
	}
	return authConf, nil
}

// invalidAuthConf refuses the hub's auth.conf, which err says cannot be read as an auth.conf.
func invalidAuthConf(in Inputs, err error) error {
	return &Refusal{Rule: RuleAuthConfInvalid, Object: in.HubConfigMap, Err: err,
		message: fmt.Sprintf("the hub's auth.conf: %v", err)}
}

// condition1 refuses each user of what, the auth.conf in object, that admits one of the four
// subjects every static user must be refused (core.AdmittedRequiredDenySubjects), naming the user
// and each subject it admits.
func condition1(what, object string, users []core.ConfUser) error {
	if admitting := admittingUsers(users, core.AdmittedRequiredDenySubjects); len(admitting) > 0 {
		return &Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: object, Users: admitting,
			message: fmt.Sprintf("%s: a static user can publish a subject every static user must be refused: %s; each must deny it, or allow nothing that overlaps it",
				what, describeUsers(admitting))}
	}
	return nil
}

// roleLeaseCondition refuses each user of what, the auth.conf in object, that admits one of keys,
// the role-lease keys, by condition 1's rule, naming the user and each key it admits.
func roleLeaseCondition(what, object string, keys []string, users []core.ConfUser) error {
	admitted := func(publish *core.Rules) []string { return core.AdmittedSubjects(publish, keys) }
	if admitting := admittingUsers(users, admitted); len(admitting) > 0 {
		return &Refusal{Rule: RuleUserAdmitsRoleLeaseKey, Object: object, Users: admitting,
			message: fmt.Sprintf("%s: a static user can publish a role-lease key only the held operator writes: %s; each must deny it, or allow nothing that overlaps it",
				what, describeUsers(admitting))}
	}
	return nil
}

// admittingUsers is each of users whose publish rules admit a subject, by admitted, with the
// subjects it admits.
func admittingUsers(users []core.ConfUser, admitted func(*core.Rules) []string) []AdmittingUser {
	var admitting []AdmittingUser
	for _, u := range users {
		if subjects := admitted(u.Publish); len(subjects) > 0 {
			admitting = append(admitting, AdmittingUser{Name: u.Name, Account: u.Account, Subjects: subjects})
		}
	}
	return admitting
}

// hasCallout is whether authConf's authorization block holds a callout block, as nats-server
// reads it: under either of its names, auth_callout or auth_hook, its keys in any case.
func hasCallout(authConf []byte) (bool, error) {
	parsed, err := conf.Parse(string(authConf))
	if err != nil {
		return false, err
	}
	authorization, _ := confKey(parsed, "authorization").(map[string]any)
	return confKey(authorization, "auth_callout") != nil || confKey(authorization, "auth_hook") != nil, nil
}

func confKey(fields map[string]any, key string) any {
	for k, v := range fields {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

// restartRemedy is RemedyRestartHubPods as a refusal's message names it: the restart that makes
// every hub pod again from the update revision's template, after the auth service's rollout. The
// read never runs it.
func restartRemedy(statefulSet string) string {
	return fmt.Sprintf("a rollout restart of the hub's pods (kubectl rollout restart statefulset/%s), once the auth service's rollout has ended, satisfies it", statefulSet)
}

// condition3 holds the hub's pods to the deny digest of the render its ConfigMap holds: the
// StatefulSet's status is current, its update revision's template carries authConf's deny digest,
// every pod of its declared replicas is running, on that revision, and, with a callout, started
// after the auth service's rollout ended. A pod of the update revision was made from that
// template, so it started after a render with that digest applied.
func condition3(ctx context.Context, src Source, in Inputs, sts StatefulSet, authConf []byte, callout bool, rolloutEnded time.Time) error {
	if sts.ObservedGeneration != sts.Generation {
		return &Refusal{Rule: RuleStatefulSetNotCurrent, Object: in.HubStatefulSet,
			message: fmt.Sprintf("the StatefulSet %s is at generation %d and its controller has observed generation %d: its status is not current",
				in.HubStatefulSet, sts.Generation, sts.ObservedGeneration)}
	}
	want, err := core.DenyRenderDigestOf(authConf)
	if err != nil {
		return invalidAuthConf(in, err)
	}
	revision, err := src.ControllerRevision(ctx, in.Namespace, sts.UpdateRevision)
	if err != nil {
		return &Refusal{Rule: RuleUnreadable, Object: sts.UpdateRevision, Err: err,
			message: fmt.Sprintf("cannot read the update revision %q of the StatefulSet %s: %v", sts.UpdateRevision, in.HubStatefulSet, err)}
	}
	if got := revision.TemplateAnnotations[core.DenyRenderAnnotation]; got != want {
		return &Refusal{Rule: RuleRevisionWithoutDenyRender, Object: sts.UpdateRevision,
			message: fmt.Sprintf("the update revision %q's pod template carries %s %q, not %q, the deny digest of the auth.conf the hub holds, so no pod has rolled onto that render: an apply of the hub's render writes that annotation, which a rollout restart keeps as the template holds it",
				sts.UpdateRevision, core.DenyRenderAnnotation, got, want)}
	}
	var missing []string
	for i := range sts.Replicas {
		name := fmt.Sprintf("%s-%d", in.HubStatefulSet, i)
		pod, err := src.Pod(ctx, in.Namespace, name)
		if errors.Is(err, ErrNotFound) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return &Refusal{Rule: RuleUnreadable, Pods: []string{name}, Err: err,
				message: fmt.Sprintf("cannot read the hub pod %s: %v", name, err)}
		}
		if pod.Phase != "Running" {
			return &Refusal{Rule: RuleHubPodNotRunning, Pods: []string{name},
				message: fmt.Sprintf("the hub pod %s is in phase %q, not \"Running\", so it runs no revision the read can hold to the update revision", name, pod.Phase)}
		}
		if got := pod.Labels[revisionLabel]; got != sts.UpdateRevision {
			return &Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{name}, Object: got, Remedy: RemedyRestartHubPods,
				message: fmt.Sprintf("the hub pod %s runs revision %q, not the update revision %q; %s", name, got, sts.UpdateRevision, restartRemedy(in.HubStatefulSet))}
		}
		if callout && !pod.StartTime.After(rolloutEnded) {
			return &Refusal{Rule: RuleHubPodStartedBeforeAuthRollout, Pods: []string{name}, Remedy: RemedyRestartHubPods,
				message: fmt.Sprintf("the hub pod %s started at %s, not after the auth service's rollout ended at %s, so a callout connection may hold a grant an older auth service gave; %s",
					name, formatTime(pod.StartTime), formatTime(rolloutEnded), restartRemedy(in.HubStatefulSet))}
		}
	}
	switch {
	case len(missing) == sts.Replicas:
		return &Refusal{Rule: RuleNoReadableHubPod, Object: in.HubStatefulSet,
			message: fmt.Sprintf("the hub has no readable pod: its StatefulSet %s declares %d, and the namespace holds none of them", in.HubStatefulSet, sts.Replicas)}
	case len(missing) > 0:
		return &Refusal{Rule: RuleFewerHubPods, Object: in.HubStatefulSet, Pods: missing,
			message: fmt.Sprintf("the hub runs fewer pods than its StatefulSet %s declares, %d: the namespace holds no %s", in.HubStatefulSet, sts.Replicas, strings.Join(missing, ", "))}
	}
	return nil
}

// revisionLabel is the label the StatefulSet's controller gives each pod: the revision it was made
// from.
const revisionLabel = "controller-revision-hash"

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "no time it names"
	}
	return t.UTC().Format(time.RFC3339)
}

// checkExpectedRender holds the auth.conf at path, the one the step's apply writes, to condition
// 1. It refuses no path, a file it cannot read, text nats-server's parser refuses, and text that is
// not a step's render: no authorization block holding a callout block, or no user.
func checkExpectedRender(path string) error {
	if path == "" {
		return &Refusal{Rule: RuleNoExpectedRender,
			message: "no --expected-render: the step's read checks the auth.conf the step's apply writes, from the file it names"}
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return &Refusal{Rule: RuleUnreadable, Object: path, Err: err, message: fmt.Sprintf("cannot read the expected render: %v", err)}
	}
	users, err := core.ConfUsers(text)
	if err != nil {
		return &Refusal{Rule: RuleExpectedRenderInvalid, Object: path, Err: err, message: fmt.Sprintf("the expected render %s does not parse: %v", path, err)}
	}
	callout, err := hasCallout(text)
	if err != nil {
		return &Refusal{Rule: RuleExpectedRenderInvalid, Object: path, Err: err, message: fmt.Sprintf("the expected render %s does not parse: %v", path, err)}
	}
	if !callout {
		return &Refusal{Rule: RuleExpectedRenderNoCallout, Object: path,
			message: fmt.Sprintf("the expected render %s has no authorization block holding a callout, auth_callout or auth_hook, as a step's render does", path)}
	}
	if len(users) == 0 {
		return &Refusal{Rule: RuleExpectedRenderNoUser, Object: path,
			message: fmt.Sprintf("the expected render %s declares no user, in its authorization block or in any account", path)}
	}
	return condition1("the expected render "+path, path, users)
}

// renderTagPrefix is the prefix of each release tag of the envoy-infra plugin.
const renderTagPrefix = "envoy-infra-v"

// unstampedVersion is the version of a build no release stamped.
const unstampedVersion = "0.0.0-dev"

// releaseVersion is a release version as Semantic Versioning writes one, with no build metadata,
// as daemon-release-gate.sh reads one.
var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?$`)

// checkRenderVersion refuses no render release, the unstamped build's version, and one that is no
// release version.
func checkRenderVersion(version string) error {
	switch {
	case version == "":
		return &Refusal{Rule: RuleNoRenderRelease, message: "no --render-release: the step's read needs the envoy-infra release the step's apply runs"}
	case version == unstampedVersion:
		return &Refusal{Rule: RuleUnstampedRenderRelease, Object: version,
			message: fmt.Sprintf("--render-release %s is a build no release stamped, which names no commit", unstampedVersion)}
	case !releaseVersion.MatchString(version):
		return &Refusal{Rule: RuleNoReleaseVersion, Object: version, message: fmt.Sprintf("--render-release %q is no release version", version)}
	}
	return nil
}
