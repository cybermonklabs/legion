package podperson_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

const (
	cluster     = "central"
	otherIssuer = "elsewhere"
	engineering = "engineering@example.com"
	research    = "research@example.com"
	session     = "system:serviceaccount:engineering:agent-session"
	adaPodUID   = "0b6f7e4c-ada0-4c1e-9f00-000000000001"
	adaPodName  = "ada-agent-0"
	adaToken    = "ada-pod-projected-token"
)

type fakeCluster struct {
	mu        sync.Mutex
	reviews   map[string]podperson.Review
	pods      map[string]podperson.Pod
	sandboxes map[string]podperson.Sandbox
	down      error
	reviewed  []reviewCall
	read      []string
}

type reviewCall struct {
	token     string
	audiences []string
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{
		reviews: map[string]podperson.Review{}, pods: map[string]podperson.Pod{},
		sandboxes: map[string]podperson.Sandbox{},
	}
}

func (c *fakeCluster) ReviewToken(_ context.Context, token string, audiences []string) (podperson.Review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reviewed = append(c.reviewed, reviewCall{token, slices.Clone(audiences)})
	if c.down != nil {
		return podperson.Review{}, c.down
	}
	return c.reviews[token], nil
}

func (c *fakeCluster) Pod(_ context.Context, namespace, name string) (podperson.Pod, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read = append(c.read, namespace+"/"+name)
	if c.down != nil {
		return podperson.Pod{}, c.down
	}
	pod, ok := c.pods[namespace+"/"+name]
	if !ok {
		return podperson.Pod{}, podperson.ErrPodNotFound
	}
	return pod, nil
}

func (c *fakeCluster) Sandbox(_ context.Context, namespace, name string) (podperson.Sandbox, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read = append(c.read, "sandbox "+namespace+"/"+name)
	if c.down != nil {
		return podperson.Sandbox{}, c.down
	}
	box, ok := c.sandboxes[namespace+"/"+name]
	if !ok {
		return podperson.Sandbox{}, podperson.ErrPodNotFound
	}
	return box, nil
}

type rig struct {
	persons *podperson.Persons
	cluster *fakeCluster
	groups  *groupstest.Directory
}

func newRig() rig {
	c := newFakeCluster()
	c.reviews[adaToken] = podperson.Review{Authenticated: true, Username: session, PodName: adaPodName, PodUID: adaPodUID}
	c.pods["engineering/"+adaPodName] = podperson.Pod{UID: adaPodUID, Labels: map[string]string{podperson.OwnerLabel: "ada"}}
	g := groupstest.New()
	g.Set(engineering, "ada@example.com")
	g.Set(research, "grace@example.com")
	return rig{
		persons: &podperson.Persons{
			Issuer: cluster, Rosters: map[string]string{"engineering": engineering, "research": research},
			Domain: "example.com", Audiences: []string{"agent-secrets", "broker-exchange"}, Cluster: c, Groups: g,
		},
		cluster: c, groups: g,
	}
}

func adaPod() identity.PodClaims {
	return identity.PodClaims{Subject: session, PodUID: adaPodUID, Issuer: cluster}
}

func TestPersonOfPodIsThePodsOwner(t *testing.T) {
	r := newRig()
	person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod())
	if err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod) = %q, %v; want ada@example.com", person, err)
	}
	if want := []reviewCall{{adaToken, []string{"agent-secrets", "broker-exchange"}}}; !slices.EqualFunc(r.cluster.reviewed, want, func(a, b reviewCall) bool {
		return a.token == b.token && slices.Equal(a.audiences, b.audiences)
	}) {
		t.Errorf("the cluster reviewed %+v, want %+v", r.cluster.reviewed, want)
	}
	if want := []string{"engineering/" + adaPodName}; !slices.Equal(r.cluster.read, want) {
		t.Errorf("the cluster was asked for pods %v, want %v: the pod the review names", r.cluster.read, want)
	}
}

func TestPersonOfPodFoldsTheOwnersCase(t *testing.T) {
	r := newRig()
	r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "Ada"
	if person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod()); err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod labelled Ada) = %q, %v; want ada@example.com", person, err)
	}
}

