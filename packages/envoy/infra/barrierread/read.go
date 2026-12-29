// Package barrierread is `envoy-infra barrier-read` and `envoy-infra step-read`, two checks of a
// clustered hub stack that the held command runs before an apply.
//
// The barrier deny's read (Read) passes only when the hub's auth.conf declares a static user, as every
// hub's render does, and every one refuses both barrier subjects and both flow-control forms
// (condition 1); on a stack with a callout, a census reading of this hub shows every declared server
// at the login level that the judged denies need, the auth.conf sets that level or a higher one, and
// no client is left that an older login service may have signed in (condition 2); and the hub's
// StatefulSet status is current and every pod of its declared servers is running, on the update
// revision, whose pod template carries the deny digest of the auth.conf the hub holds (condition 3).
// The step's read (StepRead) runs first in each layout step's apply: it passes only on a stack with a
// callout whose servers are at that level too, whose render release is at or after the floor, and
// whose expected render, the auth.conf the apply writes, passes condition 1 and sets that level or a
// higher one.
//
// A pass proves which login services the running servers take answers from. The barrier deny's read
// also proves the rules of the hub's auth.conf and their roll; the step's read proves the rules of the
// expected render, and looks at no roll. Neither proves the permissions a running server enforces on a
// static user: a pod of a reused revision can rest on reloads, which nats-server can refuse. Each read
// returns a Result of PrerequisitesOnly authority, or the zero Result and a Refusal naming its rule
// and what it refuses.
package barrierread

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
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
// StatefulSet; the further denies and sign-in rules that the caller rests on, each by the name that a
// login level's record gives it (natslevel); for the barrier read, whether it also holds every static
// user to the role-lease keys; and, for the step's read, the version of the envoy-infra plugin that
// rendered the file in ExpectedRender, the auth.conf that the step's apply writes, and the floor, a full
// commit of main that this release must be at or after.
type Inputs struct {
	Namespace      string
	HubConfigMap   string
	HubStatefulSet string
	Denies         []string
	Rules          []string
	RoleLeaseKeys  bool
	RenderRelease  string
	RenderFloor    string
	ExpectedRender string
}

// ErrNotFound is a Source's answer for a StatefulSet or a pod the namespace does not hold.
var ErrNotFound = errors.New("not found")

// Source reads the objects of a stack the reads judge: the hub's auth.conf from its ConfigMap, its
// StatefulSet, a ControllerRevision of it and each of its pods by name.
type Source interface {
	AuthConf(ctx context.Context, namespace, configMap string) ([]byte, error)
	StatefulSet(ctx context.Context, namespace, name string) (StatefulSet, error)
	ControllerRevision(ctx context.Context, namespace, name string) (ControllerRevision, error)
	Pod(ctx context.Context, namespace, name string) (Pod, error)
}

// StatefulSet is what the reads take of the hub's StatefulSet: its generation, the generation its
// controller has observed, the servers it declares, Replicas of them from FirstOrdinal on, the
// revision its pods roll onto, and the names of the ConfigMaps that its pod template mounts.
type StatefulSet struct {
	UID                string
	Generation         int64
	ObservedGeneration int64
	FirstOrdinal       int
	Replicas           int
	UpdateRevision     string
	ConfigMaps         []string
}

// ControllerRevision is the annotations of the pod template a revision of the StatefulSet holds.
type ControllerRevision struct {
	TemplateAnnotations map[string]string
}

