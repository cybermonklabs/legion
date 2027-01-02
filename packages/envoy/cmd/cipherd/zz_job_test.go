//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const (
	jobMailEvery  = 15 * time.Second
	jobActEvery   = time.Minute
	jobTokenEvery = 450 * time.Second
)

const (
	loginConnectionsInProduction = 4

	jobMailAccount = "system:serviceaccount:example-ns:example-mail"
)

func newJobBatch(t *testing.T, build cmdtest.Command, env ...string) *batch {
	t.Helper()
	return newJobBatchOn(t, build, loginConnectionsInProduction, env...)
}

func newJobBatchOn(t *testing.T, build cmdtest.Command, loginConnections int, env ...string) *batch {
	t.Helper()
	return newJobBatchFor(t, build, loginConnections, projectaccess.MemberFull, env...)
}

func newJobBatchFor(t *testing.T, build cmdtest.Command, loginConnections int, member string, env ...string) *batch {
	t.Helper()
	seed, key := testnats.User(t)
	keys := testnats.NewCalloutKeys(t)
	hubs := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	s := &moveStand{movers: map[string]*realMover{}, through: http.DefaultTransport.(*http.Transport).Clone()}
	s.pathStand = newPathStandAt(t, storetest.URL(t), build, keys, hubs.URL())
	access := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public"}, "DEMO": {Visibility: "public"}}, map[string]string{person: member})
	s.env = append(s.env, "BROKER_PROJECT_ACCESS_URL="+access.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-token", []byte(access.Token+"\n")))
	services := "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover
	for _, kind := range []string{natscred.FanoutUser, natscred.FanoutAnswerUser, natscred.CatchupStoreUser, natscred.CatchupAnswerUser} {
		services += " " + kind + "/-/*=" + jobMailAccount
	}
	deployed := []string{offersNative, "GOMAXPROCS=1", services}
	loginDatabase := ""
	if loginConnections > 0 {
		login, err := url.Parse(storetest.DatabaseURL(t))
		if err != nil {
			t.Fatal(err)
		}
		query := login.Query()
		query.Set("pool_max_conns", strconv.Itoa(loginConnections))
		login.RawQuery = query.Encode()
		loginDatabase = strings.TrimPrefix(login.Path, "/")
		deployed = append(deployed, config.NATSLoginDatabaseVariable+"="+login.String())
	}
	relays := newRelays(t, 3)
	relays.starts(t, s.pathStand, deployed)
	account := filepath.Join(t.TempDir(), "account-token")
	renew := func() {
		if err := os.WriteFile(account, []byte(accountToken(t, s.cluster, s.key, listenerAccount)), 0o600); err != nil {
			t.Error(err)
		}
	}
	renew()
	options := listenertest.Options{PublicURL: true, Env: append([]string{
		"ENVOY_AGENT_SECRETS_URL=" + relays[0].url, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account, bus.ReplicasEnvVar + "=3",
	}, env...)}
	s.oldSide = s.startOldSide(t, seed, options)
	options.NATSURL, options.MachineID, options.Token, options.Unprovisioned = s.hub, livetest.Machine, movesClientToken, true
	options.Env = append(slices.Clone(options.Env), bus.NkeySeedEnvVar+"="+seed)
	s.oldSide.namesItsMoves(t, 3)
	s.token = filepath.Join(t.TempDir(), "token")
	mint := func() {
		if err := os.WriteFile(s.token+".new", []byte(s.platformToken(t, pathMover)), 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(s.token+".new", s.token); err != nil {
			t.Error(err)
		}
	}
	mint()

	b := &batch{moveStand: s, t: t, faults: map[string]int{}, answers: map[string]int{}, sessions: map[string]*batchSession{}, most: map[string]int{}, loginDatabase: loginDatabase, relays: relays, deployed: deployed, seed: seed, listens0: options}
	b.admin = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"})
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 1024
	b.beatsBy = &http.Client{Transport: transport, Timeout: 20 * time.Second}
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder, began := &statusRecorder{ResponseWriter: w}, time.Now()
		b.carry(recorder, r)
		b.sample("a move's request to the sign-in service", time.Since(began))
		b.mu.Lock()
		b.answers[fmt.Sprintf("%s: %s %d %s", b.phase, r.Method, recorder.status, w.Header().Get("Retry-After"))]++
		b.mu.Unlock()
	}))
	t.Cleanup(counted.Close)
	b.signIn = counted.URL
	log, err := b.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	b.log = log.Config.Metadata[bus.StreamIDMetadataKey]
	t.Logf("the log is %q with %d copies", b.log, log.Config.Replicas)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	var renewing sync.WaitGroup
	b.every(&renewing, stop, 3*time.Minute, 3*time.Minute, func(int) { renew(); mint() })
	return b
}

