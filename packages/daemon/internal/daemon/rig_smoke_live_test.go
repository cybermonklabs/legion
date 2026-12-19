//go:build e2e

// The rig's own proof (RIG.md): that each part the rig says it runs is the part that runs, and that
// the parts work together, one step each, before any proof reads anything through them.
// scripts/e2e/live-rig-smoke.sh builds this driver and runs it on lib/live-rig.sh's run, on the
// model the run takes (rigModelEither): the stand-in, or the gateway where the run names a key.
//
// One implementer claim, seeded mid-launch with a task a model answers in one turn; the project's
// controller, which the daemon launches through the rig's runtime itself (`controller: daemon`);
// and the scratch Dispatch. No step waits for the claim to be ready before the one that reads
// it, so a run that leaves the listener out (rigLeaveOutEnv) fails at the listener's health
// (the-listener-is-the-pinned-release-with-productions-session-age's listener-health) and where a
// session cannot register (the-session-registers-and-holds-its-role's registration), and every step
// after them still runs.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rigSmokeTask is the seeded implementer's task: a model answers it in one turn that calls no
// tool, so the claim is idle again at once, whichever model the run takes.
const rigSmokeTask = "Reply with the one word READY and nothing else. Call no tool."

// TestTheRigBootsAndItsPartsWorkTogetherLive boots the rig and runs its parts one step each, in the
// order each one's state follows from the last: the pinned listener, a session's registration,
// each part's NATS user, the claim ready through the real shim, a role message, the scratch
// Dispatch, a daemon restart, the front's block, the controller, and the run's teardown reader with
// a killed process group.
func TestTheRigBootsAndItsPartsWorkTogetherLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startRig(t, rigOptions{script: "scripts/e2e/live-rig-smoke.sh", model: rigModelEither, dispatch: true})
	key := r.cfg.Project + "-1"
	token := r.token(key, claim.RoleImplementer)
	r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: rigSmokeTask})
	// The daemon launches the project's controller itself, through the rig's runtime, and wakes it
	// with a tick every 30 s, so step 9 reads a tick within minutes (pause_rig_test.go sets a short
	// interval the same way).
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerWakeInterval = 30 * time.Second
	r.boot()
	controller := claim.ControllerToken(r.project)
	r.step("the-listener-is-the-pinned-release-with-productions-session-age", r.smokeListener)
	r.step("the-session-registers-and-holds-its-role", func() { r.smokeRegistration(token) })
	r.step("each-part-is-on-nats-as-its-own-user", func() { r.smokeUsers(token, controller) })
	r.step("the-daemon-reads-the-claim-ready-through-the-real-shim", func() { r.smokeReady(token) })
	r.step("a-role-message-reaches-the-transcript-once", func() { r.smokeRoleMessage(token) })
	r.step("the-scratch-dispatch-publishes-on-the-rigs-nats", r.smokeDispatch)
	r.step("the-daemon-restarts-on-its-port-and-the-shim-binds-again", func() { r.smokeDaemonRestart(token) })
	r.step("the-front-blocks-and-lets-through-a-sessions-registrations", func() { r.smokeFront(token) })
	r.step("the-controller-runs-in-its-own-window-and-holds-its-role", func() { r.smokeController(controller) })
	r.step("the-teardown-reader-names-the-rigs-processes", func() { r.smokeTeardownReader(token, controller) })
	r.step("a-killed-process-group-leaves-no-process", func() { r.smokeKilledGroup(token) })
	r.step("the-nats-server-restarts-on-its-reserved-ports-and-store", func() { r.smokeNATSRestart(controller) })
}

// smokeListener reads that the listener is the pinned release: healthy, with the configured session age
// (its /healthz's session_max_age, the session bucket's TTL); built from the pinned commit with its
// tree unmodified, by the build information Go stamped into the binary; and on NATS under the name
// the pinned listener gives each of its connections, which names its build (its bus's
// connectionName: the client's name, then buildversion.ConnectionBuild's legion@<commit>, which
// the image's -ldflags stamp and lib/live-rig.sh's build stamps the same way).
func (r *rig) smokeListener() {
	health := r.listenerHealth()
	if health["status"] != "healthy" || health["session_max_age"] != rigSessionAge.String() {
		r.fails("listener-health", "the listener's /healthz reads %v, want healthy with session_max_age %s", health, rigSessionAge)
	}
	binary := os.Getenv(testenvoy.PinnedListenerEnv)
	if err := testenvoy.CheckPinned(binary); err != nil {
		r.fails("pinned-build", "%v", err)
	}
	build := "legion@" + testenvoy.PinnedRevision
	var names []string
	named := ""
	for _, c := range r.nats.connections() {
		if r.nats.userOf(c) != "listener" {
			continue
		}
		names = append(names, c.Name)
		if named == "" && slices.Contains(strings.Fields(c.Name), build) {
			named = c.Name
		}
	}
	if named == "" {
		r.fails("listener-connection", "the listener's NATS connections are named %q, and none names %s", names, build)
	}
	r.note("the listener is %s, built from %s with vcs.modified=false, healthy with session_max_age %v, on NATS as %q; its NATS users' grants are %s's, %s",
		testenvoy.PinnedRelease, testenvoy.PinnedRevision, health["session_max_age"], named, testenvoy.PinnedGrantsRelease, testenvoy.PinnedGrantsRevision)
}