// Pod is what the reads take of a hub pod: its labels and its phase.
type Pod struct {
	Labels map[string]string
	Phase  string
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

// Release reads releases: Compare is GitHub's comparison of base...head in cybermonklabs/legion;
// TagCommit is the commit a release tag names.
type Release interface {
	Compare(ctx context.Context, base, head string) (CompareStatus, error)
	TagCommit(ctx context.Context, tag string) (string, error)
}

// Read is the barrier deny's read of the stack in names. reading is a census of the same hub that the
// caller has just taken, and only a stack with a callout needs one.
func Read(ctx context.Context, src Source, reading census.Reading, in Inputs) (Result, error) {
	return currentJudge().read(ctx, src, reading, in)
}

func (j judge) read(ctx context.Context, src Source, reading census.Reading, in Inputs) (Result, error) {
	sts, err := readHub(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	authConf, err := readAuthConf(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	users, callout, err := core.ConfUsersAndCallout(authConf)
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
	needed, err := j.neededLevel(in)
	if err != nil {
		return Result{}, err
	}
	if callout {
		if err := checkServers(in, sts, reading, needed); err != nil {
			return Result{}, err
		}
		if err := checkHubLevel(in, authConf, needed); err != nil {
			return Result{}, err
		}
		if reading.Hold == nil || reading.Hold.Phase != heldPhase {
			if old := j.oldClients(reading, needed); len(old) > 0 {
				return Result{}, oldClientsLeft(old, needed)
			}
		}
	}
	if err := condition3(ctx, src, in, sts, authConf, callout); err != nil {
		return Result{}, err
	}
	return Result{Authority: PrerequisitesOnly, RoleLeaseKeys: keys}, nil
}

// StepRead is the step's read of the stack in names, with a census reading as Read takes it.
func StepRead(ctx context.Context, src Source, rel Release, reading census.Reading, in Inputs) (Result, error) {
	return currentJudge().stepRead(ctx, src, rel, reading, in)
}

func (j judge) stepRead(ctx context.Context, src Source, rel Release, reading census.Reading, in Inputs) (Result, error) {
	sts, err := readHub(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	authConf, err := readAuthConf(ctx, src, in)
	if err != nil {
		return Result{}, err
	}
	_, callout, err := core.ConfUsersAndCallout(authConf)
	if err != nil {
		return Result{}, invalidAuthConf(in, err)
	}
	if !callout {
		return Result{}, &Refusal{Rule: RuleNoCallout, Object: in.HubConfigMap,
			message: "the hub runs no callout: a layout step places every client the callout admits, so it needs one"}
	}
	expected, err := checkExpectedRender(in.ExpectedRender)
	if err != nil {
		return Result{}, err
	}
	if err := checkRenderVersion(in.RenderRelease); err != nil {
		return Result{}, err
	}
	needed, err := j.neededLevel(in)
	if err != nil {
		return Result{}, err
	}
	if err := checkServers(in, sts, reading, needed); err != nil {
		return Result{}, err
	}
	if err := checkRenderLevel(in.ExpectedRender, expected, needed); err != nil {
		return Result{}, err
	}
	if err := checkRenderFloor(ctx, rel, in.RenderFloor); err != nil {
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
	if err := renderAtOrAfterFloor(ctx, rel, in.RenderFloor, commit, tag); err != nil {
		return Result{}, err
	}
	return Result{Authority: PrerequisitesOnly}, nil
}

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
	if !slices.Contains(sts.ConfigMaps, in.HubConfigMap) {
		return StatefulSet{}, &Refusal{Rule: RuleConfigMapNotMounted, Object: in.HubConfigMap,
			message: fmt.Sprintf("the pods of the StatefulSet %s mount no ConfigMap %s, so its auth.conf is not the hub's; they mount %q", in.HubStatefulSet, in.HubConfigMap, sts.ConfigMaps)}
	}
	return sts, nil
}

func readAuthConf(ctx context.Context, src Source, in Inputs) ([]byte, error) {
	authConf, err := src.AuthConf(ctx, in.Namespace, in.HubConfigMap)
	if err != nil {
		return nil, &Refusal{Rule: RuleUnreadable, Object: in.HubConfigMap, Err: err,
			message: fmt.Sprintf("cannot read the hub's auth.conf: %v", err)}
	}
	return authConf, nil
}

func invalidAuthConf(in Inputs, err error) error {
	return &Refusal{Rule: RuleAuthConfInvalid, Object: in.HubConfigMap, Err: err,
		message: fmt.Sprintf("the hub's auth.conf: %v", err)}
}

func condition1(what, object string, users []core.ConfUser) error {
	if admitting := admittingUsers(users, core.AdmittedRequiredDenySubjects); len(admitting) > 0 {
		return &Refusal{Rule: RuleUserAdmitsRequiredDeny, Object: object, Users: admitting,
			message: fmt.Sprintf("%s: a static user can publish a subject every static user must be refused: %s; each must deny it, or allow nothing that overlaps it",
				what, describeUsers(admitting))}
	}
	return nil
}

func roleLeaseCondition(what, object string, keys []string, users []core.ConfUser) error {
	admitted := func(publish *core.Rules) []string { return core.AdmittedSubjects(publish, keys) }
	if admitting := admittingUsers(users, admitted); len(admitting) > 0 {
		return &Refusal{Rule: RuleUserAdmitsRoleLeaseKey, Object: object, Users: admitting,
			message: fmt.Sprintf("%s: a static user can publish a role-lease key only the held operator writes: %s; each must deny it, or allow nothing that overlaps it",
				what, describeUsers(admitting))}
	}
	return nil
}

func admittingUsers(users []core.ConfUser, admitted func(*core.Rules) []string) []AdmittingUser {
	var admitting []AdmittingUser
	for _, u := range users {
		if subjects := admitted(u.Publish); len(subjects) > 0 {
			admitting = append(admitting, AdmittingUser{Name: u.Name, Account: u.Account, Subjects: subjects})
		}
	}
	return admitting
}

func restartRemedy(statefulSet string) string {
	return fmt.Sprintf("a rollout restart of the hub's pods (kubectl rollout restart statefulset/%s) satisfies it", statefulSet)
}

func condition3(ctx context.Context, src Source, in Inputs, sts StatefulSet, authConf []byte, callout bool) error {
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
	if _, asks := revision.TemplateAnnotations[core.AuthCalloutAnnotation]; asks && !callout {
		return &Refusal{Rule: RuleCalloutNotInConfigMap, Object: in.HubConfigMap,
			message: fmt.Sprintf("the auth.conf in the ConfigMap %s has no auth_callout, and the update revision %q's pod template carries %s, so the hub's servers ask a login service: this ConfigMap is not the one that they read",
				in.HubConfigMap, sts.UpdateRevision, core.AuthCalloutAnnotation)}
	}
	var missing []string
	for _, name := range census.DeclaredServers(in.HubStatefulSet, sts.FirstOrdinal, sts.Replicas) {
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

const revisionLabel = "controller-revision-hash"

func checkExpectedRender(path string) ([]byte, error) {
	if path == "" {
		return nil, &Refusal{Rule: RuleNoExpectedRender,
			message: "no --expected-render: the step's read checks the auth.conf the step's apply writes, from the file it names"}
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, &Refusal{Rule: RuleUnreadable, Object: path, Err: err, message: fmt.Sprintf("cannot read the expected render: %v", err)}
	}
	users, callout, err := core.ConfUsersAndCallout(text)
	if err != nil {
		return nil, &Refusal{Rule: RuleExpectedRenderInvalid, Object: path, Err: err, message: fmt.Sprintf("the expected render %s is not in the form of a render: %v", path, err)}
	}
	if !callout {
		return nil, &Refusal{Rule: RuleExpectedRenderNoCallout, Object: path,
			message: fmt.Sprintf("the expected render %s has no authorization block holding an auth_callout, as a step's render does", path)}
	}
	if len(users) == 0 {
		return nil, &Refusal{Rule: RuleExpectedRenderNoUser, Object: path,
			message: fmt.Sprintf("the expected render %s declares no user, in its authorization block or in any account", path)}
	}
	return text, condition1("the expected render "+path, path, users)
}

func checkRenderLevel(path string, render []byte, needed int) error {
	level, set, err := core.LoginLevelOf(render)
	if err != nil {
		return &Refusal{Rule: RuleExpectedRenderInvalid, Object: path, Err: err, message: fmt.Sprintf("the expected render %s is not in the form of a render: %v", path, err)}
	}
	if level >= needed {
		return nil
	}
	return &Refusal{Rule: RuleExpectedRenderBelowLevel, Object: path,
		message: fmt.Sprintf("the expected render %s sets %s, and the denies and rules of this read need level %d: its apply would let login services below that level sign clients in again", path, setLevel(level, set), needed)}
}

func checkHubLevel(in Inputs, authConf []byte, needed int) error {
	level, set, err := core.LoginLevelOf(authConf)
	if err != nil {
		return invalidAuthConf(in, err)
	}
	if level >= needed {
		return nil
	}
	return &Refusal{Rule: RuleAuthConfBelowLevel, Object: in.HubConfigMap,
		message: fmt.Sprintf("the hub's auth.conf sets %s, and the denies and rules of this read need level %d: a server that restarts would let login services below that level sign clients in again: apply the hub with a loginLevel of at least %d", setLevel(level, set), needed, needed)}
}

func setLevel(level int, set bool) string {
	if !set {
		return "no login level"
	}
	return fmt.Sprintf("login level %d", level)
}

const renderTagPrefix = "envoy-infra-v"

const unstampedVersion = "0.0.0-dev"

var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?$`)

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