func TestPersonOfPodRefuses(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(r rig, pod *identity.PodClaims)
		want   error
		says   string
	}{
		{"a token bound to no pod", func(_ rig, pod *identity.PodClaims) { pod.PodUID = "" }, podperson.ErrNotBoundToPod, "bound to no pod"},
		{"a token the cluster no longer accepts, its pod deleted", func(r rig, _ *identity.PodClaims) {
			review := r.cluster.reviews[adaToken]
			review.Authenticated = false
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "does not accept"},
		{"a token the cluster reads as another account", func(r rig, _ *identity.PodClaims) {
			review := r.cluster.reviews[adaToken]
			review.Username = "system:serviceaccount:engineering:other"
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "system:serviceaccount:engineering:other"},
		{"a token the cluster binds to another pod", func(r rig, _ *identity.PodClaims) {
			review := r.cluster.reviews[adaToken]
			review.PodUID = "another-uid"
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "another-uid"},
		{"a pod that is gone", func(r rig, _ *identity.PodClaims) {
			delete(r.cluster.pods, "engineering/"+adaPodName)
		}, podperson.ErrPodGone, adaPodName},
		{"a new pod of the same name", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName] = podperson.Pod{UID: "replacement-uid", Labels: map[string]string{podperson.OwnerLabel: "ada"}}
		}, podperson.ErrPodGone, "replacement-uid"},
		{"an unlabelled pod", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName] = podperson.Pod{UID: adaPodUID, Labels: map[string]string{"app": "agent"}}
		}, podperson.ErrPodUnowned, podperson.OwnerLabel},
		{"an owner label naming an address", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "ada@elsewhere.example"
		}, podperson.ErrPodUnowned, "ada@elsewhere.example"},
		{"an owner label naming no person", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "ada lovelace"
		}, podperson.ErrPodUnowned, "ada lovelace"},
		{"an owner of another role, whom engineering's roster does not list", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "grace"
		}, podperson.ErrNotEntitled, "grace@example.com"},
		{"an owner whose roster group has no fresh read", func(r rig, _ *identity.PodClaims) {
			r.groups.MarkStale(engineering)
		}, podperson.ErrRosterUnavailable, "no read two hours old or newer"},
		{"a cluster that does not answer", func(r rig, _ *identity.PodClaims) {
			r.cluster.down = errors.New("dial tcp: connection refused")
		}, podperson.ErrClusterUnavailable, "connection refused"},
		{"a token of another issuer", func(_ rig, pod *identity.PodClaims) { pod.Issuer = otherIssuer }, podperson.ErrNotRostered, otherIssuer},
		{"an account of a namespace with no roster group", func(_ rig, pod *identity.PodClaims) {
			pod.Subject = "system:serviceaccount:legion:agent-session"
		}, podperson.ErrNotRostered, "legion"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig()
			pod := adaPod()
			row.change(r, &pod)
			person, err := r.persons.PersonOfPod(t.Context(), adaToken, pod)
			if !errors.Is(err, row.want) || person != "" {
				t.Fatalf("PersonOfPod = %q, %v; want no person and %v", person, err, row.want)
			}
			if !strings.Contains(err.Error(), row.says) {
				t.Errorf("the refusal %q does not say %q", err, row.says)
			}
			if strings.Contains(err.Error(), adaToken) {
				t.Errorf("the refusal %q quotes the token", err)
			}
		})
	}
}

