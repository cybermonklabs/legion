//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	replacementSetup   = 30 * time.Second
	replacementWithin  = 10 * time.Second
	replacementSending = 14 * time.Second
	replacementWatched = 20 * time.Second
)

var replacementParts = []string{
	"relay", "session consumer", "marker", "reconnect hook", "connection closed", "authorization",
	"envoy nats re", "listener lease", "durable receiving",
}

type replacementRig struct {
	pods      []*mpPod
	serving   *mpNATSSession
	publisher *mpPublisher
}

type replacementRigRole struct {
	tries   int
	last    string
	claimed time.Time
	sent    int
	arrived time.Time
}

func replacementTime(line string) (time.Time, bool) {
	var record struct {
		Time time.Time `json:"ts"`
	}
	if json.Unmarshal([]byte(line), &record) == nil && !record.Time.IsZero() {
		return record.Time, true
	}
	const layout = "2006/01/02 15:04:05"
	if len(line) < len(layout) {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(layout, line[:len(layout)], time.Local)
	return at, err == nil
}

func (r *replacementRig) logLines(t *testing.T, origin time.Time) {
	t.Helper()
	for _, pod := range r.pods {
		for line := range strings.SplitSeq(pod.Output.String(), "\n") {
			lower := strings.ToLower(line)
			if !slices.ContainsFunc(replacementParts, func(part string) bool { return strings.Contains(lower, part) }) {
				continue
			}
			when := "       ?"
			if at, ok := replacementTime(line); ok {
				when = fmt.Sprintf("%+8.2f", at.Sub(origin).Seconds())
			}
			t.Logf("replacement log %s s %s %s", when, pod.instance, strings.TrimSpace(line))
		}
	}
}

func (r *replacementRig) logHealth(t *testing.T, replaced time.Time) {
	t.Helper()
	for _, pod := range r.pods {
		code, body := pod.health()
		t.Logf("replacement health %+.1f s %s /healthz = %d %q role %q receive %q error %q",
			time.Since(replaced).Seconds(), pod.instance, code, body.Status, body.Role, body.Receive, body.Error)
	}
}

func (r *replacementRig) watchConsumers(t *testing.T, sessions []string) func() map[string][]mpConsumerRead {
	reads := map[string][]mpConsumerRead{}
	ended, returned := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(returned)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			for _, sessionID := range sessions {
				name, _ := bus.SessionConsumerName(sessionID)
				if info, err := r.publisher.client.JS().ConsumerInfo(bus.Stream, name); err == nil {
					reads[sessionID] = append(reads[sessionID], mpConsumerRead{
						at: time.Now(), created: info.Created, floor: info.AckFloor.Stream, delivered: info.Delivered.Stream, open: info.NumAckPending,
					})
				}
			}
			select {
			case <-ended:
				return
			case <-ticker.C:
			}
		}
	}()
	end := sync.OnceValue(func() map[string][]mpConsumerRead {
		close(ended)
		<-returned
		return reads
	})
	t.Cleanup(func() { end() })
	return end
}

func (r *replacementRig) mainLogged(pod *mpPod, what string) bool {
	return lineWith(pod.Output.String(), what, `name="`+mpReceiveConnection(pod.instance)+`"`) != ""
}

func (r *replacementRig) allLogged(what string) bool {
	return !slices.ContainsFunc(r.pods, func(pod *mpPod) bool { return !r.mainLogged(pod, what) })
}

func (r *replacementRig) exited() string {
	for _, pod := range r.pods {
		select {
		case <-pod.Exited:
			return pod.instance
		default:
		}
	}
	return ""
}

func (r *replacementRig) lastOf(sessionID string) string {
	last, newest := "nothing", time.Time{}
	for _, pod := range r.pods {
		for line := range strings.SplitSeq(pod.Output.String(), "\n") {
			var record struct {
				Time      time.Time `json:"ts"`
				Msg       string    `json:"msg"`
				SessionID string    `json:"session_id"`
				Error     string    `json:"error"`
			}
			if json.Unmarshal([]byte(line), &record) != nil || record.SessionID != sessionID ||
				!strings.HasPrefix(record.Msg, "session relay") || record.Time.Before(newest) {
				continue
			}
			last, newest = fmt.Sprintf("%s: %s (%s)", pod.instance, record.Msg, record.Error), record.Time
		}
	}
	return last
}