// smokeRegistration reads that token's session, which the daemon records at the pane's
// claims/register, before its plugin registers with Envoy, is in the listener's own session list,
// live and registered since the daemon booted, and that the listener names it the live holder of
// the claim's role. A read of the list the listener does not answer counts as no row, so a run
// that left the listener out fails here, at registration.
func (r *rig) smokeRegistration(token claim.Token) {
	session := r.registered("registration", token)
	var holder, state string
	var err error
	if !testwait.Holds(time.Minute, time.Second, func() bool {
		holder, state, err = r.roleHolder(token)
		return err == nil && holder == session && state == notify.StateLive
	}) {
		r.fails("role", "the listener names %q (%q) the holder of %s, want session %s, live (%v)", holder, state, token, session, err)
	}
	r.note("GET /v1/roles/%s names %s, %s", token, holder, state)
}

// smokeUsers reads which user each process reached NATS as (/connz with its users): each
// session's own connection, the worker's and the controller's, whose name the plugin gives as
// omp-<session> and its build (packages/pi-envoy/extensions/envoy.ts, clientConnectionName), as
// members, the no_auth_user, and every other pane's as members too; the listener, the daemon and
// the scratch Dispatch each as its own user. Each session is the one the daemon holds for its
// claim. The daemon launches the controller at its boot, as it launches the worker, so the step
// waits for both as long as a pane's launch may take (paneReady). A client that presents no
// credential is members too, and its publish to a role's subject, which no session's grant holds,
// is refused as a permissions violation.
func (r *rig) smokeUsers(tokens ...claim.Token) {
	var (
		users    map[string]int
		panes    map[string]string
		sessions map[claim.Token]string
		conns    map[claim.Token]string
	)
	connected := testwait.Holds(paneReady, time.Second, func() bool {
		users, panes, sessions, conns = map[string]int{}, map[string]string{}, map[claim.Token]string{}, map[claim.Token]string{}
		for _, token := range tokens {
			if held, ok := r.heldClaim(token); ok {
				sessions[token] = held.Session
			}
		}
		allMembers := true
		for _, c := range r.nats.connections() {
			user := r.nats.userOf(c)
			users[user]++
			if !strings.HasPrefix(c.Name, "omp-") {
				continue
			}
			panes[c.Name] = user
			allMembers = allMembers && user == "members"
			for token, session := range sessions {
				if session != "" && (c.Name == "omp-"+session || strings.HasPrefix(c.Name, "omp-"+session+" ")) {
					conns[token] = c.Name
				}
			}
		}
		for _, token := range tokens {
			if _, ok := conns[token]; !ok {
				return false
			}
		}
		return allMembers && users["listener"] > 0 && users["daemon"] > 0 && users["dispatch"] > 0
	})
	r.note("NATS connections by user: %v; the panes' by name: %v", users, panes)
	var missing []string
	for _, token := range tokens {
		if _, ok := conns[token]; ok {
			continue
		}
		session, held := sessions[token]
		switch {
		case !held:
			missing = append(missing, fmt.Sprintf("%s (no claim held)", token))
		case session == "":
			missing = append(missing, fmt.Sprintf("%s (no session yet)", token))
		default:
			missing = append(missing, fmt.Sprintf("%s (session %s)", token, session))
		}
	}
	if len(missing) > 0 {
		r.fails("users", "/connz shows no connection of its own for %s within %s; it shows %v and the panes %v",
			strings.Join(missing, ", "), paneReady, users, panes)
	}
	if !connected {
		r.fails("users", "/connz shows %v and the panes %v; want every pane as members, and the listener, the daemon and Dispatch each as its own user",
			users, panes)
	}
	for _, token := range tokens {
		r.note("%s's session %s is on NATS as members, by its own connection %q", token, sessions[token], conns[token])
	}
	refused := make(chan error, 1)
	probe, err := nats.Connect(r.nats.url, nats.Name("legion-rig grant probe"), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case refused <- err:
		default:
		}
	}))
	if err != nil {
		r.fails("members-grant", "connect with no credential: %v", err)
	}
	defer probe.Close()
	subject := notify.RoleTopicPrefix + "legion-rig-probe"
	if err := probe.Publish(subject, []byte("{}")); err != nil {
		r.fails("members-grant", "publish: %v", err)
	}
	_ = probe.Flush()
	select {
	case err := <-refused:
		if !errors.Is(err, nats.ErrPermissionViolation) && !strings.Contains(err.Error(), "Permissions Violation") {
			r.fails("members-grant", "the publish was refused with %v, want a permissions violation", err)
		}
		r.note("a client with no credential is members: its publish to %s was refused: %v", subject, err)
	case <-time.After(10 * time.Second):
		r.fails("members-grant", "a client with no credential published to %s unrefused; the server admits it as more than members", subject)
	}
	version, err := exec.Command(r.nats.binary, "--version").CombinedOutput()
	if err != nil {
		r.fails("nats-version", "%s --version: %v\n%s", r.nats.binary, err, version)
	}
	r.note("nats-server --version: %s", strings.TrimSpace(string(version)))
}

