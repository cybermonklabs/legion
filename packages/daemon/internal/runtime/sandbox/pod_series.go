package sandbox

import (
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"k8s.io/apimachinery/pkg/types"
	corev1 "k8s.io/api/core/v1"
)

type podSeries struct {
	mu sync.Mutex
	reg *metrics.Registry
	byName map[string]*podStartSeries
	byUID map[string]*podStartSeries
	roles map[claim.Token]*roleStartSeries
	bound time.Duration
}

type podStartSeries struct {
	created time.Time
	uid string
	owner types.UID
	stages map[string]bool
	outcome bool
	registered bool
	timer *time.Timer
}

type roleStartSeries struct {
	uid, kind string
	at, registration time.Time
	written bool
}

type launchSeriesKey struct{}
type launchSeries struct { began, created time.Time }

func (r *Runtime) Registered(podUID string, token claim.Token) {
	r.podSeries.registered(podUID, token, r.now())
}

func (s *podSeries) created(name string, owner types.UID, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byName == nil { s.byName = make(map[string]*podStartSeries) }
	if old := s.byName[name]; old != nil {
		if old.timer != nil { old.timer.Stop() }
		delete(s.byUID, old.uid)
	}
	p := &podStartSeries{created: at, owner: owner, stages: make(map[string]bool)}
	s.byName[name] = p
}

func (s *podSeries) observePod(pod *corev1.Pod) {
	if pod == nil || pod.UID == "" { return }
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.byName[pod.Name]
	if p == nil || (p.uid != "" && p.uid != string(pod.UID)) { return }
	if p.owner != "" && !ownedBy(pod, p.owner) { return }
	if p.uid == "" {
		p.uid = string(pod.UID)
		if s.byUID == nil { s.byUID = make(map[string]*podStartSeries) }
		s.byUID[p.uid] = p
		if s.bound > 0 {
			p.timer = time.AfterFunc(max(time.Until(p.created.Add(s.bound)), 0), func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if !p.outcome { p.outcome = true; s.reg.PodStarted("timed_out") }
			})
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Status != corev1.ConditionTrue || condition.LastTransitionTime.IsZero() { continue }
		stage := ""
		switch condition.Type {
		case corev1.PodScheduled: stage = "scheduled"
		case corev1.PodInitialized: stage = "initialized"
		case corev1.ContainersReady: stage = "containers_ready"
		}
		if stage != "" && !p.stages[stage] {
			p.stages[stage] = true
			s.reg.PodStartStage(stage, max(condition.LastTransitionTime.Time.Sub(p.created), 0))
		}
		if stage == "containers_ready" && !p.outcome {
			p.outcome = true
			if p.timer != nil { p.timer.Stop() }
			s.reg.PodStarted("started")
		}
	}
	if pod.Status.Phase == corev1.PodFailed && !p.outcome {
		p.outcome = true
		if p.timer != nil { p.timer.Stop() }
		s.reg.PodStarted("failed")
	}
}

func (s *podSeries) hello(uid string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.byUID[uid]; p != nil && !p.stages["launcher_hello"] {
		p.stages["launcher_hello"] = true
		s.reg.PodStartStage("launcher_hello", max(at.Sub(p.created), 0))
	}
}

func (s *podSeries) beginRoleStart(uid string, token claim.Token, kind string, at time.Time) func(bool) {
	s.mu.Lock()
	if s.roles == nil { s.roles = make(map[claim.Token]*roleStartSeries) }
	role := &roleStartSeries{uid: uid, kind: kind, at: at}
	s.roles[token] = role
	s.mu.Unlock()
	return func(written bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.roles[token] != role { return }
		if !written { delete(s.roles, token); return }
		role.written = true
		if !role.registration.IsZero() {
			delete(s.roles, token)
			s.reg.RoleStart(role.kind, max(role.registration.Sub(role.at), 0))
		}
	}
}

func (s *podSeries) registered(uid string, token claim.Token, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.byUID[uid]; p != nil && !p.registered {
		p.registered = true
		s.reg.PodFirstRegistration(max(at.Sub(p.created), 0))
	}
	if role, ok := s.roles[token]; ok && role.uid == uid {
		if !role.written { role.registration = at; return }
		delete(s.roles, token)
		s.reg.RoleStart(role.kind, max(at.Sub(role.at), 0))
	}
}

func (s *podSeries) gone(pod *corev1.Pod) {
	if pod == nil { return }
	s.mu.Lock()
	defer s.mu.Unlock()
	uid := string(pod.UID)
	p := s.byUID[uid]
	if p == nil { return }
	if p.timer != nil { p.timer.Stop() }
	delete(s.byUID, uid)
	if s.byName[pod.Name] == p { delete(s.byName, pod.Name) }
	for token, role := range s.roles { if role.uid == uid { delete(s.roles, token) } }
}