func (r *replacementRig) arrival(sessionID string, messages []mpMessage) (mpMessage, time.Time) {
	var first mpMessage
	var at time.Time
	for _, m := range messages {
		if taken, ok := r.serving.first(sessionID, m.event); ok && (at.IsZero() || taken.Before(at)) {
			first, at = m, taken
		}
	}
	return first, at
}

func (r *replacementRig) active() (pod *mpPod, said string) {
	for _, pod := range r.pods {
		if _, body := pod.health(); body.Role == listenerwire.RoleActive {
			return pod, "the active pod"
		}
	}
	return r.pods[0], "no pod says that it is active"
}

func (r *replacementRig) claim(sessionID, role string, until time.Time) replacementRigRole {
	got := replacementRigRole{last: "no claim was sent"}
	var tried time.Time
	var sent []mpMessage
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(until) {
		switch {
		case got.claimed.IsZero():
			if time.Since(tried) < 500*time.Millisecond {
				break
			}
			pod, said := r.active()
			answer := pod.call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
			tried = time.Now()
			got.tries++
			got.last = fmt.Sprintf("%s (%s) answered %d after %s: %.300s %v", pod.instance, said, answer.status,
				answer.took.Round(time.Millisecond), strings.TrimSpace(answer.body), answer.err)
			if answer.status == http.StatusOK {
				got.claimed = tried
			}
		case len(sent) == 0 || time.Since(sent[len(sent)-1].published) >= time.Second:
			m, err := r.publisher.publishOn(mpTarget{topic: contracts.RoleTopicPrefix + role, session: "role " + role})
			if err != nil {
				got.last = err.Error()
				return got
			}
			sent = append(sent, m)
			got.sent = len(sent)
		}
		if _, at := r.arrival(sessionID, sent); !at.IsZero() {
			got.arrived = at
			return got
		}
		<-ticker.C
	}
	return got
}