func (s oldSide) namesItsMoves(t *testing.T, copies int) {
	t.Helper()
	info, err := s.js.StreamInfo("KV_" + native.TransfersBucket)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.Metadata = map[string]string{bus.StreamIDMetadataKey: "the-moves"}
	info.Config.Replicas = copies
	if _, err := s.js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the listener to have read every record of a move", func() (string, bool) {
		lines := s.listener.Output.Lines("every record of a session's moves is read")
		return lines, lines != ""
	})
}

type jobAgent struct {
	*batchSession
	role string

	mu       sync.Mutex
	token    string
	told     string
	waits    time.Duration
	refusals []time.Time
	acts     []jobAct
	inNative time.Time
	names    []string
}

type jobAct struct {
	at           time.Time
	what, answer string
}

func (b *batch) call(a *jobAgent, method, path string, body any) (int, string) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err.Error()
	}
	a.mu.Lock()
	token := a.token
	a.mu.Unlock()
	url := b.listener.URL + path
	signed := ciphertokentest.NewCallerWith(b.t, a.proof).Signed(b.t, method, url, token)
	var sent io.Reader
	if body != nil {
		sent = bytes.NewReader(raw)
	}
	request, err := http.NewRequest(method, url, sent)
	if err != nil {
		return 0, err.Error()
	}
	request.Header = signed.Header.Clone()
	request.Header.Set("Content-Type", "application/json")
	answer, err := b.beatsBy.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer answer.Body.Close()
	text, _ := io.ReadAll(answer.Body)
	return answer.StatusCode, string(text)
}

func (b *batch) sendsToRole(by *jobAgent, role, text string) (int, string) {
	b.mu.Lock()
	b.created++
	key := fmt.Sprintf("to-a-role-%d", b.created)
	b.mu.Unlock()
	return b.call(by, http.MethodPost, "/v1/messages/publish", map[string]any{
		"source": "agent", "source_session": by.id, "topic": "notifications.role." + role, "message": text, "idempotency_key": key,
	})
}

func (b *batch) beat(a *jobAgent) (int, string) {
	began := time.Now()
	a.mu.Lock()
	topics := slices.Concat([]string{a.follows}, b.alsoFollows, a.names)
	a.mu.Unlock()
	status, text := b.call(a, http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": a.id, "self_subscribed": true, "topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
	b.sample("a registration of an agent of the Job", time.Since(began))
	return status, text
}

func (b *batch) renewToken(a *jobAgent, first int) {
	token, path, err := b.tokenOf(b.t, a.batchSession, first)
	if err != nil {
		b.fault("a token request: " + err.Error())
		return
	}
	a.mu.Lock()
	a.token, a.told = token, path
	a.mu.Unlock()
}

func (a *jobAgent) notes(what string, status int, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acts = append(a.acts, jobAct{time.Now(), what, fmt.Sprintf("%d %s", status, jobReason(status, text))})
}

func jobReason(status int, text string) string {
	if status == http.StatusOK {
		return ""
	}
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(text), &refusal)
	if refusal.Reason != "" {
		return refusal.Reason
	}
	return refusal.Error
}