// smokeReady reads that the daemon took the claim to ready through the real shim: the claim ready
// or idle in its session; the relay carried the launch's shim connection, whose hello the relay read
// (helloAt: the shim's first line, which the relay writes to the daemon itself) and which the
// daemon answered with a hello_ack (shimwire.TypeHelloAck); the launch ran `legion worker-shim`;
// and the task's turn was answered by the model the run takes. On the stand-in, its record holds a
// turn of the task; on the gateway, no stand-in runs, and the transcript's reply names the
// gateway's provider and model.
func (r *rig) smokeReady(token claim.Token) {
	var held api.OperatorClaim
	if !testwait.Holds(paneReady, time.Second, func() bool {
		held = r.claim(token)
		return held.Session != "" && (held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle))
	}) {
		r.fails("ready", "%s is %s in session %q after %s, want ready or idle with its session; its workers' output is under %s",
			token, held.State, held.Session, paneReady, r.rt.paneLogs)
	}
	launch := r.rt.current(token)
	if launch == nil {
		r.fails("worker-shim", "the rig's runtime records no launch of %s", token)
	}
	if !slices.Contains(launch.cmd.Args, "worker-shim") {
		r.fails("worker-shim", "%s's launch ran %q, which is no legion worker-shim", token, launch.cmd.Args)
	}
	var shim relayConn
	carried := r.relay.connsOf(launch.spec.BootToken)
	for _, c := range carried {
		if _, acked := c.firstFrame(shimwire.TypeHelloAck); acked && !c.helloAt.IsZero() {
			shim = c
			break
		}
	}
	if shim.id == 0 {
		r.fails("relay-hello", "the relay carried %d connections of %s's launch (generation %d), and none with a hello the daemon answered with a hello_ack",
			len(carried), token, launch.spec.Generation)
	}
	var answered string
	switch r.choice {
	case rigModelStandin:
		if !testwait.Holds(2*time.Minute, time.Second, func() bool { return r.standin.turnsHolding(rigSmokeTask) > 0 }) {
			r.fails("model", "the stand-in answered no turn of %s's task %q within 2m", token, rigSmokeTask)
		}
		answered = fmt.Sprintf("the stand-in %s, which answered %d turns of the task", r.model, r.standin.turnsHolding(rigSmokeTask))
	default:
		provider, id, _ := strings.Cut(r.model, "/")
		var replies []rigReply
		var reply rigReply
		if !testwait.Holds(3*time.Minute, time.Second, func() bool {
			body, err := os.ReadFile(r.claim(token).SessionFile)
			if err != nil {
				return false
			}
			replies = rigReplies(body)
			for _, candidate := range replies {
				if candidate.stop != "error" && candidate.stop != "aborted" && strings.TrimSpace(candidate.text) != "" {
					reply = candidate
					return true
				}
			}
			return false
		}) {
			r.fails("model", "%s's transcript holds no answered reply within 3m: %+v", token, replies)
		}
		if reply.provider != provider || !strings.HasPrefix(reply.model, id) {
			r.fails("model", "%s's reply %q names %s/%s, want the gateway's %s", token, reply.text, reply.provider, reply.model, r.model)
		}
		answered = fmt.Sprintf("the gateway's %s/%s, which replied %q (no stand-in runs on a gateway run)", reply.provider, reply.model, reply.text)
	}
	version, err := exec.Command(r.omp, "--version").Output()
	if err != nil {
		r.fails("omp-version", "read the Oh My Pi version of %s: %v", r.omp, err)
	}
	r.note("%s is %s in session %s; its launch (generation %d, pid %d) ran %s worker-shim", token, held.State, held.Session,
		launch.spec.Generation, launch.pid, launch.cmd.Args[0])
	r.note("the relay carried %s: hello at %s, hello_ack at %s", shim.label(), clockAt(shim.helloAt), clockAt(shim.ackAt))
	r.note("the task's turn was answered by %s; Oh My Pi %s at %s", answered, strings.TrimSpace(string(version)), r.omp)
}

