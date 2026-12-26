package sandbox

import (
	"cmp"
	"context"
	"maps"
	"regexp"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const endReadingRecordLife = 10 * time.Minute

const deletedByAnother = "the pod was being deleted with no act of the daemon's to account for it"

var clusterEndedReasons = []string{"Terminated", "NodeShutdown", "Preempted"}

const evictedReason = "Evicted"

const evictedForItsOwnUse = "the kubelet evicted the pod with no DisruptionTarget condition: over a limit of its own, refused at admission, or for node pressure, its message naming no container of the pod over its request"

var evictedOverRequest = map[runtime.DeathCauseKind]string{
	runtime.DeathMemoryRequest: "the kubelet evicted the pod for node memory pressure, its message naming a container of the pod over its memory request",
	runtime.DeathDiskRequest:   "the kubelet evicted the pod for node disk pressure, its message naming a container of the pod over its ephemeral-storage request",
}

var containerOverRequest = regexp.MustCompile(`Container ([^ ]+) was using ([^ ,]+), request is ([^ ,]+), has larger consumption of (memory|ephemeral-storage)\.(?: |$)`)

func overRequest(pod *corev1.Pod) runtime.DeathCause {
	if pod.Status.Reason != evictedReason || disruptionTargetOf(pod) == nil {
		return runtime.DeathCause{}
	}
	return namedOverRequest(pod)
}

func namedOverRequest(pod *corev1.Pod) runtime.DeathCause {
	for _, named := range containerOverRequest.FindAllStringSubmatch(pod.Status.Message, -1) {
		if !specContainer(pod, named[1]) {
			continue
		}
		use, useErr := resource.ParseQuantity(named[2])
		request, requestErr := resource.ParseQuantity(named[3])
		if useErr != nil || requestErr != nil || use.Cmp(request) <= 0 {
			continue
		}
		kind := runtime.DeathMemoryRequest
		if named[4] == string(corev1.ResourceEphemeralStorage) {
			kind = runtime.DeathDiskRequest
		}
		return runtime.DeathCause{Kind: kind, Container: named[1], Use: use.Value(), Request: request.Value()}
	}
	return runtime.DeathCause{}
}

func specContainer(pod *corev1.Pod, name string) bool {
	named := func(c corev1.Container) bool { return c.Name == name }
	return slices.ContainsFunc(pod.Spec.Containers, named) || slices.ContainsFunc(pod.Spec.InitContainers, named)
}

func selfEvictedCause(pod *corev1.Pod) runtime.DeathCause {
	if cause := namedOverRequest(pod); cause.Kind != "" {
		return cause
	}
	return diskEviction(pod)
}

var diskLimitSentences = []*regexp.Regexp{
	regexp.MustCompile(`Pod ephemeral local storage usage exceeds the total limit of containers ([^ ]+)\.(?: |$)`),
	regexp.MustCompile(`Container [^ ]+ exceeded its local ephemeral storage limit "([^"]+)"\.(?: |$)`),
	regexp.MustCompile(`Usage of EmptyDir volume "[^"]*" exceeds the limit "([^"]+)"\.(?: |$)`),
}

func diskEviction(pod *corev1.Pod) runtime.DeathCause {
	diskEnd := false
	for _, sentence := range diskLimitSentences {
		named := sentence.FindStringSubmatch(pod.Status.Message)
		if named == nil {
			continue
		}
		if limit, err := resource.ParseQuantity(named[1]); err == nil && limit.Sign() > 0 {
			return runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: limit.Value(), TestDatabaseCounted: testDatabaseCounted(pod)}
		}
		diskEnd = true
	}
	if !diskEnd {
		return runtime.DeathCause{}
	}
	if limit := specDiskLimit(pod); limit > 0 {
		return runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: limit, TestDatabaseCounted: testDatabaseCounted(pod)}
	}
	return runtime.DeathCause{}
}

func testDatabaseCounted(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
		return v.Name == testPGVolume && v.EmptyDir != nil
	})
}

func specDiskLimit(pod *corev1.Pod) int64 {
	var total int64
	for _, c := range pod.Spec.Containers {
		total += c.Resources.Limits.StorageEphemeral().Value()
	}
	for _, c := range pod.Spec.InitContainers {
		total = max(total, c.Resources.Limits.StorageEphemeral().Value())
	}
	return total
}

const terminalWithNoClusterEnd = "the pod was terminal and its status names no end the cluster made"

func disruption(pod *corev1.Pod) (cause, reason string, ok bool) {
	if c := disruptionTargetOf(pod); c != nil {
		return "the cluster marked the pod a disruption target", c.Reason, true
	}
	if slices.Contains(clusterEndedReasons, pod.Status.Reason) {
		return "the cluster ended the pod", pod.Status.Reason, true
	}
	return "", "", false
}

func disruptionTargetOf(pod *corev1.Pod) *corev1.PodCondition {
	if c := podCondition(pod, corev1.DisruptionTarget); c != nil && c.Status == corev1.ConditionTrue {
		return c
	}
	return nil
}

func selfEvicted(pod *corev1.Pod) bool {
	return pod.Status.Reason == evictedReason && disruptionTargetOf(pod) == nil
}

type intendedEnd struct {
	act string
	at  time.Time
}

func (e intendedEnd) expired(now time.Time) bool {
	return now.Sub(e.at) >= endReadingRecordLife
}

type endReading struct {
	reading runtime.PodEndReading
	words   string
	reason  string
	death   runtime.DeathCause
	name    string
	goneAt  time.Time
	told    bool
}

func (e endReading) expired(now time.Time) bool {
	return !e.goneAt.IsZero() && now.Sub(e.goneAt) >= endReadingRecordLife
}

func (e endReading) sameReading(o endReading) bool {
	return e.reading == o.reading && e.words == o.words && e.death == o.death
}