func (b *batch) agents(t *testing.T, name string, count int) []*jobAgent {
	t.Helper()
	sessions := b.sessionsNamed(t, name, count)
	agents := make([]*jobAgent, count)
	for i, m := range sessions {
		agents[i] = &jobAgent{batchSession: m, role: fmt.Sprintf("%s-role-%d", name, i)}
		b.renewToken(agents[i], i)
		if status, text := b.beat(agents[i]); status != http.StatusOK {
			t.Fatalf("the registration of %s with its own token is answered %d %s", m.id, status, text)
		}
		if status, text := b.call(agents[i], http.MethodPost, "/v1/roles/set", map[string]any{"session_id": m.id, "role": agents[i].role}); status != http.StatusOK {
			t.Fatalf("the claim of %s by %s is answered %d %s", agents[i].role, m.id, status, text)
		}
	}
	return agents
}

func (b *batch) runs(wait *sync.WaitGroup, stop <-chan struct{}, a *jobAgent, i, of int) {
	share := func(d time.Duration) time.Duration { return d * time.Duration(i) / time.Duration(of) }
	b.every(wait, stop, jobMailEvery, share(jobMailEvery), func(int) {
		if _, err := b.mails(a.batchSession); err != nil {
			b.fault("mail: " + err.Error())
		}
	})
	b.every(wait, stop, jobActEvery, share(jobActEvery), func(int) {
		status, text := b.call(a, http.MethodGet, "/v1/roles/"+a.role, nil)
		a.notes("looks up its own role", status, text)
		status, text = b.call(a, http.MethodPost, "/v1/messages/send", map[string]any{"target_session": "ses_probe", "message": "from-" + a.id})
		a.notes("sends to another agent", status, text)
	})
	wait.Go(func() {
		select {
		case <-stop:
			return
		case <-time.After(share(clientBeatEvery)):
		}
		renewed := time.Now()
		pass := func() bool {
			for try := range clientTries {
				if try > 0 {
					testwait.Pause(clientTryAgain())
				}
				status, text := b.beat(a)
				if status == http.StatusOK {
					return true
				}
				b.fault(fmt.Sprintf("a registration of a moving agent: %d %s", status, jobReason(status, text)))
				a.mu.Lock()
				a.refusals = append(a.refusals, time.Now())
				a.mu.Unlock()
			}
			return false
		}
		waits := func(d time.Duration) bool {
			select {
			case <-stop:
				return false
			case <-time.After(d):
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.inNative.IsZero()
			}
		}
		for next := time.Now().Add(clientBeatEvery); ; next = next.Add(clientBeatEvery) {
			if time.Since(renewed) > jobTokenEvery {
				renewed = time.Now()
				b.renewToken(a, i)
			}
			if !pass() {
				if !waits(clientExtraPass()) {
					return
				}
				pass()
			}
			if !waits(time.Until(next)) {
				return
			}
		}
	})
}

type jobUse struct {
	processes, connections, signIns, threads int
	anon, file, pss, rss                     int64
}

func kilobytes(text, key string) int64 {
	_, rest, found := strings.Cut(text, "\n"+key+":")
	if !found {
		return 0
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0
	}
	n, _ := strconv.ParseInt(fields[0], 10, 64)
	return n
}

func (b *batch) use(ports map[string]string) (now jobUse) {
	admin, err := filepath.EvalSymlinks(b.admin)
	if err != nil {
		b.t.Error(err)
		return now
	}
	sockets := map[string]string{}
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		text, _ := os.ReadFile(table)
		for line := range strings.SplitSeq(string(text), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "01" {
				continue
			}
			_, port, _ := strings.Cut(fields[2], ":")
			if what := ports[port]; what != "" {
				sockets[fields[9]] = what
			}
		}
	}
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		at := "/proc/" + entry.Name()
		if exe, err := os.Readlink(at + "/exe"); err != nil || exe != admin && filepath.Base(exe) != filepath.Base(admin) {
			continue
		}
		now.processes++
		status, _ := os.ReadFile(at + "/status")
		now.anon += kilobytes(string(status), "RssAnon")
		now.file = max(now.file, kilobytes(string(status), "RssFile"))
		now.rss += kilobytes(string(status), "VmRSS")
		now.threads += int(kilobytes(string(status), "Threads"))
		rollup, _ := os.ReadFile(at + "/smaps_rollup")
		now.pss += kilobytes(string(rollup), "Pss")
		descriptors, _ := os.ReadDir(at + "/fd")
		for _, fd := range descriptors {
			link, _ := os.Readlink(at + "/fd/" + fd.Name())
			switch sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] {
			case "hub":
				now.connections++
			case "sign-in":
				now.signIns++
			}
		}
	}
	return now
}