// smokeRoleMessage publishes a message to token's role topic as the daemon publishes its notices
// (notify.HTTPPublisher, through the front, with the daemon's own Envoy token), and reads that
// the role's holder was handed it once: one Envoy card of its transcript holds the message's marker
// (sessionsReadTranscript's cards), still one 60 s later, and the listener stored it once for the
// holder, with the claim and the reason it carried (roleNotices). The stored message itself is kept
// in the evidence as stored-role-message.json.
func (r *rig) smokeRoleMessage(token claim.Token) {
	held := r.claim(token)
	marker := "RIG-SMOKE-" + randomSuffix(r.t)
	daemonToken, err := os.ReadFile(r.cfg.EnvoyTokenFile)
	if err != nil {
		r.fails("publish", "read the daemon's Envoy token %s: %v", r.cfg.EnvoyTokenFile, err)
	}
	topic := notify.RoleTopicPrefix + string(token)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	holder, err := notify.New(r.front.url, strings.TrimSpace(string(daemonToken))).Publish(ctx, topic, "rig smoke "+marker,
		map[string]string{"kind": "rig-smoke", "claim": string(token), "reason": marker}, "rig-smoke-"+marker)
	cancel()
	if err != nil {
		r.fails("publish", "publish to %s: %v", topic, err)
	}
	r.note("the publish to %s answered 200, stored for the holder %q", topic, holder)
	var cards []string
	if !testwait.Holds(2*time.Minute, time.Second, func() bool {
		cards = rigCards(r.claim(token).SessionFile, marker)
		return len(cards) > 0
	}) {
		r.fails("delivery", "no Envoy card of %s's transcript (session %s) holds %s within 2m of the publish", token, held.Session, marker)
	}
	if len(cards) != 1 {
		r.fails("delivery", "%d Envoy cards of %s's transcript hold %s, want one:\n%s", len(cards), token, marker, strings.Join(cards, "\n---\n"))
	}
	time.Sleep(60 * time.Second)
	if cards = rigCards(r.claim(token).SessionFile, marker); len(cards) != 1 {
		r.fails("delivery", "60s on, %d Envoy cards of %s's transcript hold %s, want one:\n%s", len(cards), token, marker, strings.Join(cards, "\n---\n"))
	}
	r.note("the transcript holds the message once:\n%s", indentOutput(cards[0]))
	var ours []rigNotice
	for _, notice := range r.roleNotices(token, "rig-smoke") {
		if notice.reason == marker {
			ours = append(ours, notice)
		}
	}
	if len(ours) != 1 || ours[0].claim != string(token) {
		r.fails("stored-notice", "the listener stored %d rig-smoke notices with reason %s for %s's holder, want one naming the claim: %+v", len(ours), marker, token, ours)
	}
	writeProofFile(r.t, filepath.Join(r.evidence, "stored-role-message.json"), string(ours[0].data))
	r.note("the listener stored it once for session %s, at sequence %d at %s: kind %s, claim %s, reason %s",
		held.Session, ours[0].seq, clockAt(ours[0].at), ours[0].kind, ours[0].claim, ours[0].reason)
}

// smokeDispatch creates an issue on the scratch Dispatch and reads its event where Dispatch
// published it: the rig's stream, as Dispatch's own NATS user.
func (r *rig) smokeDispatch() {
	key := createScratchDispatchIssue(r.t, r.scratch.base)
	subject := "notifications.dispatch.issue." + key + ".>"
	var stored []storedMessage
	if !testwait.Holds(2*time.Minute, time.Second, func() bool {
		stored = r.nats.storedOn(subject)
		return len(stored) > 0
	}) {
		r.fails("dispatch-event", "the stream holds no event of %s under %s within 2m of its creation", key, subject)
	}
	r.note("the scratch Dispatch created %s and the stream holds %d of its events under %s, the first stored at %s",
		key, len(stored), subject, clockAt(stored[0].at))
}