func (e endReading) detail() string {
	if e.reason == "" {
		return e.words
	}
	return e.words + " (" + e.reason + ")"
}

func (r *Runtime) meanToEndPod(uid, act string) {
	if uid == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneEndReadings()
	r.intendedEnds[uid] = intendedEnd{act: act, at: r.now()}
}

func (r *Runtime) meanToEndPodOf(ctx context.Context, s *sandbox, act string) {
	if s == nil || r.meanToEndStoredPodOf(s, act) {
		return
	}
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		r.log.Warn("sandbox runtime: could not read the pod an act of the daemon's is about to end; its end is not recorded as the daemon's own",
			"sandbox", s.Name, "uid", s.UID, "act", act, "error", err)
		return
	}
	if ownedBy(pod, s.UID) {
		r.meanToEndPod(string(pod.UID), act)
	}
}

func (r *Runtime) meanToEndStoredPodOf(s *sandbox, act string) bool {
	if s == nil {
		return false
	}
	pod := r.viewOf(s.Name, s).pod
	if pod == nil {
		return false
	}
	r.meanToEndPod(string(pod.UID), act)
	return true
}

func (r *Runtime) takeIntendedEnd(uid string) (string, bool) {
	intended, ok := r.intendedEnds[uid]
	delete(r.intendedEnds, uid)
	if !ok || intended.expired(r.now()) {
		return "", false
	}
	return intended.act, true
}

func (r *Runtime) pruneEndReadings() {
	now := r.now()
	maps.DeleteFunc(r.intendedEnds, func(_ string, e intendedEnd) bool { return e.expired(now) })
	for uid, e := range r.endReadings {
		switch {
		case e.expired(now):
			delete(r.endReadings, uid)
		case e.goneAt.IsZero():
			if pod := r.storedPod(e.name); pod == nil || string(pod.UID) != uid {
				e.goneAt = now
				r.endReadings[uid] = e
			}
		}
	}
}

func (r *Runtime) captureEndReading(pod *corev1.Pod, gone bool) {
	uid := string(pod.UID)
	if uid == "" || !podEnding(pod, gone) {
		return
	}
	r.pruneEndReadings()
	held, read := r.endReadings[uid]
	if gone && held.goneAt.IsZero() {
		held.goneAt = r.now()
	}
	if read && held.reading != "" {
		r.endReadings[uid] = held
		return
	}
	var act string
	intended := false
	if !read {
		act, intended = r.takeIntendedEnd(uid)
	}
	end := readEndReading(pod, act, intended)
	end.name, end.goneAt = pod.Name, held.goneAt
	if read && end.sameReading(held) {
		r.endReadings[uid] = held
		return
	}
	end.told = r.logEndReading(uid, end)
	r.endReadings[uid] = end
}

func readEndReading(pod *corev1.Pod, act string, intended bool) endReading {
	var end endReading
	cause, reason, disrupted := disruption(pod)
	ownUse := overRequest(pod)
	switch {
	case intended:
		end.reading, end.words, end.reason = runtime.PodEndOurs, act, pod.Status.Reason
	case ownUse.Kind != "":
		end.words, end.reason, end.death = evictedOverRequest[ownUse.Kind], reason, ownUse
	case disrupted:
		end.reading, end.words, end.reason = runtime.PodEndNotOurs, cause, reason
	case terminal(pod) && selfEvicted(pod):
		end.reason, end.death = pod.Status.Reason, selfEvictedCause(pod)
		end.words = cmp.Or(evictedOverRequest[end.death.Kind], evictedForItsOwnUse)
	case terminal(pod):
		end.words, end.reason = terminalWithNoClusterEnd, pod.Status.Reason
	case pod.DeletionTimestamp != nil:
		end.reading, end.words = runtime.PodEndNotOurs, deletedByAnother
	}
	return end
}

func podEnding(pod *corev1.Pod, gone bool) bool {
	return gone || pod.DeletionTimestamp != nil || terminal(pod)
}

const endReadingLine = "sandbox runtime: read what ended a watched pod"

func (r *Runtime) logEndReading(uid string, end endReading) bool {
	if end.reading == "" {
		return false
	}
	var ended []string
	for token, loc := range r.watch {
		if loc.Sandbox == nil || loc.Sandbox.PodUID != uid {
			continue
		}
		if slot, ok := token.Slot(); ok {
			ended = append(ended, string(slot))
		}
	}
	if len(ended) == 0 {
		return false
	}
	slices.Sort(ended)
	write := r.log.Info
	if end.reading == runtime.PodEndNotOurs {
		write = r.log.Warn
	}
	write(endReadingLine, "pod", end.name, "uid", uid, "reading", string(end.reading),
		"cause", end.words, "reason", end.reason, "ended", ended)
	return true
}

func (r *Runtime) tellEndReadings() {
	now := r.now()
	for uid, end := range r.endReadings {
		if end.told || end.expired(now) {
			continue
		}
		if r.logEndReading(uid, end) {
			end.told = true
			r.endReadings[uid] = end
		}
	}
}

func (r *Runtime) endReadingOf(uid string) (endReading, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	end, ok := r.endReadings[uid]
	if !ok || (end.reading == "" && end.death.Kind == "") || end.expired(r.now()) {
		return endReading{}, false
	}
	return end, true
}

// The informer can publish a terminal pod in its store before the event
// handler transfers the pending replacement into the end reading.
func (r *Runtime) roundReplacementRecorded(uid string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if end, read := r.endReadings[uid]; read && !end.expired(now) {
		return end.reading == runtime.PodEndOurs && end.words == roundReplacementAct
	}
	intended, planned := r.intendedEnds[uid]
	return planned && intended.act == roundReplacementAct && !intended.expired(now)
}