func (u jobUse) most(v jobUse) jobUse {
	return jobUse{
		max(u.processes, v.processes), max(u.connections, v.connections), max(u.signIns, v.signIns), max(u.threads, v.threads),
		max(u.anon, v.anon), max(u.file, v.file), max(u.pss, v.pss), max(u.rss, v.rss),
	}
}

type jobRun struct {
	began time.Time
	took  time.Duration
	code  map[string]int
	said  map[string]string
	ended map[string]time.Time
}

func (b *batch) job(ctx context.Context, name string, parallel int, agents []*jobAgent, flags ...string) jobRun {
	t := b.t
	dir := t.TempDir()
	var names bytes.Buffer
	for _, a := range agents {
		fmt.Fprintln(&names, a.id)
	}
	if err := os.WriteFile(filepath.Join(dir, "names"), names.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`%q session move "$1" --to native --served-roles all --servers %q --sign-in-url %q --token-file %q %s > %q/"$1".out 2> %[7]q/"$1".err; code=$?; date +%%s.%%N > %[7]q/"$1".end; echo $code > %[7]q/"$1".code`,
		b.admin, b.hub, b.signIn, b.token, strings.Join(flags, " "), dir, dir)
	c := exec.CommandContext(ctx, "xargs", "-a", filepath.Join(dir, "names"), "-P", strconv.Itoa(parallel), "-I{}", "sh", "-c", line, "move", "{}")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	var errout bytes.Buffer
	c.Stderr = &errout
	ports := map[string]string{}
	portOf := func(url, what string) {
		if n, err := strconv.Atoi(url[strings.LastIndexByte(url, ':')+1:]); err == nil {
			ports[fmt.Sprintf("%04X", n)] = what
		}
	}
	for url := range strings.SplitSeq(b.hub, ",") {
		portOf(url, "hub")
	}
	portOf(b.signIn, "sign-in")
	before := b.cpu()
	run := jobRun{began: time.Now(), code: map[string]int{}, said: map[string]string{}, ended: map[string]time.Time{}}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	var most jobUse
	var average jobUse
	samples := 0
	for waiting := true; waiting; {
		select {
		case err := <-done:
			waiting = false
			if err != nil {
				t.Logf("%s: xargs ended with %v %s", name, err, errout.String())
			}
		case <-time.After(time.Second):
			now := b.use(ports)
			most = most.most(now)
			if now.processes == len(agents) {
				samples++
				average.anon += now.anon
				average.rss += now.rss
			}
		}
	}
	run.took = time.Since(run.began)
	if most.processes == 0 && run.took > 5*time.Second {
		t.Errorf("%s: the meter saw no process of %s", name, b.admin)
	}
	after := b.cpu()
	for i := range after {
		after[i] -= before[i]
	}
	codes := map[string]int{}
	for _, a := range agents {
		read := func(what string) string {
			text, _ := os.ReadFile(filepath.Join(dir, a.id+what))
			return string(text)
		}
		code, err := strconv.Atoi(strings.TrimSpace(read(".code")))
		if err != nil {
			code = -1
		}
		run.code[a.id], run.said[a.id] = code, read(".err")+read(".out")
		if end, err := strconv.ParseFloat(strings.TrimSpace(read(".end")), 64); err == nil {
			run.ended[a.id] = time.UnixMicro(int64(end * 1e6))
		}
		codes[strconv.Itoa(code)]++
	}
	var took []time.Duration
	for _, end := range run.ended {
		took = append(took, end.Sub(run.began))
	}
	t.Logf("RESULT %s: %d sessions, -P %d, over after %s; exit codes %s; from the start of the Job to the end of a move %s", name, len(agents), parallel, run.took.Round(time.Second), batchCounts(codes), spread(took))
	t.Logf("RESULT %s: at most at once: %d processes with %d threads, %d connections to the hub, %d to the sign-in service; memory of their own %d MiB, program text in memory %d MiB, sum of the resident sizes %d MiB, sum of the shares (Pss) %d MiB",
		name, most.processes, most.threads, most.connections, most.signIns, most.anon>>10, most.file>>10, most.rss>>10, most.pss>>10)
	if samples > 0 {
		t.Logf("RESULT %s: on average over %d samples with all processes: memory of their own %d MiB, resident %d MiB", name, samples, average.anon>>10/int64(samples), average.rss>>10/int64(samples))
	}
	if state := c.ProcessState; state != nil {
		t.Logf("RESULT %s: processor time of all its processes: %s user, %s system; the largest process %v", name, state.UserTime().Round(10*time.Millisecond), state.SystemTime().Round(10*time.Millisecond), largest(state))
	}
	t.Logf("RESULT %s: processor time of the three sign-in processes and the listener: %s", name, after)
	shown := 0
	for _, a := range agents {
		if run.code[a.id] != 0 && shown < 5 {
			shown++
			t.Logf("%s: the move of %s ended with %d:\n%s", name, a.id, run.code[a.id], run.said[a.id])
		}
	}
	t.Logf("%s: one move in full:\n%s", name, run.said[agents[len(agents)/2].id])
	return run
}