func TestLegacyPodAdmissionRefusesDeletingOriginalPod(t *testing.T) {
	t.Parallel()
	cutover := time.Date(2030, time.January, 2, 0, 0, 0, 0, time.UTC)
	created, now := cutover.Add(-time.Hour), cutover.Add(time.Hour)
	settings := podperson.ManagedSettings{
		Namespaces: []string{"engineering"}, Audience: "broker-exchange", NamePrefix: "managed-",
		ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
		OwnerIssuer: "https://accounts.example.com", LauncherAnnotation: "example.com/launcher",
		SessionLabel: "example.com/reservation", LegacyOwnerLabelCutover: &cutover,
	}
	for _, name := range []string{"launch", "session", "stream", "service-proxy"} {
		settings.Protection = append(settings.Protection, podperson.ProtectionPin{
			Policy:  podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 1},
			Binding: podperson.ResourcePin{Name: name + "-binding", UID: name + "-binding-uid", Generation: 1},
		})
	}
	for _, row := range []struct {
		name        string
		deleting    bool
		created, at time.Time
		wantPerson  string
		wantErr     error
	}{
		{name: "live original", wantPerson: "ada@example.com"},
		{name: "deleting original", deleting: true, wantErr: podperson.ErrPodGone},
		{name: "created at the cutover", created: cutover, wantErr: podperson.ErrLegacyOwnerLabelAfterCutover},
		{name: "read after the window closed", at: cutover.Add(8 * 24 * time.Hour), wantErr: podperson.ErrLegacyOwnerLabelRetired},
	} {
		t.Run(row.name, func(t *testing.T) {
			born, at := created, now
			if !row.created.IsZero() {
				born = row.created
			}
			if !row.at.IsZero() {
				at = row.at
			}
			metadata := map[string]any{
				"name":              adaPodName,
				"namespace":         "engineering",
				"uid":               adaPodUID,
				"labels":            map[string]string{podperson.OwnerLabel: "ada"},
				"creationTimestamp": born.Format(time.RFC3339),
			}
			if row.deleting {
				metadata["deletionTimestamp"] = at.Format(time.RFC3339)
			}
			worker := apiServer(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case http.MethodPost + " /apis/authentication.k8s.io/v1/tokenreviews":
					var review struct {
						Spec struct {
							Token     string   `json:"token"`
							Audiences []string `json:"audiences"`
						} `json:"spec"`
					}
					if err := json.NewDecoder(req.Body).Decode(&review); err != nil || review.Spec.Token != adaToken ||
						!slices.Equal(review.Spec.Audiences, []string{"agent-secrets", "broker-exchange"}) {
						t.Error("the worker received an unexpected TokenReview")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{"authenticated":true,"audiences":["broker-exchange"],
						"user":{"username":"` + session + `","uid":"sa-uid","extra":{"authentication.kubernetes.io/pod-name":["` + adaPodName + `"],
						"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}}}}`))
				case http.MethodGet + " /api/v1/namespaces/engineering/pods/" + adaPodName:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"apiVersion": "v1", "kind": "Pod", "metadata": metadata, "status": map[string]string{"phase": "Running"},
					})
				default:
					t.Errorf("the worker received an unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			p := newRig().persons
			p.Now = func() time.Time { return at }
			p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker, Settings: settings}}
			snapshot := p.Snapshot(cluster, session, "ada@example.com")
			person, _, gotBorn, err := p.LegacyPodForEnrollment(t.Context(), adaToken, adaPod(), snapshot)
			if person != row.wantPerson || !errors.Is(err, row.wantErr) {
				t.Fatalf("LegacyPodForEnrollment = %q, %v; want %q, %v", person, err, row.wantPerson, row.wantErr)
			}
			if row.wantErr != nil && !errors.Is(err, podperson.ErrNotRostered) && !errors.Is(err, podperson.ErrPodGone) {
				t.Errorf("LegacyPodForEnrollment = %v; a legacy refusal must stay ErrNotRostered", err)
			}
			if row.wantErr == nil && !gotBorn.Equal(born) {
				t.Errorf("LegacyPodForEnrollment creation time = %v; want %v", gotBorn, born)
			}
		})
	}
}

// TestLegacyWarnModeRecordsEachOwnerLabelAdmission: in a managed worker's legacy window, deny
// admits by owner label only a Pod created before the cutover, and warn admits a later one too,
// but only where Persons.UnprovenOwner records the admission. Each admission in either mode is
// recorded once, a failed record refuses it, and no mode admits after the window.
func TestLegacyWarnModeRecordsEachOwnerLabelAdmission(t *testing.T) {
	t.Parallel()
	cutover := time.Date(2030, time.January, 2, 0, 0, 0, 0, time.UTC)
	before, after, inWindow := cutover.Add(-time.Hour), cutover.Add(time.Hour), cutover.Add(2*time.Hour)
	recordFailed := errors.New("the audit row could not be written")
	for _, row := range []struct {
		name          string
		mode          string
		created, at   time.Time
		noRecorder    bool
		recordErr     error
		wantPerson    string
		wantErr       error
		wantRecorded  bool
		wantAfterward bool
	}{
		{name: "deny admits an earlier Pod and records it", mode: "", created: before, at: inWindow, wantPerson: "ada@example.com", wantRecorded: true},
		{name: "deny refuses a later Pod", mode: podperson.LegacyOwnerLabelDeny, created: after, at: inWindow, wantErr: podperson.ErrLegacyOwnerLabelAfterCutover},
		{name: "warn admits a later Pod and records it", mode: podperson.LegacyOwnerLabelWarn, created: after, at: inWindow, wantPerson: "ada@example.com", wantRecorded: true, wantAfterward: true},
		{name: "warn refuses a later Pod with no recorder", mode: podperson.LegacyOwnerLabelWarn, created: after, at: inWindow, noRecorder: true, wantErr: podperson.ErrLegacyOwnerLabelAfterCutover},
		{name: "warn refuses when the record fails", mode: podperson.LegacyOwnerLabelWarn, created: after, at: inWindow, recordErr: recordFailed, wantErr: recordFailed, wantRecorded: true, wantAfterward: true},
		{name: "warn refuses after the window", mode: podperson.LegacyOwnerLabelWarn, created: after, at: cutover.Add(8 * 24 * time.Hour), wantErr: podperson.ErrLegacyOwnerLabelRetired},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := podperson.ManagedSettings{
				Namespaces: []string{"engineering"}, Audience: "broker-exchange", NamePrefix: "managed-",
				ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
				OwnerIssuer: "https://accounts.example.com", LauncherAnnotation: "example.com/launcher",
				SessionLabel: "example.com/reservation", LegacyOwnerLabelCutover: &cutover, LegacyOwnerLabelMode: row.mode,
			}
			for _, name := range []string{"launch", "session", "stream", "service-proxy"} {
				settings.Protection = append(settings.Protection, podperson.ProtectionPin{
					Policy:  podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 1},
					Binding: podperson.ResourcePin{Name: name + "-binding", UID: name + "-binding-uid", Generation: 1},
				})
			}
			worker := apiServer(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case http.MethodPost + " /apis/authentication.k8s.io/v1/tokenreviews":
					_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{"authenticated":true,"audiences":["broker-exchange"],
						"user":{"username":"` + session + `","uid":"sa-uid","extra":{"authentication.kubernetes.io/pod-name":["` + adaPodName + `"],
						"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}}}}`))
				case http.MethodGet + " /api/v1/namespaces/engineering/pods/" + adaPodName:
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Pod", "status": map[string]string{"phase": "Running"},
						"metadata": map[string]any{
							"name": adaPodName, "namespace": "engineering", "uid": adaPodUID,
							"labels": map[string]string{podperson.OwnerLabel: "ada"}, "creationTimestamp": row.created.Format(time.RFC3339),
						}})
				default:
					t.Errorf("the worker received an unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			p := newRig().persons
			p.Now = func() time.Time { return row.at }
			p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker, Settings: settings}}
			var recorded []podperson.UnprovenOwnerUse
			if !row.noRecorder {
				p.UnprovenOwner = func(_ context.Context, use podperson.UnprovenOwnerUse) error {
					recorded = append(recorded, use)
					return row.recordErr
				}
			}
			snapshot := p.Snapshot(cluster, session, "ada@example.com")
			person, _, _, err := p.LegacyPodForEnrollment(t.Context(), adaToken, adaPod(), snapshot)
			if person != row.wantPerson || !errors.Is(err, row.wantErr) {
				t.Fatalf("LegacyPodForEnrollment = %q, %v; want %q, %v", person, err, row.wantPerson, row.wantErr)
			}
			// The enrollment's delivery (enroll's legacyOwnerDeadline) asks the same predicate, so it
			// admits a later Pod exactly where the admission's mode does.
			if warns := p.LegacyOwnerLabelWarns(cluster, session); warns != (row.mode == podperson.LegacyOwnerLabelWarn && !row.noRecorder) {
				t.Errorf("LegacyOwnerLabelWarns = %t for mode %q with a recorder %t", warns, row.mode, !row.noRecorder)
			}
			if !row.wantRecorded {
				if len(recorded) != 0 {
					t.Fatalf("the admission recorded %+v; want no record of a refused Pod", recorded)
				}
				return
			}
			wantMode := row.mode
			if wantMode == "" {
				wantMode = podperson.LegacyOwnerLabelDeny
			}
			want := podperson.UnprovenOwnerUse{
				Issuer: cluster, Namespace: "engineering", Pod: adaPodName, PodUID: adaPodUID, LabelOwner: "ada@example.com",
				Created: row.created, AfterCutover: row.wantAfterward, Mode: wantMode, WindowEnds: cutover.Add(7 * 24 * time.Hour),
			}
			if len(recorded) != 1 || !recorded[0].Created.Equal(want.Created) || !recorded[0].WindowEnds.Equal(want.WindowEnds) {
				t.Fatalf("the admission recorded %+v; want one record %+v", recorded, want)
			}
			recorded[0].Created, recorded[0].WindowEnds = want.Created, want.WindowEnds
			if recorded[0] != want {
				t.Errorf("the admission recorded %+v; want %+v", recorded[0], want)
			}
		})
	}
}