func TestTwoPodsLiveSessionsReceiveWhileTheInterestWatchCannotReopen(t *testing.T) {
	binary := cmdtest.Build(t, "envoy-listener")
	for _, row := range []struct {
		name         string
		unwatched    bool
		rolesRefused bool
	}{
		{name: "every hook succeeds"},
		{name: "the interest cache cannot watch again", unwatched: true},
		{name: "the role bucket refuses STREAM.INFO", rolesRefused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			user := testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, mpMachine)}
			_, spare := testnats.User(t)
			other := testnats.GrantedUser{Public: spare, Grant: user.Grant}
			back := user
			if row.unwatched {
				back.Grant.Publish.Allow = slices.DeleteFunc(slices.Clone(user.Grant.Publish.Allow), func(subject string) bool {
					return strings.Contains(subject, "CONSUMER.CREATE.KV_envoy_interests")
				})
				if len(back.Grant.Publish.Allow) == len(user.Grant.Publish.Allow) {
					t.Fatalf("the grant names no watch of the interest bucket: %q", user.Grant.Publish.Allow)
				}
			}
			const roleInfo = "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket
			if row.rolesRefused {
				back.Grant.Publish.Allow = slices.DeleteFunc(slices.Clone(user.Grant.Publish.Allow), func(subject string) bool {
					return subject == roleInfo
				})
				if len(back.Grant.Publish.Allow) == len(user.Grant.Publish.Allow) {
					t.Fatalf("the grant names no open of the role bucket: %q", user.Grant.Publish.Allow)
				}
			}
			granted := testnats.StartGranted(t, user, other)
			bustest.ProvisionURL(t, granted.AdminURL, 1)
			mpSeeds.Store(granted.AdminURL, seed)
			t.Cleanup(func() { mpSeeds.Delete(granted.AdminURL) })

			r := &replacementRig{}
			origin := time.Now()
			defer func() { r.logLines(t, origin) }()
			start := func(instance string) *mpPod {
				pod := mpStartPodAt(t, binary, granted.AdminURL, granted.URL(), instance)
				r.pods = append(r.pods, pod)
				return pod
			}
			a := start("pod-a")
			if !testwait.Holds(replacementSetup, 100*time.Millisecond, a.active) {
				t.Fatalf("pod-a is not the active pod %s after its start", replacementSetup)
			}
			b := start("pod-b")
			if !testwait.Holds(replacementSetup, 100*time.Millisecond, b.standby) {
				t.Fatalf("pod-b is not the standby %s after its start", replacementSetup)
			}

			sessions := []string{"ses_replacement_one", "ses_replacement_two"}
			const holder, holderBefore = "ses_replacement_role", "ses_replacement_before"
			r.serving = mpStartNATSSessions(t, granted.AdminURL)
			for _, sessionID := range append([]string{holder, holderBefore}, sessions...) {
				a.registerNATS(t, r.serving, sessionID)
			}
			r.publisher = mpConnectPublisher(t, granted.AdminURL)
			stop := r.publisher.everyOn(250*time.Millisecond, mpInbox(sessions[0]), mpInbox(sessions[1]))
			if !testwait.Holds(replacementSetup, 50*time.Millisecond, func() bool {
				return !slices.ContainsFunc(sessions, func(sessionID string) bool { return r.serving.framesTo(sessionID) < 4 })
			}) {
				t.Fatal("the sessions did not get their first messages before the fault")
			}
			if before := r.claim(holderBefore, "replacement-role-before", time.Now().Add(replacementWithin)); before.arrived.IsZero() {
				t.Fatalf("before the fault, a message to a claimed role did not reach its holder: %d claims, last %s, %d messages sent", before.tries, before.last, before.sent)
			}

			consumerReads := r.watchConsumers(t, sessions)
			refused := time.Now()
			granted.Regrant(t, other)
			const refusedRedial, closed = "envoy nats reconnect attempt failed", "envoy nats connection closed"
			if !testwait.Holds(45*time.Second, 20*time.Millisecond, func() bool { return r.allLogged(refusedRedial) }) {
				t.Fatalf("the server refused the main connection's login of pod-a %t, pod-b %t, want both", r.mainLogged(a, refusedRedial), r.mainLogged(b, refusedRedial))
			}
			admitted := time.Now()
			granted.Regrant(t, back, other)
			replaced := time.Now()
			origin = replaced
			claimHolder, claimRole := holder, "replacement-role"
			if row.unwatched {
				claimHolder, claimRole = holderBefore, "replacement-role-before"
			}
			var claimed chan replacementRigRole
			if !row.rolesRefused {
				claimed = make(chan replacementRigRole, 1)
				go func() { claimed <- r.claim(claimHolder, claimRole, replaced.Add(replacementSending)) }()
			}
			if row.rolesRefused {
				for _, pod := range r.pods {
					if !testwait.Holds(time.Until(replaced.Add(replacementWithin)), 100*time.Millisecond, func() bool {
						return lineWith(pod.Output.String(), "envoy nats async error", `name="`+mpReceiveConnection(pod.instance)+`"`,
							"Permissions Violation for Publish", roleInfo) != ""
					}) {
						t.Fatalf("%s's main connection logged no refusal of %s. The role bucket fault did not activate.", pod.instance, roleInfo)
					}
				}
				const topic = "notifications.replacement.copy"
				interest := r.publisher.stored(t, bus.InterestBucket, holder)
				topics, _ := interest["topics"].([]any)
				interest["topics"] = append(topics, topic)
				value, err := json.Marshal(interest)
				if err != nil {
					t.Fatalf("encode the interest written after the replacement: %v", err)
				}
				interests, err := r.publisher.client.JS().KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatalf("open the interest bucket after the replacement: %v", err)
				}
				if _, err := interests.Put(holder, value); err != nil {
					t.Fatalf("write the interest after the replacement: %v", err)
				}
				for _, pod := range r.pods {
					if !testwait.Holds(time.Until(replaced.Add(replacementWithin)), 100*time.Millisecond, func() bool {
						answer := pod.call(http.MethodGet, "/v1/interests/?subject="+topic, "")
						var listed []struct {
							SessionID string `json:"session_id"`
						}
						return answer.err == nil && answer.status == http.StatusOK &&
							json.Unmarshal([]byte(answer.body), &listed) == nil && len(listed) == 1 && listed[0].SessionID == holder
					}) {
						t.Errorf("%s's interest copy did not follow an interest written after the replacement within %s while the role bucket refused STREAM.INFO", pod.instance, replacementWithin)
					}
				}
			}

			gone := func() bool { return r.exited() != "" }
			testwait.Holds(time.Until(replaced.Add(replacementWithin)), 100*time.Millisecond, gone)
			r.logHealth(t, replaced)
			testwait.Holds(time.Until(replaced.Add(replacementSending)), 100*time.Millisecond, gone)
			stop()
			testwait.Holds(time.Until(replaced.Add(replacementWatched)), 100*time.Millisecond, gone)
			r.logHealth(t, replaced)
			t.Logf("the fault began %.1f s before the replacement", replaced.Sub(refused).Seconds())

			if pod := r.exited(); pod != "" {
				t.Errorf("%s ended within %s of the replacement", pod, time.Since(replaced).Round(time.Second))
			}
			if (row.unwatched || row.rolesRefused) && (!r.mainLogged(a, "envoy nats reconnect hook failed") || !r.mainLogged(b, "envoy nats reconnect hook failed")) {
				t.Fatal("both reconnect hooks must fail, so a successful hook cannot hide the fault")
			}
			if r.mainLogged(a, closed) || r.mainLogged(b, closed) {
				t.Fatalf("a refused login closed the main connection of pod-a %t, pod-b %t, want it kept", r.mainLogged(a, closed), r.mainLogged(b, closed))
			}
			if sessionsAgain, publisherAgain := r.serving.conn.Stats().Reconnects, r.publisher.client.Connection().Stats().Reconnects; sessionsAgain != 0 || publisherAgain != 0 {
				t.Fatalf("the sessions' connection was replaced %d times and the publisher's %d times", sessionsAgain, publisherAgain)
			}

			var again []string
			for _, sessionID := range sessions {
				after := mpTo(r.publisher.since(replaced), sessionID)
				m, at := r.arrival(sessionID, after)
				if at.IsZero() {
					t.Errorf("%s got none of the %d messages published after the replacement in %s, want one within %s; the last line about its relay is %s",
						sessionID, len(after), replacementWatched, replacementWithin, r.lastOf(sessionID))
					continue
				}
				again = append(again, sessionID)
				took := at.Sub(replaced)
				t.Logf("replacement session %s got %s, published %+.2f s, %.2f s after the replacement", sessionID, m.event, m.published.Sub(replaced).Seconds(), took.Seconds())
				if took > replacementWithin {
					t.Errorf("%s got its first message published after the replacement %.1f s after it, want within %s; the last line about its relay is %s",
						sessionID, took.Seconds(), replacementWithin, r.lastOf(sessionID))
				}
			}
			owed := mpTo(r.publisher.all(), again...)
			outputs := make([]string, len(r.pods))
			for index, pod := range r.pods {
				outputs[index] = pod.Output.String()
			}
			reads, counts := consumerReads(), r.serving.counts()
			var stored map[string]uint64
			judged := slices.DeleteFunc(slices.Clone(owed), func(m mpMessage) bool {
				if counts[m.event] != 2 {
					return false
				}
				if stored == nil {
					stored, _ = mpStreamReads(granted.AdminURL)
				}
				reason, permitted := r.serving.permittedRepeat(m, mpTo(owed, m.session), stored, admitted, reads[m.session])
				t.Logf("replacement repeat of %s to %s, permitted %t: %s", m.event, m.session, permitted, reason)
				return permitted
			})
			wrong, resent := r.serving.notOnceUnlessResent(judged, outputs...)
			t.Logf("replacement session %d sessions receive again; of their %d messages %d are missing or doubled and %d came again after a logged resend: %v", len(again), len(owed), len(wrong), len(resent), resent)
			if len(wrong) > 0 {
				t.Errorf("%d of %d messages of the sessions that receive again are missing or doubled: %v", len(wrong), len(owed), wrong)
			}

			if row.rolesRefused {
				return
			}
			role := <-claimed
			switch {
			case role.claimed.IsZero():
				t.Errorf("no role claim was answered 200 in %s after the replacement, want one within %s; %d claims, the last: %s", replacementSending, replacementWithin, role.tries, role.last)
			case role.arrived.IsZero():
				t.Errorf("the role was claimed %.1f s after the replacement, and none of %d messages to it reached its holder, want one within %s of the replacement; the last line about the holder's relay is %s",
					role.claimed.Sub(replaced).Seconds(), role.sent, replacementWithin, r.lastOf(claimHolder))
			case role.arrived.Sub(replaced) > replacementWithin:
				t.Errorf("a message to a role claimed after the replacement reached its holder %.1f s after it, want within %s; the claim was answered at %.1f s, after %d claims",
					role.arrived.Sub(replaced).Seconds(), replacementWithin, role.claimed.Sub(replaced).Seconds(), role.tries)
			default:
				t.Logf("replacement role claimed %.2f s after the replacement after %d claims; its holder got a message at %.2f s", role.claimed.Sub(replaced).Seconds(), role.tries, role.arrived.Sub(replaced).Seconds())
			}
		})
	}
}