func largest(state *os.ProcessState) string {
	if usage, ok := state.SysUsage().(*syscall.Rusage); ok {
		return fmt.Sprintf("%d MiB", usage.Maxrss>>10)
	}
	return "unknown"
}

func (b *batch) told(name string, began time.Time, agents []*jobAgent) {
	t := b.t
	acts := map[string]map[int]map[string]int{}
	refused, firstRefused := 0, 0
	for _, a := range agents {
		a.mu.Lock()
		for _, at := range a.refusals {
			if d := at.Sub(began); d >= 0 && d < 10*time.Minute {
				refused++
			}
			firstRefused++
		}
		for _, act := range a.acts {
			minute := int(act.at.Sub(began) / time.Minute)
			if act.at.Before(began) {
				minute = -1
			}
			if acts[act.what] == nil {
				acts[act.what] = map[int]map[string]int{}
			}
			if acts[act.what][minute] == nil {
				acts[act.what][minute] = map[string]int{}
			}
			acts[act.what][minute][act.answer]++
		}
		a.mu.Unlock()
	}
	t.Logf("RESULT %s: the listener refused %d registrations of these agents in the first 10 minutes, and %d in all", name, refused, firstRefused)
	for what, minutes := range acts {
		for _, minute := range slices.Sorted(maps.Keys(minutes)) {
			t.Logf("RESULT %s: in minute %d after the start each agent %s: %s", name, minute, what, batchCounts(minutes[minute]))
		}
	}
}

func (b *batch) roleHolders(name string, agents []*jobAgent, asker *jobAgent) {
	held := map[string]int{}
	for _, a := range agents {
		status, text := b.call(asker, http.MethodGet, "/v1/roles/"+a.role, nil)
		var holder struct {
			SessionID string `json:"holder"`
			State     string `json:"holder_state"`
		}
		_ = json.Unmarshal([]byte(text), &holder)
		who := "nobody"
		switch holder.SessionID {
		case a.id:
			who = "the same agent"
		case "":
		default:
			who = holder.SessionID
		}
		held[fmt.Sprintf("%d, %s, %s", status, who, holder.State)]++
	}
	b.t.Logf("RESULT %s: who holds the roles at the listener: %s", name, batchCounts(held))
}

const (
	otherAgents       = 30
	otherSignInEvery  = 400 * time.Millisecond
	otherHeartbeatAll = 80 * time.Millisecond
)