// TestVerifyHeldLegacyPodRefusesAPodOnlyAManagedEnrollmentReceivesFor: a credential delivery to a
// legacy enrollment reads its Pod, and refuses ErrManagedPodUnverified a Pod the worker's settings
// protect or one marked for an Engineering launch, as the Pod's admission refuses it. A plain Pod
// passes. A worker that protects any Pod needs the Pod's token for such a delivery
// (LegacyDeliveryNeedsProof); one that protects none does not.
func TestVerifyHeldLegacyPodRefusesAPodOnlyAManagedEnrollmentReceivesFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		annotations map[string]string
		want        error
	}{
		{name: "plain Pod", annotations: map[string]string{}},
		{name: "class annotation", annotations: map[string]string{"example.com/class": "personal"}, want: podperson.ErrManagedPodUnverified},
		{name: "launcher annotation", annotations: map[string]string{"example.com/launcher": "bob@example.com"}, want: podperson.ErrManagedPodUnverified},
		{name: "Engineering launch", annotations: map[string]string{"agent-session/launch-mode": podperson.EngineeringLoginService}, want: podperson.ErrManagedPodUnverified},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := podperson.ManagedSettings{
				Namespaces: []string{"engineering"}, Audience: "broker-exchange", NamePrefix: "managed-",
				ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
				OwnerIssuer: "https://accounts.example.com", LauncherAnnotation: "example.com/launcher",
			}
			var read atomic.Bool
			worker := apiServer(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case http.MethodPost + " /apis/authentication.k8s.io/v1/tokenreviews":
					_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{"authenticated":true,"audiences":["broker-exchange"],
						"user":{"username":"` + session + `","uid":"sa-uid","extra":{"authentication.kubernetes.io/pod-name":["` + adaPodName + `"],
						"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}}}}`))
				case http.MethodGet + " /api/v1/namespaces/engineering/pods/" + adaPodName:
					read.Store(true)
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Pod", "status": map[string]string{"phase": "Running"},
						"metadata": map[string]any{
							"name": adaPodName, "namespace": "engineering", "uid": adaPodUID,
							"labels": map[string]string{podperson.OwnerLabel: "ada"}, "annotations": row.annotations,
						}})
				default:
					t.Errorf("the worker received an unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			p := newRig().persons
			p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker, Settings: settings}}
			err := p.VerifyHeldLegacyPod(t.Context(), adaToken, adaPod())
			if !read.Load() {
				t.Fatalf("VerifyHeldLegacyPod = %v without reading the Pod; the case tests nothing", err)
			}
			if row.want == nil && err != nil || row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("VerifyHeldLegacyPod = %v; want %v", err, row.want)
			}
			if !p.LegacyDeliveryNeedsProof(cluster, session) {
				t.Error("a worker that protects Pods does not need the Pod's token for a legacy delivery")
			}
			p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker, Settings: podperson.ManagedSettings{Namespaces: []string{"engineering"}}}}
			if p.LegacyDeliveryNeedsProof(cluster, session) {
				t.Error("a worker that protects no Pod needs the Pod's token for a legacy delivery")
			}
		})
	}
}