func (r *rig) smokeNATSRestart(token claim.Token) {
	session := r.claim(token).Session
	var before, after rigConnz
	for _, c := range r.nats.connections() {
		if session != "" && (c.Name == "omp-"+session || strings.HasPrefix(c.Name, "omp-"+session+" ")) {
			before = c
		}
	}
	if before.CID == 0 || before.Start == "" {
		r.fails("nats-restart", "%s's session %s has no connection before the outage", token, session)
	}
	r.nats.stop()
	stopped := time.Now()
	r.expectHeldWhileDown("the nats-server", r.nats.port, r.nats.monitorPort)
	r.nats.start()
	if !testwait.Holds(paneReady, time.Second, func() bool {
		daemon, listener := false, false
		for _, c := range r.nats.connections() {
			user := r.nats.userOf(c)
			daemon = daemon || user == "daemon"
			listener = listener || user == "listener"
			if user == "members" && (c.Name == "omp-"+session || strings.HasPrefix(c.Name, "omp-"+session+" ")) {
				after = c
			}
		}
		return daemon && listener && after.CID != 0 && after.Start != before.Start && r.listenerHealth()["status"] == "healthy"
	}) {
		r.fails("nats-restart", "the listener, daemon and session %s did not reconnect after the restart; before %+v, after %+v", session, before, after)
	}
	r.note("NATS stopped at %s and served again on %s; session %s reconnected as members (%d at %s, was %d at %s)",
		clockAt(stopped), r.nats.url, session, after.CID, after.Start, before.CID, before.Start)
}

func (r *rig) expectHeldWhileDown(server string, ports ...int) {
	r.t.Helper()
	for _, port := range ports {
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
		if err != nil {
			r.t.Fatal(err)
		}
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
		_ = syscall.Close(fd)
		if !errors.Is(err, syscall.EADDRINUSE) {
			r.fails("ports-held-while-down", "plain bind of 127.0.0.1:%d while %s is down = %v, want EADDRINUSE", port, server, err)
		}
	}
	r.note("while %s was down, plain binds of both reserved ports %v were refused with EADDRINUSE", server, ports)
}