func (b *batch) agentsThatDoNotMove(wait *sync.WaitGroup, stop <-chan struct{}) {
	t := b.t
	agents := b.agents(t, "stays", otherAgents)
	b.every(wait, stop, otherSignInEvery, 0, func(k int) {
		wait.Go(func() {
			a := agents[k%len(agents)]
			began := time.Now()
			status, answer := a.brokers[k%len(a.brokers)].exchange(t, a.form(t))
			b.sample("agents that do not move: a token request", time.Since(began))
			token, _ := answer["access_token"].(string)
			if status != http.StatusOK || token == "" {
				b.fault(fmt.Sprintf("agents that do not move: a token request: %d %v", status, answer["error"]))
				return
			}
			a.keepContext(t, token, answer)
			a.mu.Lock()
			a.token = token
			a.mu.Unlock()
			began = time.Now()
			conn, err := a.signIn(token)
			b.sample("agents that do not move: a sign-in at the hub", time.Since(began))
			if err != nil {
				b.fault("agents that do not move: a sign-in at the hub: " + err.Error())
				return
			}
			conn.Close()
		})
	})
	b.every(wait, stop, otherHeartbeatAll, 40*time.Millisecond, func(k int) {
		wait.Go(func() {
			a := agents[k%len(agents)]
			began := time.Now()
			status, text := b.call(a, http.MethodPost, "/v1/interests/subscribe", map[string]any{
				"session_id": a.id, "self_subscribed": true, "topics": append([]string{a.follows}, b.alsoFollows...), "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
			})
			b.sample("agents that do not move: a heartbeat", time.Since(began))
			if status != http.StatusOK {
				b.fault(fmt.Sprintf("agents that do not move: a heartbeat: %d %s", status, jobReason(status, text)))
			}
		})
	})
}

func (b *batch) phasesOf(job string, over <-chan struct{}) {
	began := time.Now()
	for _, phase := range []struct {
		name  string
		after time.Duration
	}{{": 1, its first minute", 0}, {": 2, from minute 1 to 11:30", time.Minute}, {": 3, from minute 11:30", 11*time.Minute + 30*time.Second}} {
		select {
		case <-over:
			return
		case <-time.After(time.Until(began.Add(phase.after))):
		}
		b.inPhase(job + phase.name)
	}
}

func runJob(t *testing.T, count, loginConnections int) {
	b := newJobBatchOn(t, deployedTimesBuild(), loginConnections)
	probe := b.session(t, "probe")
	stop := make(chan struct{})
	b.inPhase("0 getting ready")
	watching := b.watch(probe, stop)
	t.Cleanup(func() { b.report() })
	began := time.Now()
	agents := b.agents(t, "job", count)
	other := b.agents(t, "other", 1)[0]
	t.Logf("%d agents signed in, registered with their own tokens and claimed a role each in %s", count, time.Since(began).Round(time.Second))
	var wait sync.WaitGroup
	for i, a := range agents {
		b.runs(&wait, stop, a, i, count)
	}
	b.runs(&wait, stop, other, 0, 1)
	b.agentsThatDoNotMove(&wait, stop)
	testwait.Pause(10 * time.Second)
	b.inPhase("0 nothing moves")
	testwait.Pause(2 * time.Minute)
	b.roleHolders("before the Job", agents, other)
	over := make(chan struct{})
	go b.phasesOf("the Job", over)
	taker := make(chan struct{})
	go func() {
		defer close(taker)
		testwait.Pause(6 * time.Minute)
		b.roleHolders("6 minutes after the start", agents, other)
		for _, a := range agents[:min(5, count)] {
			status, text := b.call(other, http.MethodPost, "/v1/roles/set", map[string]any{"session_id": other.id, "role": a.role})
			t.Logf("RESULT another agent's ordinary claim of %s, 6 minutes after the start, is answered %d %s", a.role, status, text)
		}
	}()
	first := b.job(t.Context(), "the Job", count, agents)
	close(over)
	<-taker
	b.told("the Job", first.began, agents)
	b.inPhase("the new side")
	var in []time.Duration
	var mu sync.Mutex
	var signing sync.WaitGroup
	for i, a := range agents {
		if first.code[a.id] != 0 {
			t.Errorf("the move of %s ended with %d", a.id, first.code[a.id])
			continue
		}
		signing.Go(func() {
			token, path, err := b.tokenOf(t, a.batchSession, i)
			if err != nil || path != "native" {
				t.Errorf("%s is told %q after its move: %v", a.id, path, err)
				return
			}
			a.native = a.admitted(t, token, "native")
			a.mu.Lock()
			a.token, a.told, a.inNative = token, path, time.Now()
			a.mu.Unlock()
			mu.Lock()
			in = append(in, a.inNative.Sub(first.ended[a.id]))
			mu.Unlock()
		})
	}
	signing.Wait()
	t.Logf("RESULT all agents sign in on the new side: after the end of their move %s", spread(in))
	b.roleHolders("after the move", agents, other)
	b.inPhase("the same Job again")
	again := b.job(t.Context(), "the same Job again", count, agents)
	for _, a := range agents {
		if again.code[a.id] != 0 {
			t.Errorf("the second move of %s ended with %d", a.id, again.code[a.id])
		}
	}
	close(stop)
	wait.Wait()
	watching.Wait()
	for _, a := range agents {
		start := b.start(t, a.batchSession)
		a.places[1] = start.Seq
		if start.Source != native.StartSourceServer || len(start.Lost) > 0 {
			t.Errorf("the new side of %s starts at %+v", a.id, start)
		}
	}
	sessions := make([]*batchSession, count)
	for i, a := range agents {
		sessions[i] = a.batchSession
	}
	b.divides("the Job", sessions, func(m *batchSession) (uint64, uint64, int) { return 0, m.places[1], 0 })
	waited := []time.Duration{}
	for _, a := range agents {
		a.batchSession.mu.Lock()
		for n, seq := range a.seqs {
			if seq > a.places[1] {
				waited = append(waited, first.ended[a.id].Sub(a.sentAt[n]))
				break
			}
		}
		a.batchSession.mu.Unlock()
	}
	t.Logf("RESULT the first message that waits for the new side was sent this long before the end of its move: %s", spread(waited))
	t.Logf("the listener's log of the consumers that it deleted: %d lines", strings.Count(b.listener.Output.Lines("handed over"), "\n"))
}