// TestLaunchImagesBindsEachContainerOfARunningPod: Persons.LaunchImages answers each container,
// init and ephemeral container of the recipient's running Pod with its image digest, in order. It
// refuses a Pod that is not Running, a container with no digest (an ephemeral container added
// after the start among them), another Pod's UID and another worker's API.
func TestLaunchImagesBindsEachContainerOfARunningPod(t *testing.T) {
	t.Parallel()
	type container = map[string]string
	running := map[string]any{
		"spec": map[string]any{"containers": []container{{"name": "agent"}}, "initContainers": []container{{"name": "setup"}}},
		"status": map[string]any{"phase": "Running",
			"containerStatuses":     []container{{"name": "agent", "imageID": "registry.example.com/agent@sha256:1111"}},
			"initContainerStatuses": []container{{"name": "setup", "imageID": "registry.example.com/setup@sha256:2222"}}},
	}
	with := func(edit func(spec, status map[string]any)) map[string]any {
		spec, status := map[string]any{}, map[string]any{}
		for k, v := range running["spec"].(map[string]any) {
			spec[k] = v
		}
		for k, v := range running["status"].(map[string]any) {
			status[k] = v
		}
		edit(spec, status)
		return map[string]any{"spec": spec, "status": status}
	}
	for _, row := range []struct {
		name      string
		pod       map[string]any
		uid       string
		otherAPI  bool
		want      []string
		wantErr   error
		notWanted error
	}{
		{name: "running", pod: running, want: []string{"container agent=registry.example.com/agent@sha256:1111", "init setup=registry.example.com/setup@sha256:2222"}},
		{name: "pending", pod: with(func(_, status map[string]any) { status["phase"] = "Pending" }), wantErr: podperson.ErrManagedPodNotRunning},
		{name: "a container with no status", pod: with(func(spec, _ map[string]any) {
			spec["containers"] = []container{{"name": "agent"}, {"name": "sidecar"}}
		}), wantErr: podperson.ErrManagedPodNotRunning},
		{name: "an ephemeral container", pod: with(func(spec, _ map[string]any) {
			spec["ephemeralContainers"] = []container{{"name": "debugger"}}
		}), wantErr: podperson.ErrManagedPodNotRunning},
		{name: "another Pod", pod: running, uid: "replacement-uid", wantErr: podperson.ErrManagedPodUnverified, notWanted: podperson.ErrManagedPodNotRunning},
		{name: "another worker", pod: running, otherAPI: true, wantErr: podperson.ErrManagedPodUnverified, notWanted: podperson.ErrManagedPodNotRunning},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			worker := apiServer(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method+" "+req.URL.Path != http.MethodGet+" /api/v1/namespaces/engineering/pods/"+adaPodName {
					t.Errorf("the worker received an unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				uid := adaPodUID
				if row.uid != "" {
					uid = row.uid
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Pod", "spec": row.pod["spec"], "status": row.pod["status"],
					"metadata": map[string]any{"name": adaPodName, "namespace": "engineering", "uid": uid}})
			})
			p := newRig().persons
			p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker}}
			recipient := &podperson.Recipient{Owner: "ada@example.com", Launcher: "bob@example.com", Issuer: cluster,
				Namespace: "engineering", Pod: adaPodName, PodUID: adaPodUID, WorkerAPI: worker.URL}
			if row.otherAPI {
				recipient.WorkerAPI = "https://other-worker.example.com"
			}
			images, err := p.LaunchImages(t.Context(), recipient)
			if !slices.Equal(images, row.want) || !errors.Is(err, row.wantErr) || (row.notWanted != nil && errors.Is(err, row.notWanted)) {
				t.Fatalf("LaunchImages = %q, %v; want %q, %v", images, err, row.want, row.wantErr)
			}
		})
	}
	for _, row := range []struct {
		recipient *podperson.Recipient
		want      bool
	}{
		{&podperson.Recipient{Owner: "ada@example.com", Launcher: "bob@example.com"}, true},
		{&podperson.Recipient{Owner: "ada@example.com", Launcher: "Ada@Example.com"}, false},
		{&podperson.Recipient{Owner: "ada@example.com", Launcher: "bob@example.com", Engineering: podperson.EngineeringRecipient{Subject: "engineering-subject"}}, false},
		{nil, false},
	} {
		if got := row.recipient.Delegated(); got != row.want {
			t.Errorf("Delegated(%+v) = %v; want %v", row.recipient, got, row.want)
		}
	}
}