// smokeDaemonRestart restarts the daemon on its own API port: the shim of the claim's launch dials
// the relay again, which carries it to the new daemon's worker stream, the new daemon acknowledges
// its hello, the claim is live again, and the daemon's own connection to the shim answers a
// GetState (runtime.Conn).
func (r *rig) smokeDaemonRestart(token claim.Token) {
	launch := r.rt.current(token)
	if launch == nil {
		r.fails("rebind", "the rig's runtime records no launch of %s", token)
	}
	stopped, serving := r.restartDaemon()
	var bound relayConn
	if !testwait.Holds(2*time.Minute, time.Second, func() bool {
		for _, c := range r.relay.connsOf(launch.spec.BootToken) {
			if !c.ackAt.IsZero() && c.opened.After(stopped) {
				bound = c
				return true
			}
		}
		return false
	}) {
		r.fails("rebind", "no connection of %s's launch (generation %d) opened after the stop at %s has a hello_ack within 2m",
			token, launch.spec.Generation, clockAt(stopped))
	}
	var state string
	if !testwait.Holds(2*time.Minute, time.Second, func() bool {
		state = r.claim(token).State
		return state == string(supervise.StateReady) || state == string(supervise.StateIdle)
	}) {
		r.fails("ready", "%s is %s 2m after the restart, want ready or idle", token, state)
	}
	conn, ok := r.conn(token)
	if !ok {
		r.fails("conn", "the new daemon's worker stream holds no connection of %s", token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	got, err := conn.GetState(ctx)
	cancel()
	if err != nil {
		r.fails("conn", "GetState over the daemon's connection to %s: %v", token, err)
	}
	r.note("the daemon stopped at %s and served again at %s on port %d; %s's shim (generation %d, pid %d) bound it again as %s, acknowledged at %s",
		clockAt(stopped), clockAt(serving), r.cfg.Port, token, launch.spec.Generation, launch.pid, bound.label(), clockAt(bound.ackAt))
	r.note("the claim is %s, and GetState answered streaming=%v", state, got.IsStreaming)
}

// smokeFront stops the session's registrations at the front, reads that the front refused one,
// and lets them through again, after which the listener reads the session registering again.
func (r *rig) smokeFront(token claim.Token) {
	session := r.claim(token).Session
	if session == "" {
		r.fails("front-refusal", "%s has no session whose registrations the front could block", token)
	}
	r.front.blockRegistrations(session)
	blocked := time.Now()
	if !testwait.Holds(3*time.Minute, time.Second, func() bool { return len(r.front.refusals(session)) > 0 }) {
		r.front.unblock(session)
		r.fails("front-refusal", "the front refused no registration of %s within 3m of the block", session)
	}
	refusal := r.front.refusals(session)[0]
	r.front.unblock(session)
	unblocked := time.Now()
	r.note("the front refused %s's %s at %s, %s after the block", session, refusal.path, clockAt(refusal.at), refusal.at.Sub(blocked).Round(time.Second))
	var seen int64
	if !testwait.Holds(3*time.Minute, time.Second, func() bool {
		seen = r.lastSeen(session)
		return seen >= unblocked.UnixMilli()
	}) {
		r.fails("registration-again", "the listener's last_seen for %s is %s, not past the unblock at %s, 3m on",
			session, clockAt(time.UnixMilli(seen)), clockAt(unblocked))
	}
	r.note("the listener read %s's registration at %s, after the front let it through at %s", session, clockAt(time.UnixMilli(seen)), clockAt(unblocked))
}

// smokeController reads the project's controller, which the daemon launched through the rig's
// runtime: its launch in the window and the working directory the tmux runtime gives it, and the
// session of its claim once the listener names that session the live holder of the controller's
// role. It holds that one session through all its reads: the session the daemon records for the
// claim is that session, live in the listener's own session list and seen since the daemon's
// latest boot (registered); the first tick the daemon published to the role (record.TickNotice,
// the admission's tickWake) is stored once for that session (noticesFor), not for whoever holds
// the role by then; and that session's transcript shows the tick once, where a claim that names
// another session by then fails the step. A tick carries nothing that tells one tick from the
// next, so both the stored copy and the delivery are matched by the listener's event id of the
// stored envelope: a controller's plugin shows the tick as Envoy delivered it, so its card names
// that event id (pi-envoy's deliver). The delivery is given 10 minutes, since a message that
// arrives during a turn is shown when that turn ends.
func (r *rig) smokeController(token claim.Token) {
	var launch *localPane
	if !testwait.Holds(paneReady, time.Second, func() bool {
		launch = r.rt.current(token)
		return launch != nil
	}) {
		r.fails("controller-launch", "the daemon launched no %s through the rig's runtime within %s", token, paneReady)
	}
	window := ""
	if launch.locator.Tmux != nil {
		window = launch.locator.Tmux.Window
	}
	workDir := filepath.Join(r.cfg.StateDir, "controller")
	if window != "controller" || launch.cmd.Dir != workDir {
		r.fails("controller-launch", "%s's launch is in window %q and directory %s, want window controller and %s", token, window, launch.cmd.Dir, workDir)
	}
	var (
		held          api.OperatorClaim
		holder, state string
		err           error
	)
	if !testwait.Holds(paneReady, time.Second, func() bool {
		var ok bool
		if held, ok = r.heldClaim(token); !ok || held.Session == "" {
			return false
		}
		holder, state, err = r.roleHolder(token)
		return err == nil && holder == held.Session && state == notify.StateLive
	}) {
		r.fails("controller-role", "the listener names %q (%q) the holder of %s, want the controller claim's session %q, live (%v)",
			holder, state, token, held.Session, err)
	}
	session := held.Session
	r.note("%s runs in window %s from %s (generation %d, pid %d), and its session %s holds its role, %s",
		token, window, workDir, launch.spec.Generation, launch.pid, session, state)
	if registered := r.registered("controller-registration", token); registered != session {
		r.fails("controller-registration", "the daemon records %s's session as %s, which the listener lists, not %s, the session that held its role",
			token, registered, session)
	}
	var ticks []rigNotice
	if !testwait.Holds(5*time.Minute, 5*time.Second, func() bool {
		ticks = r.noticesFor(session, string(record.TickNotice))
		return len(ticks) > 0
	}) {
		r.fails("tick-notice", "the listener stored no %s notice for %s's session %s within 5m", record.TickNotice, token, session)
	}
	first := rigEventID(ticks[0].data)
	if first == "" {
		r.fails("tick-notice", "the first tick stored for %s (sequence %d) names no event id", session, ticks[0].seq)
	}
	copies := 0
	for _, tick := range ticks {
		if rigEventID(tick.data) == first {
			copies++
		}
	}
	if copies != 1 {
		r.fails("tick-notice", "the listener stored %d copies of the first tick, event %s, for %s", copies, first, session)
	}
	key := ticks[0].key
	if _, ok := record.ParseOutboxKey(key); !ok {
		r.fails("tick-notice", "the first tick stored for %s, event %s, names an invalid outbox key %q", session, first, key)
	}
	writeProofFile(r.t, filepath.Join(r.evidence, "stored-controller-tick.json"), string(ticks[0].data))
	r.note("the first tick is event %s under %s, stored once for %s at sequence %d at %s, of %d ticks stored so far",
		first, key, session, ticks[0].seq, clockAt(ticks[0].at), len(ticks))
	var (
		cards []string
		moved bool
		now   string
	)
	if !testwait.Holds(10*time.Minute, 5*time.Second, func() bool {
		current, ok := r.heldClaim(token)
		if !ok {
			return false
		}
		if moved = current.Session != session; moved {
			now = current.Session
			return true
		}
		cards = rigCards(current.SessionFile, first)
		return len(cards) > 0
	}) {
		r.fails("tick-delivery", "no Envoy card of the transcript of %s's session %s names the tick's event %s (outbox key %s) within 10m", token, session, first, key)
	}
	if moved {
		r.fails("tick-delivery", "%s's claim names the session %q now, not %s, the session that held its role and was stored the tick's event %s, so its transcript is not that session's",
			token, now, session, first)
	}
	if len(cards) != 1 {
		r.fails("tick-delivery", "%d Envoy cards of the transcript of %s's session %s name the tick's event %s, want one:\n%s",
			len(cards), token, session, first, strings.Join(cards, "\n---\n"))
	}
	r.note("the transcript of %s's session %s shows the tick once:\n%s", token, session, indentOutput(cards[0]))
}

// smokeTeardownReader runs the read the script's teardown makes, marked_processes of
// scripts/e2e/lib/process-tree.sh over the run's mark, from this driver with its own environment,
// and reads that it names the run's processes, each found apart from that read: the listener (the
// child of this process that runs the pinned binary), the nats-server, and for each pane the shim
// its launch started and the shim's Oh My Pi. So the teardown's read that no process is left is
// not blind.
func (r *rig) smokeTeardownReader(tokens ...claim.Token) {
	marked := r.markedProcesses()
	want := map[string]int{"the nats-server": r.nats.cmd.Process.Pid}
	if r.listener != nil {
		want["the listener"] = rigChildRunning(os.Getpid(), os.Getenv(testenvoy.PinnedListenerEnv))
	}
	for _, token := range tokens {
		launch := r.rt.current(token)
		if launch == nil || !launch.running() {
			want[string(token)+"'s shim"] = 0
			continue
		}
		want[string(token)+"'s shim"] = launch.pid
		want[string(token)+"'s Oh My Pi"] = rigChildRunning(launch.pid, r.omp)
	}
	var named, missing []string
	for _, what := range slices.Sorted(maps.Keys(want)) {
		pid := want[what]
		if _, ok := marked[pid]; pid == 0 || !ok {
			missing = append(missing, fmt.Sprintf("%s (pid %d)", what, pid))
			continue
		}
		named = append(named, fmt.Sprintf("%s %d", what, pid))
	}
	if r.listener == nil {
		missing = append(missing, "the listener, which the run left out")
	}
	if len(missing) > 0 {
		r.fails("marked-processes", "marked_processes names %d processes and not %s; it names %s", len(marked), strings.Join(missing, ", "), strings.Join(named, ", "))
	}
	r.note("marked_processes names %d processes of the run, among them %s", len(marked), strings.Join(named, ", "))
}

// smokeKilledGroup kills the process group of token's current launch, as a person ends a process
// on its node (killGroup), and reads that within 10 s the teardown's read names neither the shim
// nor its Oh My Pi, each held to its pid and start time, so a pid the kernel has given another
// process does not count. It reads nothing of how the daemon answers the death.
func (r *rig) smokeKilledGroup(token claim.Token) {
	launch := r.rt.current(token)
	if launch == nil || !launch.running() {
		r.fails("killed-group", "%s has no running launch to kill", token)
	}
	shim := launch.pid
	omp := rigChildRunning(shim, r.omp)
	if omp == 0 {
		r.fails("killed-group", "%s's shim (pid %d) runs no Oh My Pi", token, shim)
	}
	shimStart, _, shimErr := startTicks(shim)
	ompStart, _, ompErr := startTicks(omp)
	if err := errors.Join(shimErr, ompErr); err != nil {
		r.fails("killed-group", "read the start of %s's shim %d and Oh My Pi %d: %v", token, shim, omp, err)
	}
	if err := killGroup(shim); err != nil {
		r.fails("killed-group", "kill the process group of %s's shim %d: %v", token, shim, err)
	}
	killed := time.Now()
	var left []string
	if !testwait.Holds(10*time.Second, 200*time.Millisecond, func() bool {
		marked := r.markedProcesses()
		left = nil
		if marked[shim] == shimStart {
			left = append(left, fmt.Sprintf("the shim %d", shim))
		}
		if marked[omp] == ompStart {
			left = append(left, fmt.Sprintf("Oh My Pi %d", omp))
		}
		return len(left) == 0
	}) {
		r.fails("killed-group", "marked_processes still names %s 10s after the kill at %s", strings.Join(left, " and "), clockAt(killed))
	}
	r.note("the kill of %s's process group at %s left neither its shim %d nor its Oh My Pi %d running", token, clockAt(killed), shim, omp)
}

// ---- the smoke's reads --------------------------------------------------------------------------

// registered reads that token's session, the one the daemon records at the pane's
// claims/register, before its plugin registers with Envoy, in the listener's own session list:
// live, and seen since the daemon's latest boot. It answers that session, and notes the row. Where
// the row is not so within 3 minutes, the step fails at assertion. A read of the list the
// listener does not answer counts as no row.
func (r *rig) registered(assertion string, token claim.Token) (session string) {
	var (
		row     rigSessionRow
		found   bool
		readErr error
	)
	listed := testwait.Holds(3*time.Minute, time.Second, func() bool {
		held, ok := r.heldClaim(token)
		if !ok || held.Session == "" {
			return false
		}
		session = held.Session
		row, found, readErr = r.sessionRow(session)
		return found && row.State == notify.StateLive && row.LastSeen >= r.booted.UnixMilli()
	})
	switch {
	case session == "":
		r.fails(assertion, "%s registered no session with the daemon within 3m of its boot", token)
	case !found:
		r.fails(assertion, "the listener's session list holds no row for session %s of %s within 3m (its last read: %v)", session, token, readErr)
	case !listed:
		r.fails(assertion, "the listener lists session %s of %s as %s, want it live and seen since the daemon's boot at %s",
			session, token, row.raw, clockAt(r.booted))
	}
	r.note("the listener lists %s's session: %s", token, row.raw)
	return session
}

// rigChildRunning is the first live child of pid that runs the program at path, by the kernel's
// record (/proc/<child>/exe), and 0 where none does. The children are every thread's
// (/proc/<pid>/task/*/children), as process-tree.sh's proc_children reads them, since a Go process
// forks from whichever thread runs the call.
func rigChildRunning(pid int, path string) int {
	want, err := filepath.Abs(path)
	if err == nil {
		want, err = filepath.EvalSymlinks(want)
	}
	if err != nil {
		return 0
	}
	lists, _ := filepath.Glob(filepath.Join("/proc", strconv.Itoa(pid), "task", "*", "children"))
	for _, list := range lists {
		children, err := os.ReadFile(list)
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(children)) {
			child, err := strconv.Atoi(field)
			if err != nil {
				continue
			}
			if exe, err := os.Readlink(filepath.Join("/proc", field, "exe")); err == nil && exe == want {
				return child
			}
		}
	}
	return 0
}

// rigCards is every Envoy card of the session file at path that holds text (sessionsReadTranscript's
// cards), and none for a file that cannot be read yet.
func rigCards(path, text string) []string {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cards []string
	for _, card := range sessionsReadTranscript(body).envoy {
		if strings.Contains(card, text) {
			cards = append(cards, card)
		}
	}
	return cards
}

func rigEventID(data []byte) string {
	var envelope struct {
		EventID string `json:"event_id"`
	}
	_ = json.Unmarshal(data, &envelope)
	return envelope.EventID
}

// rigReply is one assistant message a session file holds: the provider and the model Oh My Pi
// recorded on it, why it stopped, and its text.
type rigReply struct {
	provider, model, stop, text string
}

// rigReplies is every assistant message of body, a session file of Oh My Pi's, oldest first: one
// JSON entry a line, and a line that is no entry skipped. sessionsReadTranscript reads an assistant
// message's tool calls alone; the provider and the model are fields of the message itself, the
// message an RPC message_end carries, whose same fields the daemon's stream reads (stream's
// answeredBy).
func rigReplies(body []byte) []rigReply {
	var replies []rigReply
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type    string `json:"type"`
			Message *struct {
				Role       string          `json:"role"`
				Provider   string          `json:"provider"`
				Model      string          `json:"model"`
				StopReason string          `json:"stopReason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Type != "message" || entry.Message == nil || entry.Message.Role != "assistant" {
			continue
		}
		m := entry.Message
		replies = append(replies, rigReply{provider: m.Provider, model: m.Model, stop: m.StopReason, text: sessionsText(m.Content)})
	}
	return replies
}