func TestZJobOf25(t *testing.T) { runJob(t, 25, loginConnectionsInProduction) }

func TestZJobOf50(t *testing.T) { runJob(t, 50, loginConnectionsInProduction) }

func TestZJobOf100(t *testing.T) { runJob(t, 100, loginConnectionsInProduction) }

func TestZJobOf300(t *testing.T) { runJob(t, 300, loginConnectionsInProduction) }

func TestZJobOf300WithARoomyDatabase(t *testing.T) { runJob(t, 300, 0) }

func TestZJobOf10InShort(t *testing.T) {
	b := newJobBatch(t, pathBuild("7s"))
	agents := b.agents(t, "short", 10)
	began := time.Now()
	run := b.job(t.Context(), "ten in short", 10, agents)
	b.roleHolders("ten in short", agents, b.agents(t, "other", 1)[0])
	for _, a := range agents {
		if run.code[a.id] != 0 {
			t.Errorf("the move of %s ended with %d", a.id, run.code[a.id])
		}
	}
	t.Logf("in %s", time.Since(began))
	_ = nats.DefaultURL
}

func (m *batchSession) gotTimes(text string, after time.Time) (times int, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, got := range m.texts {
		if strings.Contains(got.text, text+"-end") {
			if times++; times == 1 {
				took = got.at.Sub(after)
			}
		}
	}
	return times, took
}