func TestRosteredIsTheIssuersRosteredNamespaces(t *testing.T) {
	r := newRig()
	for _, row := range []struct {
		issuer, subject string
		want            bool
	}{
		{cluster, session, true},
		{cluster, "system:serviceaccount:research:agent-session", true},
		{cluster, "system:serviceaccount:engineering:default", false},
		{cluster, "system:serviceaccount:engineering:fans", false},
		{otherIssuer, session, false},
		{cluster, "system:serviceaccount:trial:agent-session", false},
		{cluster, "system:serviceaccount:legion:agent-session", false},
		{cluster, "engineering:agent-session", false},
		{cluster, "system:serviceaccount:engineering", false},
	} {
		if got := r.persons.Rostered(row.issuer, row.subject); got != row.want {
			t.Errorf("Rostered(%s, %s) = %v, want %v", row.issuer, row.subject, got, row.want)
		}
	}
	var none *podperson.Persons
	if none.Rostered(cluster, session) {
		t.Error("nil Persons rosters an account; want none")
	}
}

func TestAdmitsIsTheRosterGroupNow(t *testing.T) {
	r := newRig()
	if !r.persons.Admits(cluster, session, "ada@example.com") {
		t.Fatal("Admits(engineering, ada) = false, want true")
	}
	if r.persons.Admits(cluster, session, "grace@example.com") {
		t.Error("Admits(engineering, grace) = true, want false: engineering's roster does not list her")
	}
	if r.persons.Admits(otherIssuer, session, "ada@example.com") {
		t.Error("Admits(another issuer's engineering, ada) = true, want false")
	}
	r.groups.Drop(engineering, "ada@example.com")
	if r.persons.Admits(cluster, session, "ada@example.com") {
		t.Error("Admits(engineering, ada) after the group dropped her = true, want false")
	}
	r.groups.Set(engineering, "ada@example.com")
	r.groups.MarkStale(engineering)
	if r.persons.Admits(cluster, session, "ada@example.com") {
		t.Error("Admits(engineering, ada) with a stale group = true, want false")
	}
}

func TestAdmitAnswersOnceWithItsReason(t *testing.T) {
	r := newRig()
	if err := r.persons.Admit(cluster, session, "ada@example.com"); err != nil {
		t.Fatalf("Admit(engineering, ada, listed) = %v, want nil", err)
	}
	check := func(name string, err, want error, says ...string) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("Admit(%s) = %v, want %v", name, err, want)
		}
		for _, word := range says {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("Admit(%s) = %q, want it to say %s", name, err, word)
			}
		}
	}
	notListed := r.persons.Admit(cluster, session, "grace@example.com")
	check("engineering, grace, not listed", notListed, podperson.ErrNotEntitled, engineering, `"engineering"`, "grace@example.com", "does not list")
	if errors.Is(notListed, podperson.ErrRosterUnavailable) {
		t.Errorf("Admit(engineering, grace, not listed) = %v; a fresh read's refusal is no ErrRosterUnavailable", notListed)
	}
	check("legion's agent-session", r.persons.Admit(cluster, "system:serviceaccount:legion:agent-session", "ada@example.com"), podperson.ErrNotRostered, `"legion"`)
	r.groups.MarkStale(engineering)
	stale := r.persons.Admit(cluster, session, "ada@example.com")
	check("engineering, ada, stale", stale, podperson.ErrRosterUnavailable, engineering, `"engineering"`, "ada@example.com")
	if errors.Is(stale, podperson.ErrNotEntitled) {
		t.Errorf("Admit(engineering, ada, stale) = %v; a stale read's refusal is no ErrNotEntitled", stale)
	}
}