func TestZOneRunningAgent(t *testing.T) {
	b := newJobBatch(t, deployedTimesBuild())
	one, other := b.agents(t, "one", 1)[0], b.agents(t, "other", 1)[0]
	stop := make(chan struct{})
	var wait sync.WaitGroup
	b.runs(&wait, stop, one, 0, 1)
	b.runs(&wait, stop, other, 0, 1)
	type sent struct {
		what, text string
		to         *jobAgent
		at         time.Time
	}
	var all []sent
	began := time.Now()
	acts := func(when string) {
		send := func(what string, by, to *jobAgent, body map[string]any) {
			text := strings.NewReplacer(" ", "-", ",", "").Replace(when + "-" + what)
			at := time.Now()
			var status int
			var answer string
			if role, is := body["role"].(string); is {
				status, answer = b.sendsToRole(by, role, text+"-end")
			} else {
				body["message"] = text + "-end"
				status, answer = b.call(by, http.MethodPost, "/v1/messages/send", body)
			}
			t.Logf("RESULT %s (%s after the start), %s: %d %.600s", when, at.Sub(began).Round(time.Second), what, status, answer)
			all = append(all, sent{when + ", " + what, text, to, at})
		}
		status, text := b.beat(one)
		t.Logf("RESULT %s (%s after the start), its registration: %d %.400s", when, time.Since(began).Round(time.Second), status, text)
		send("it sends to another agent", one, other, map[string]any{"target_session": other.id})
		send("it sends to a role", one, other, map[string]any{"role": other.role})
		send("its task subagent sends to another agent", one, other, map[string]any{"target_session": other.id, "source_session": native.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(one.id)) + "~Helper"})
		send("another agent sends to it", other, one, map[string]any{"target_session": one.id})
		send("another agent sends to its role", other, one, map[string]any{"role": one.role})
		for _, role := range []string{other.role, one.role} {
			status, text := b.call(one, http.MethodGet, "/v1/roles/"+role, nil)
			t.Logf("RESULT %s, it looks up %s: %d %.500s", when, role, status, text)
		}
		status, text = b.call(one, http.MethodPost, "/v1/interests/subscribe", map[string]any{
			"session_id": one.id, "self_subscribed": true, "topics": []string{one.follows, "notifications.team.new-topic"}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})
		t.Logf("RESULT %s, it follows a new topic: %d %.500s", when, status, text)
		if status == http.StatusOK {
			b.beat(one)
		}
	}
	testwait.Pause(20 * time.Second)
	acts("before the move")
	began = time.Now()
	done := make(chan jobRun, 1)
	go func() { done <- b.job(t.Context(), "one alone", 1, []*jobAgent{one}) }()
	for _, minute := range []time.Duration{1, 3, 5, 7, 9, 11} {
		testwait.Pause(time.Until(began.Add(minute * time.Minute)))
		acts(fmt.Sprintf("minute %d", minute))
	}
	run := <-done
	if run.code[one.id] != 0 {
		t.Errorf("the move ended with %d", run.code[one.id])
	}
	acts("right after the move and before its sign-in on native")
	token, path, err := b.tokenOf(t, one.batchSession, 0)
	if err != nil || path != "native" {
		t.Fatalf("it is told %q: %v", path, err)
	}
	one.native = one.admitted(t, token, "native")
	one.mu.Lock()
	one.token, one.told = token, path
	one.mu.Unlock()
	acts("on native")
	testwait.Pause(10 * time.Second)
	close(stop)
	wait.Wait()
	for _, each := range all {
		times, took := each.to.gotTimes(each.text, each.at)
		t.Logf("RESULT arrived on the old side: %s: %d times, the first %s after it was sent", each.what, times, took.Round(time.Millisecond))
	}
	log := b.start(t, one.batchSession)
	t.Logf("RESULT native starts at %+v", log)
	for _, topic := range []string{"notifications.role." + one.role, "notifications.agent." + one.id, "notifications.>"} {
		var found []string
		sub, err := b.js.SubscribeSync(topic, nats.OrderedConsumer())
		if err != nil {
			t.Logf("the log of %s: %v", topic, err)
			continue
		}
		for {
			msg, err := sub.NextMsg(2 * time.Second)
			if err != nil {
				break
			}
			if at := strings.Index(string(msg.Data), "-end"); at > 0 && !strings.Contains(string(msg.Data), "mail-") {
				if meta, err := msg.Metadata(); err == nil {
					text := string(msg.Data)
					for _, each := range all {
						if strings.Contains(text, each.text+"-end") {
							found = append(found, fmt.Sprintf("%d on %s: %s", meta.Sequence.Stream, msg.Subject, each.text))
						}
					}
				}
			}
		}
		_ = sub.Unsubscribe()
		t.Logf("RESULT the log holds on %s: %s", topic, strings.Join(found, "; "))
	}
	lines := strings.Split(strings.TrimSpace(b.listener.Output.Lines(one.id)), "\n")
	t.Logf("the listener said of it, %d lines:", len(lines))
	for _, line := range lines[max(0, len(lines)-60):] {
		t.Logf("  %.500s", line)
	}
}