func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	r := newRig()
	if !r.persons.Rostered(cluster, session) || r.persons.NotRostered(cluster, session) != "" {
		t.Fatalf("Rostered(engineering's agent-session, no Named) = %v, %q; want a person's pod's account", r.persons.Rostered(cluster, session), r.persons.NotRostered(cluster, session))
	}
	if person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod()); err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod, no Named) = %q, %v; want ada@example.com", person, err)
	}
	const why = "BROKER_SERVICES binds it to the service legion-daemon"
	r.persons.Named = map[string]string{session: why}
	if r.persons.Rostered(cluster, session) {
		t.Error("Rostered(an account a setting names) = true, want false")
	}
	if got := r.persons.NotRostered(cluster, session); got != why {
		t.Errorf("NotRostered(an account a setting names) = %q, want the setting's reason", got)
	}
	reviews := len(r.cluster.reviewed)
	person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod())
	if !errors.Is(err, podperson.ErrNotRostered) || person != "" || !strings.Contains(err.Error(), why) {
		t.Fatalf("PersonOfPod(ada's pod, its account bound by BROKER_SERVICES) = %q, %v; want no person and ErrNotRostered saying %q", person, err, why)
	}
	if len(r.cluster.reviewed) != reviews {
		t.Errorf("PersonOfPod asked the cluster about an account a setting names; want no TokenReview")
	}
	if got := r.persons.NotRostered(cluster, "system:serviceaccount:legion:agent-session"); !strings.Contains(got, `"legion"`) {
		t.Errorf("NotRostered(a namespace no roster names, no setting naming it) = %q, want the roster's reason", got)
	}
}

func TestRosterGroupsIsEachGroupOnce(t *testing.T) {
	rosters := map[string]string{"engineering": engineering, "research": research, "platform": engineering}
	if got, want := podperson.RosterGroups(rosters), []string{engineering, research}; !slices.Equal(got, want) {
		t.Fatalf("RosterGroups(%v) = %v, want %v", rosters, got, want)
	}
}

func TestParseRosters(t *testing.T) {
	got, err := podperson.ParseRosters(" engineering=" + engineering + "\nresearch=" + research + " ")
	if err != nil || len(got) != 2 || got["engineering"] != engineering || got["research"] != research {
		t.Fatalf("ParseRosters = %v, %v; want engineering and research", got, err)
	}
	if got, err := podperson.ParseRosters(""); err != nil || got != nil {
		t.Fatalf("ParseRosters(\"\") = %v, %v; want nil", got, err)
	}
	for _, row := range []struct{ value, says string }{
		{"engineering", "<namespace>=<group address>"},
		{"engineering=" + engineering + "=x", "<namespace>=<group address>"},
		{"=" + engineering, "<namespace>=<group address>"},
		{"Engineering=" + engineering, "names no Kubernetes namespace"},
		{"engineering=Engineering@example.com", "lowercase email"},
		{"engineering=group:" + engineering, "lowercase email"},
		{"engineering=" + engineering + " engineering=" + research, "twice"},
		{"trial=trial@example.com", "trial"},
	} {
		if _, err := podperson.ParseRosters(row.value); err == nil || !strings.Contains(err.Error(), podperson.RosterSetting) || !strings.Contains(err.Error(), row.says) {
			t.Errorf("ParseRosters(%q) = %v; want a refusal naming %s and saying %q", row.value, err, podperson.RosterSetting, row.says)
		}
	}
}
