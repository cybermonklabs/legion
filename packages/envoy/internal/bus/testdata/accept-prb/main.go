// Command accept-prb is the acceptance run of cybermonklabs/legion#11088 (INFRA-3663, PR B of
// plan-ci-on-github-lane-md revision 11) on real nats-server processes. Each scenario starts its
// own three-member cluster of the nats-server binary -nats-server names, provisions the buckets a
// listener copies (bustest.Provision), and starts envoy-listener binaries as the session listener
// against it. It prints one PASS, FAIL or UNKNOWN line per check and exits 0 when every check
// passed, 1 when one failed, and 2 when none failed but one could not be read.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	natsServer = flag.String("nats-server", "", "the nats-server binary every member runs")
	natsLabel  = flag.String("nats-label", "", "the nats-server build's name in the output")
	listenerG6 = flag.String("g6", "", "envoy-listener at the PR head (stream generation 6)")
	listenerS7 = flag.String("g7-superset", "", "envoy-listener of generation 7 that adds notifications.envoy.github_rate.>")
	listenerN7 = flag.String("g7-narrower", "", "envoy-listener of generation 7 that drops notifications.ghostwispr.>")
	listenerG5 = flag.String("main", "", "envoy-listener at main before PR B (stream generation 5)")
	workDir    = flag.String("work", "", "a directory for the members' stores and every process's log")
	only       = flag.String("run", "", "a regular expression of the scenarios to run")
)

const (
	generationKey = "dispatch.stream-generation"
	machine       = "accept"
	apiToken      = "accept-token"
	settle        = 3 * time.Second
	leaveWait     = 30 * time.Second
)

var failed, unknown int

func pass(scenario, format string, args ...any) {
	fmt.Printf("PASS [%s] %s %s\n", *natsLabel, scenario, fmt.Sprintf(format, args...))
}

func fail(scenario, format string, args ...any) {
	failed++
	fmt.Printf("FAIL [%s] %s %s\n", *natsLabel, scenario, fmt.Sprintf(format, args...))
}

func unknownf(scenario, format string, args ...any) {
	unknown++
	fmt.Printf("UNKNOWN [%s] %s %s\n", *natsLabel, scenario, fmt.Sprintf(format, args...))
}

func note(scenario, format string, args ...any) {
	fmt.Printf("NOTE [%s] %s %s\n", *natsLabel, scenario, fmt.Sprintf(format, args...))
}

// check is pass when ok and fail otherwise.
func check(scenario string, ok bool, format string, args ...any) bool {
	if ok {
		pass(scenario, format, args...)
	} else {
		fail(scenario, format, args...)
	}
	return ok
}

// abort ends a scenario that could not set itself up: its remaining checks are UNKNOWN, never PASS.
type abort struct{ reason string }

func must(scenario string, err error, what string) {
	if err != nil {
		panic(abort{fmt.Sprintf("%s: %s: %v", scenario, what, err)})
	}
}

func main() {
	flag.Parse()
	if *natsServer == "" || *listenerG6 == "" || *workDir == "" {
		fmt.Fprintln(os.Stderr, "accept-prb: -nats-server, -g6 and -work are required")
		os.Exit(64)
	}
	if out, err := exec.Command(*natsServer, "--version").CombinedOutput(); err == nil {
		fmt.Printf("nats-server %s: %s", *natsLabel, out)
	}
	scenarios := []struct {
		name string
		run  func(string)
	}{
		{"S1-create-then-unchanged", scenarioCreateThenUnchanged},
		{"S1-differing-keeper-not-updated", scenarioDifferingKeeper},
		{"S1-overlapping-filters-refused", scenarioOverlapRefused},
		{"S2-superset-retires-lower", scenarioSupersetRetires},
		{"S2-control-delete-before-create-loses", scenarioControlDeleteFirst},
		{"S2-narrower-leaves-lower-with-warn", scenarioNarrowerWarns},
		{"S2-older-build-after-newer", scenarioOlderAfterNewer},
		{"S3-retention-unset", func(s string) { scenarioRetention(s, nil, nats.LimitsPolicy) }},
		{"S3-retention-limits", func(s string) {
			scenarioRetention(s, []string{"ENVOY_NOTIFICATIONS_RETENTION=limits"}, nats.LimitsPolicy)
		}},
		{"S3-retention-interest", func(s string) {
			scenarioRetention(s, []string{"ENVOY_NOTIFICATIONS_RETENTION=interest"}, nats.InterestPolicy)
		}},
		{"S3-limits-on-interest-stream", scenarioLimitsOnInterest},
		{"S3-consumer-deletes-keep-non-ci", func(s string) { scenarioConsumerDeletes(s, true) }},
		{"S3-control-consumer-deletes-without-keeper", func(s string) { scenarioConsumerDeletes(s, false) }},
		{"S4-unknown-value-refused", scenarioUnknownValue},
		{"S6-rollback-main-on-interest-stream", scenarioRollbackMain},
		{"S6-rollback-procedure", scenarioRollbackProcedure},
	}
	var match *regexp.Regexp
	if *only != "" {
		match = regexp.MustCompile(*only)
	}
	for _, s := range scenarios {
		if match != nil && !match.MatchString(s.name) {
			continue
		}
		runScenario(s.name, s.run)
	}
	fmt.Printf("SUMMARY [%s] failed=%d unknown=%d\n", *natsLabel, failed, unknown)
	switch {
	case failed > 0:
		os.Exit(1)
	case unknown > 0:
		os.Exit(2)
	}
}

func runScenario(name string, run func(string)) {
	began := time.Now()
	fmt.Printf("=== %s [%s]\n", name, *natsLabel)
	defer func() {
		if r := recover(); r != nil {
			if a, ok := r.(abort); ok {
				unknownf(name, "setup failed, so its remaining checks are not read: %s", a.reason)
			} else {
				unknownf(name, "panic: %v", r)
			}
		}
		stopAll()
		fmt.Printf("--- %s [%s] %s\n", name, *natsLabel, time.Since(began).Round(time.Millisecond))
	}()
	run(name)
}

// --- processes ---

var running []*process

type process struct {
	name string
	cmd  *exec.Cmd
	log  string
	done chan struct{}
	err  error
}

func startProcess(name, logPath string, cmd *exec.Cmd) (*process, error) {
	f, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return nil, err
	}
	p := &process{name: name, cmd: cmd, log: logPath, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		_ = f.Close()
		close(p.done)
	}()
	running = append(running, p)
	return p, nil
}

func (p *process) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// stop sends SIGTERM and waits up to a minute, then kills.
func (p *process) stop() {
	if p.exited() {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(time.Minute):
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
}

func stopAll() {
	for i := len(running) - 1; i >= 0; i-- {
		running[i].stop()
	}
	running = nil
}

func (p *process) output() string {
	b, _ := os.ReadFile(p.log)
	return string(b)
}

// --- the cluster ---

type member struct {
	conf    string
	monitor string
	proc    *process
}

type hub struct {
	name    string
	dir     string
	urls    []string
	members []*member
	conn    *nats.Conn
	js      nats.JetStreamContext
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(abort{"hold a port: " + err.Error()})
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func startHub(scenario string) *hub {
	name := strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(scenario, "-"))
	dir := filepath.Join(*workDir, *natsLabel, name)
	must(scenario, os.MkdirAll(dir, 0o700), "make the hub's directory")
	h := &hub{name: name, dir: dir}
	var client, route, monitor [3]int
	var routes []string
	for i := range 3 {
		client[i], route[i], monitor[i] = freePort(), freePort(), freePort()
		routes = append(routes, fmt.Sprintf("nats-route://127.0.0.1:%d", route[i]))
		h.urls = append(h.urls, fmt.Sprintf("nats://127.0.0.1:%d", client[i]))
	}
	for i := range 3 {
		store := filepath.Join(dir, fmt.Sprintf("n%d", i))
		must(scenario, os.MkdirAll(store, 0o700), "make a member's store")
		conf := filepath.Join(dir, fmt.Sprintf("n%d.conf", i))
		body := fmt.Sprintf(`server_name: %s-n%d
listen: 127.0.0.1:%d
http: 127.0.0.1:%d
jetstream {
  store_dir: %q
  max_file_store: 1T
  max_memory_store: 1G
}
cluster {
  name: accept
  listen: 127.0.0.1:%d
  routes: [%s]
}
`, name, i, client[i], monitor[i], store, route[i], strings.Join(routes, ", "))
		must(scenario, os.WriteFile(conf, []byte(body), 0o600), "write a member's configuration")
		h.members = append(h.members, &member{conf: conf, monitor: fmt.Sprintf("http://127.0.0.1:%d", monitor[i])})
	}
	for i := range h.members {
		h.startMember(scenario, i)
	}
	h.awaitReady(scenario)
	conn, err := nats.Connect(strings.Join(h.urls, ","), nats.Name("accept-prb"), nats.MaxReconnects(-1))
	must(scenario, err, "connect to the hub")
	h.conn = conn
	h.js, err = conn.JetStream(nats.MaxWait(10 * time.Second))
	must(scenario, err, "open JetStream")
	must(scenario, bustest.Provision(conn, 3), "provision the buckets a listener copies")
	return h
}

func (h *hub) startMember(scenario string, i int) {
	m := h.members[i]
	p, err := startProcess(fmt.Sprintf("%s-n%d", h.name, i), filepath.Join(h.dir, fmt.Sprintf("n%d.%d.log", i, time.Now().UnixNano())),
		exec.Command(*natsServer, "-c", m.conf))
	must(scenario, err, "start a member")
	m.proc = p
}

// awaitReady waits until every member answers /healthz and reports a meta leader of a group of 3.
func (h *hub) awaitReady(scenario string) {
	deadline := time.Now().Add(2 * time.Minute)
	for _, m := range h.members {
		for {
			if ok, _ := memberReady(m.monitor); ok {
				break
			}
			if m.proc.exited() {
				panic(abort{fmt.Sprintf("%s: member %s exited: %s", scenario, m.conf, m.proc.output())})
			}
			if time.Now().After(deadline) {
				_, why := memberReady(m.monitor)
				panic(abort{fmt.Sprintf("%s: member %s not ready: %s", scenario, m.monitor, why)})
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func memberReady(monitor string) (bool, string) {
	resp, err := http.Get(monitor + "/healthz")
	if err != nil {
		return false, err.Error()
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, resp.Status
	}
	resp, err = http.Get(monitor + "/jsz")
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	var jsz struct {
		Meta *struct {
			Leader      string `json:"leader"`
			ClusterSize int    `json:"cluster_size"`
		} `json:"meta_cluster"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&jsz); err != nil {
		return false, err.Error()
	}
	if jsz.Meta == nil || jsz.Meta.Leader == "" || jsz.Meta.ClusterSize != 3 {
		return false, fmt.Sprintf("meta %+v", jsz.Meta)
	}
	return true, ""
}

// restartMember stops member i with SIGTERM and starts it again on its store, then waits for the
// cluster and the stream to have a leader with every copy current.
func (h *hub) restartMember(scenario string, i int) {
	h.members[i].proc.stop()
	h.startMember(scenario, i)
	h.awaitReady(scenario)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		info, err := h.js.StreamInfo(bus.Stream)
		if err == nil && info.Cluster != nil && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == 2 &&
			info.Cluster.Replicas[0].Current && info.Cluster.Replicas[1].Current {
			return
		}
		if time.Now().After(deadline) {
			panic(abort{fmt.Sprintf("%s: the stream after member %d's restart: %+v %v", scenario, i, info, err)})
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// --- listeners ---

type listener struct {
	*process
	label string
}

func (h *hub) startListener(scenario, binary, label string, env ...string) *listener {
	home := filepath.Join(h.dir, "home-"+label)
	must(scenario, os.MkdirAll(home, 0o700), "make the listener's home")
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + home,
		"PORT=0",
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine,
		"NATS_URLS=" + strings.Join(h.urls, ","),
		"ENVOY_API_TOKEN=" + apiToken,
		"ENVOY_NATS_REPLICAS=3",
	}, env...)
	p, err := startProcess(label, filepath.Join(h.dir, fmt.Sprintf("%s.%d.log", label, time.Now().UnixNano())), cmd)
	must(scenario, err, "start the listener "+label)
	return &listener{process: p, label: label}
}

// startReady starts a listener and waits for its ready line, which it logs after its retention
// steps (bus.Client.HoldRetention runs before it, cmd/listener/main.go).
func (h *hub) startReady(scenario, binary, label string, env ...string) *listener {
	l := h.startListener(scenario, binary, label, env...)
	l.awaitOutput(scenario, "envoy-listener ready (NATS connected)", 3*time.Minute)
	return l
}

func (l *listener) awaitOutput(scenario, text string, d time.Duration) {
	deadline := time.Now().Add(d)
	for !strings.Contains(l.output(), text) {
		if l.exited() {
			panic(abort{fmt.Sprintf("%s: %s exited before %q: %v\n%s", scenario, l.label, text, l.err, tail(l.output(), 60))})
		}
		if time.Now().After(deadline) {
			panic(abort{fmt.Sprintf("%s: %s logged no %q in %s\n%s", scenario, l.label, text, d, tail(l.output(), 60))})
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// textLine is a line of Go's default slog handler, which writes through the log package:
// `2006/01/02 15:04:05 LEVEL msg key=value ...`.
var textLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? (DEBUG|INFO|WARN|ERROR)(?:[+-]\d+)? (.*)$`)

// textAttr is the value of key in rest, a text line's message and attributes.
func textAttr(rest, key string) string {
	m := regexp.MustCompile(`(?:^| )` + regexp.QuoteMeta(key) + `=("(?:[^"\\]|\\.)*"|\[[^\]]*\]|\S+)`).FindStringSubmatch(rest)
	if m == nil {
		return ""
	}
	if strings.HasPrefix(m[1], `"`) {
		if v, err := strconv.Unquote(m[1]); err == nil {
			return v
		}
	}
	return m[1]
}

// logRecords are the listener's log lines, JSON or the default handler's text, each as a record
// with its msg (for a text line, its message and attributes), level, durable and outside.
func (l *listener) logRecords() []map[string]any {
	var out []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(l.output()))
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var rec map[string]any
		if json.Unmarshal(scanner.Bytes(), &rec) == nil {
			out = append(out, rec)
			continue
		}
		if m := textLine.FindStringSubmatch(scanner.Text()); m != nil {
			out = append(out, map[string]any{"msg": m[2], "level": m[1], "durable": textAttr(m[2], "durable"),
				"outside": textAttr(m[2], "outside"), "text": true})
		}
	}
	return out
}

// records are the listener's log lines whose msg contains text.
func (l *listener) records(text string) []map[string]any {
	var out []map[string]any
	for _, rec := range l.logRecords() {
		if msg, _ := rec["msg"].(string); strings.Contains(msg, text) {
			out = append(out, rec)
		}
	}
	return out
}

// lines are the listener's raw output lines that contain text, for a failure's evidence.
func (l *listener) lines(text string) []string {
	var out []string
	for _, line := range strings.Split(l.output(), "\n") {
		if strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

func level(rec map[string]any) string {
	for _, key := range []string{"level", "severity"} {
		if v, ok := rec[key].(string); ok {
			return strings.ToUpper(v)
		}
	}
	return ""
}

// problems are the listener's WARN and ERROR lines, for the record.
func (l *listener) problems() []string {
	var out []string
	for _, rec := range l.logRecords() {
		switch level(rec) {
		case "WARN", "WARNING", "ERROR", "CRITICAL":
			msg, _ := rec["msg"].(string)
			out = append(out, level(rec)+" "+msg)
		}
	}
	return out
}

// --- reads ---

func (h *hub) stream(scenario string) *nats.StreamInfo {
	info, err := h.js.StreamInfo(bus.Stream)
	must(scenario, err, "read the stream")
	return info
}

func generation(info *nats.StreamInfo) string { return info.Config.Metadata[generationKey] }

func keeper(n int) string { return fmt.Sprintf("keep-to-max-age-g%d", n) }

func (h *hub) consumer(name string) (*nats.ConsumerInfo, error) {
	return h.js.ConsumerInfo(bus.Stream, name)
}

func (h *hub) exists(scenario, name string) bool {
	_, err := h.consumer(name)
	if errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrStreamNotFound) {
		return false
	}
	must(scenario, err, "read the consumer "+name)
	return true
}

// evidence prints, as notes, up to ten of l's raw output lines that contain each keyword.
func evidence(scenario string, l *listener, keywords ...string) {
	for _, keyword := range keywords {
		lines := l.lines(keyword)
		if len(lines) > 10 {
			lines = lines[:10]
		}
		note(scenario, "%s: %d lines with %q", l.label, len(l.lines(keyword)), keyword)
		for _, line := range lines {
			note(scenario, "  %s", line)
		}
	}
}

// consumers lists every consumer of the stream with its filters: the census of the hub.
func (h *hub) consumers(scenario string) map[string][]string {
	out := map[string][]string{}
	for info := range h.js.Consumers(bus.Stream) {
		filters := slices.Clone(info.Config.FilterSubjects)
		if info.Config.FilterSubject != "" {
			filters = append(filters, info.Config.FilterSubject)
		}
		out[info.Name] = filters
	}
	return out
}

func (h *hub) census(scenario string) {
	all := h.consumers(scenario)
	names := make([]string, 0, len(all))
	for name := range all {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		filters := all[name]
		if len(filters) > 4 {
			note(scenario, "census consumer %s: %d filters", name, len(filters))
		} else {
			note(scenario, "census consumer %s: filters %v", name, filters)
		}
	}
}

// expectedKeeperFilters is part 1's keeper for a stream that carries subjects: each subject as it
// is, but notifications.github.>, which becomes notifications.github.*.*.<kind> and
// notifications.github.*.*.<kind>.> for each kind of contracts.GithubTopicKinds but ci. It is
// written from the plan, not from the PR's retentionFilters.
func expectedKeeperFilters(subjects []string) []string {
	var out []string
	for _, s := range subjects {
		if s != "notifications.github.>" {
			out = append(out, s)
			continue
		}
		for _, kind := range contracts.GithubTopicKinds {
			if kind == "ci" {
				continue
			}
			out = append(out, "notifications.github.*.*."+kind, "notifications.github.*.*."+kind+".>")
		}
	}
	slices.Sort(out)
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func (h *hub) publish(scenario, subject string) uint64 {
	ack, err := h.js.Publish(subject, []byte(`{"accept":"`+subject+`"}`))
	must(scenario, err, "publish "+subject)
	return ack.Sequence
}

// stored reports whether the stream still holds seq.
func (h *hub) stored(scenario string, seq uint64) bool {
	_, err := h.js.GetMsg(bus.Stream, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false
	}
	must(scenario, err, fmt.Sprintf("read message %d", seq))
	return true
}

// gone waits up to leaveWait for seq to leave the stream.
func (h *hub) gone(scenario string, seq uint64) bool {
	deadline := time.Now().Add(leaveWait)
	for time.Now().Before(deadline) {
		if !h.stored(scenario, seq) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// kept checks, after settle, that seq is still stored.
func (h *hub) kept(scenario string, seq uint64) bool {
	time.Sleep(settle)
	return h.stored(scenario, seq)
}

// ackAll reads durable, a pull consumer, to its end and acknowledges every message.
func (h *hub) ackAll(scenario, durable string) {
	sub, err := h.js.PullSubscribe("", durable, nats.Bind(bus.Stream, durable))
	must(scenario, err, "bind "+durable)
	defer func() { _ = sub.Unsubscribe() }()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		info, err := h.consumer(durable)
		must(scenario, err, "read "+durable)
		if info.NumPending == 0 && info.NumAckPending == 0 {
			return
		}
		if time.Now().After(deadline) {
			panic(abort{fmt.Sprintf("%s: %s not read to its end: pending %d ack pending %d", scenario, durable, info.NumPending, info.NumAckPending)})
		}
		msgs, err := sub.Fetch(256, nats.MaxWait(2*time.Second))
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			must(scenario, err, "fetch from "+durable)
		}
		for _, msg := range msgs {
			must(scenario, msg.AckSync(), "acknowledge on "+durable)
		}
	}
}

// drained waits for durable (a push durable a listener reads) to have nothing pending or
// unacknowledged.
func (h *hub) drained(scenario, durable string) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		info, err := h.consumer(durable)
		if err == nil && info.NumPending == 0 && info.NumAckPending == 0 {
			return
		}
		if time.Now().After(deadline) {
			panic(abort{fmt.Sprintf("%s: %s not drained: %+v %v", scenario, durable, info, err)})
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (h *hub) addPull(scenario, name string, filters []string) {
	_, err := h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Durable:        name,
		FilterSubjects: filters,
		AckPolicy:      nats.AckExplicitPolicy,
		MaxDeliver:     -1,
		DeliverPolicy:  nats.DeliverAllPolicy,
	})
	must(scenario, err, "create "+name)
}

// nonCI are subjects of every non-CI stream subject a test may publish on without taking a
// listener's own lane.
var nonCI = []string{
	"notifications.github.example.repo.pr.7.review",
	"notifications.github.example.repo.workflow.ci-yml.completed",
	"notifications.agent.ses_stopped",
	"notifications.dispatch.issue.INFRA-1.updated",
	"notifications.slack.C1.message",
	"notifications.legion.tok.state",
	"notifications.ghostwispr.note.1",
	"notifications.whatsapp.chat.1",
	"notifications.team.reviewers",
}

const ciCopy = "notifications.github.example.repo.ci.workflow_job.completed"

// interestStream starts a g6 listener with interest, waits for the switch, publishes nonCI and
// acknowledges them on every other durable, so only the keeper holds them. It returns the
// listener and the stored sequences.
func interestStream(scenario string, h *hub) (*listener, []uint64) {
	l := h.startReady(scenario, *listenerG6, "g6", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	h.awaitRetention(scenario, nats.InterestPolicy)
	var seqs []uint64
	for _, s := range nonCI {
		seqs = append(seqs, h.publish(scenario, s))
	}
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	return l, seqs
}

func (h *hub) awaitRetention(scenario string, want nats.RetentionPolicy) {
	deadline := time.Now().Add(time.Minute)
	for {
		info := h.stream(scenario)
		if info.Config.Retention == want {
			return
		}
		if time.Now().After(deadline) {
			panic(abort{fmt.Sprintf("%s: the stream's retention is %s, want %s", scenario, info.Config.Retention, want)})
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (h *hub) allStored(scenario string, seqs []uint64) []uint64 {
	var lost []uint64
	for _, seq := range seqs {
		if !h.stored(scenario, seq) {
			lost = append(lost, seq)
		}
	}
	return lost
}

func keeperFiltersMatch(scenario string, h *hub, name string) {
	info, err := h.consumer(name)
	must(scenario, err, "read "+name)
	want := expectedKeeperFilters(h.stream(scenario).Config.Subjects)
	got := sorted(info.Config.FilterSubjects)
	check(scenario, slices.Equal(got, want), "%s filters are the stream's subjects with notifications.github.> as each kind but ci (%d filters; got %v want %v)",
		name, len(want), diff(got, want), diff(want, got))
	cfg := info.Config
	check(scenario, cfg.AckPolicy == nats.AckExplicitPolicy && cfg.MaxDeliver == -1 && cfg.DeliverPolicy == nats.DeliverAllPolicy &&
		cfg.InactiveThreshold == 0 && cfg.DeliverSubject == "" && info.PushBound == false,
		"%s is a pull durable, AckExplicit, MaxDeliver -1, DeliverAll, no inactive threshold (ack=%s maxdeliver=%d deliver=%s inactive=%s)",
		name, cfg.AckPolicy, cfg.MaxDeliver, cfg.DeliverPolicy, cfg.InactiveThreshold)
}

// diff is what a holds that b does not.
func diff(a, b []string) []string {
	var out []string
	for _, s := range a {
		if !slices.Contains(b, s) {
			out = append(out, s)
		}
	}
	return out
}

// --- scenarios ---

// (1) A start at generation N creates keep-to-max-age-gN when absent, and a second start leaves it
// unchanged; for both the unset setting and interest.
func scenarioCreateThenUnchanged(scenario string) {
	for _, row := range []struct {
		name string
		env  []string
		want nats.RetentionPolicy
	}{
		{"unset", nil, nats.LimitsPolicy},
		{"interest", []string{"ENVOY_NOTIFICATIONS_RETENTION=interest"}, nats.InterestPolicy},
	} {
		s := scenario + "/" + row.name
		h := startHub(s)
		check(s, !h.exists(s, keeper(6)), "no %s before the first start", keeper(6))
		l := h.startReady(s, *listenerG6, "g6-first", row.env...)
		h.awaitRetention(s, row.want)
		first, err := h.consumer(keeper(6))
		if !check(s, err == nil, "the first start created %s (%v)", keeper(6), err) {
			stopAll()
			continue
		}
		check(s, generation(h.stream(s)) == "6", "the stream is stamped generation 6 (%q)", generation(h.stream(s)))
		keeperFiltersMatch(s, h, keeper(6))
		l.stop()
		l2 := h.startReady(s, *listenerG6, "g6-second", row.env...)
		time.Sleep(settle)
		second, err := h.consumer(keeper(6))
		must(s, err, "read the keeper after the second start")
		check(s, second.Created.Equal(first.Created), "the second start left %s's creation time (%s, then %s)", keeper(6), first.Created, second.Created)
		a, _ := json.Marshal(first.Config)
		b, _ := json.Marshal(second.Config)
		check(s, string(a) == string(b), "the second start left %s's configuration unchanged", keeper(6))
		check(s, len(l2.records("retention durable differs")) == 0 && len(l2.records("not created")) == 0,
			"the second start logged no differing or failed keeper step")
		check(s, h.stream(s).Config.Retention == row.want, "the retention stays %s", row.want)
		note(s, "second start WARN/ERROR lines: %v", l2.problems())
		// Control: a start that finds no keeper creates one, with a new creation time, so the
		// creation-time check above can see a re-create.
		l2.stop()
		must(s, h.js.DeleteConsumer(bus.Stream, keeper(6)), "delete the keeper for the control")
		h.startReady(s, *listenerG6, "g6-third", row.env...)
		third, err := h.consumer(keeper(6))
		must(s, err, "read the keeper after the third start")
		check(s, !third.Created.Equal(first.Created), "control: a start after the keeper's delete creates it again with a new creation time (%s)", third.Created)
		h.census(s)
		stopAll()
	}
}

// A keeper of this build's name with other filters is neither updated nor taken for this build's:
// the stream stays limits, and the start logs it once at ERROR.
func scenarioDifferingKeeper(scenario string) {
	h := startHub(scenario)
	l := h.startReady(scenario, *listenerG6, "g6-limits")
	l.stop()
	must(scenario, h.js.DeleteConsumer(bus.Stream, keeper(6)), "delete the keeper")
	want := expectedKeeperFilters(h.stream(scenario).Config.Subjects)
	narrowed := slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == "notifications.dispatch.>" })
	h.addPull(scenario, keeper(6), narrowed)
	l = h.startReady(scenario, *listenerG6, "g6-interest", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	info, err := h.consumer(keeper(6))
	must(scenario, err, "read the keeper")
	check(scenario, !slices.Contains(info.Config.FilterSubjects, "notifications.dispatch.>"), "the differing %s was not updated", keeper(6))
	check(scenario, h.stream(scenario).Config.Retention == nats.LimitsPolicy, "the stream stays limits while the keeper differs (%s)", h.stream(scenario).Config.Retention)
	recs := l.records("retention durable differs from this build")
	check(scenario, len(recs) == 1 && level(recs[0]) == "ERROR", "one ERROR names the differing keeper (%d lines)", len(recs))
	evidence(scenario, l, "retention durable")
}

// (2) A start at N+1 on a stream whose keeper is gN creates gN+1, then deletes gN, and every message
// stored under generation N's subjects is still stored. Lower keepers that keep more are left with
// a WARN each; a lower subset keeper is deleted; a higher one is not touched.
func scenarioSupersetRetires(scenario string) {
	if *listenerS7 == "" {
		unknownf(scenario, "no -g7-superset binary")
		return
	}
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	h.addPull(scenario, keeper(4), []string{"notifications.agent.>", "notifications.team.>"})
	h.addPull(scenario, keeper(3), []string{"notifications.agent.>", "notifications.github.*.*.ci.>"})
	h.addPull(scenario, keeper(2), nil)
	h.addPull(scenario, keeper(8), []string{"notifications.agent.>"})
	before := h.consumers(scenario)
	l7 := h.startReady(scenario, *listenerS7, "g7-superset", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	info := h.stream(scenario)
	check(scenario, generation(info) == "7", "the stream is stamped generation 7 (%q)", generation(info))
	check(scenario, slices.Contains(info.Config.Subjects, "notifications.envoy.github_rate.>"), "the stream carries the added subject")
	check(scenario, h.exists(scenario, keeper(7)), "%s was created", keeper(7))
	if h.exists(scenario, keeper(7)) {
		keeperFiltersMatch(scenario, h, keeper(7))
	}
	check(scenario, !h.exists(scenario, keeper(6)), "%s was deleted (its filters lie inside %s's)", keeper(6), keeper(7))
	check(scenario, !h.exists(scenario, keeper(4)), "%s, a lower subset keeper, was deleted", keeper(4))
	check(scenario, h.exists(scenario, keeper(3)), "%s, which keeps CI copies, was left", keeper(3))
	check(scenario, h.exists(scenario, keeper(2)), "%s, which has no filter, was left", keeper(2))
	check(scenario, h.exists(scenario, keeper(8)), "%s, a higher keeper, was left", keeper(8))
	lost := h.allStored(scenario, seqs)
	check(scenario, len(lost) == 0, "every message stored under generation 6's subjects is still stored (lost %v of %d)", lost, len(seqs))
	warns := l7.records("older retention durable left in place")
	named := map[string]string{}
	for _, rec := range warns {
		d, _ := rec["durable"].(string)
		named[d] = level(rec)
	}
	check(scenario, named[keeper(3)] == "WARN" && named[keeper(2)] == "WARN" && len(warns) == 2,
		"one WARN line each names %s and %s and no other (%v)", keeper(3), keeper(2), named)
	deleted := l7.records("older retention durable deleted")
	var deletedNames []string
	for _, rec := range deleted {
		d, _ := rec["durable"].(string)
		deletedNames = append(deletedNames, d)
	}
	check(scenario, slices.Equal(sorted(deletedNames), sorted([]string{keeper(4), keeper(6)})), "the deletes logged are %s and %s (%v)", keeper(4), keeper(6), deletedNames)
	evidence(scenario, l7, "older retention durable")
	after := h.consumers(scenario)
	var vanished []string
	for name := range before {
		if _, ok := after[name]; !ok && name != keeper(4) && name != keeper(6) {
			vanished = append(vanished, name)
		}
	}
	check(scenario, len(vanished) == 0, "the start deleted no consumer but the two lower subset keepers (also deleted: %v)", vanished)
	seq := h.publish(scenario, "notifications.envoy.github_rate.repo.1")
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	check(scenario, h.kept(scenario, seq), "a message on the added subject is kept by %s once every reader acknowledged it", keeper(7))
	// A second start of generation 7 leaves its keeper as it is.
	g7, _ := h.consumer(keeper(7))
	l7.stop()
	h.startReady(scenario, *listenerS7, "g7-superset-second", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	g7again, err := h.consumer(keeper(7))
	must(scenario, err, "read keeper g7 again")
	check(scenario, g7 != nil && g7again.Created.Equal(g7.Created), "a second generation-7 start leaves %s unchanged", keeper(7))
	h.census(scenario)
}

// Control: the same steps with the lower keeper deleted before the higher exists lose the
// messages, so the check above can fail.
func scenarioControlDeleteFirst(scenario string) {
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	must(scenario, h.js.DeleteConsumer(bus.Stream, keeper(6)), "delete the keeper first")
	time.Sleep(settle)
	lost := h.allStored(scenario, seqs)
	check(scenario, len(lost) == len(seqs), "control: with %s deleted before any higher keeper exists, every message it alone held is lost (lost %d of %d)", keeper(6), len(lost), len(seqs))
}

// (2) A lower keeper with a filter no filter of the higher keeper contains is left, and its WARN
// line names it.
func scenarioNarrowerWarns(scenario string) {
	if *listenerN7 == "" {
		unknownf(scenario, "no -g7-narrower binary")
		return
	}
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	l7 := h.startReady(scenario, *listenerN7, "g7-narrower", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	note(scenario, "stream generation %q, subjects %v", generation(h.stream(scenario)), h.stream(scenario).Config.Subjects)
	check(scenario, h.exists(scenario, keeper(7)), "%s was created", keeper(7))
	check(scenario, h.exists(scenario, keeper(6)), "%s, which keeps notifications.ghostwispr.>, was left", keeper(6))
	warns := l7.records("older retention durable left in place")
	ok := len(warns) == 1 && level(warns[0]) == "WARN" && warns[0]["durable"] == keeper(6)
	var outside any
	if len(warns) == 1 {
		outside = warns[0]["outside"]
	}
	check(scenario, ok, "one WARN names %s (outside %v; %d lines)", keeper(6), outside, len(warns))
	evidence(scenario, l7, "retention", "generation")
	lost := h.allStored(scenario, seqs)
	check(scenario, len(lost) == 0, "every message is still stored (lost %v)", lost)
	note(scenario, "g7-narrower WARN/ERROR lines: %v", l7.problems())
	h.census(scenario)
}

// An older build started after the newer one leaves the newer stream and keeper as they are; a
// lower keeper an older pod made again during a roll is deleted by the next newer start, and no
// stored message changes.
func scenarioOlderAfterNewer(scenario string) {
	if *listenerS7 == "" {
		unknownf(scenario, "no -g7-superset binary")
		return
	}
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	l7 := h.startReady(scenario, *listenerS7, "g7", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	l7.stop()
	g7, err := h.consumer(keeper(7))
	must(scenario, err, "read keeper g7")
	l6 := h.startReady(scenario, *listenerG6, "g6-after-g7", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	info := h.stream(scenario)
	check(scenario, generation(info) == "7" && info.Config.Retention == nats.InterestPolicy, "the generation-6 build leaves the generation-7 interest stream as it is (%q %s)", generation(info), info.Config.Retention)
	g7after, err := h.consumer(keeper(7))
	must(scenario, err, "read keeper g7 after the older build")
	check(scenario, g7after.Created.Equal(g7.Created) && slices.Equal(sorted(g7after.Config.FilterSubjects), sorted(g7.Config.FilterSubjects)), "the generation-6 build leaves %s unchanged", keeper(7))
	note(scenario, "the generation-6 build on the generation-7 stream created %s again: %v (the plan's acceptance says it does; part 1 says it may)", keeper(6), h.exists(scenario, keeper(6)))
	lost := h.allStored(scenario, seqs)
	check(scenario, len(lost) == 0, "no stored message changed while the older build ran (lost %v)", lost)
	l6.stop()
	if !h.exists(scenario, keeper(6)) {
		// What an older pod's create landing after the newer start's delete leaves.
		h.addPull(scenario, keeper(6), expectedKeeperFilters(slices.DeleteFunc(slices.Clone(h.stream(scenario).Config.Subjects),
			func(s string) bool { return s == "notifications.envoy.github_rate.>" })))
	}
	check(scenario, len(h.allStored(scenario, seqs)) == 0, "the lower keeper made again changes no stored message")
	h.startReady(scenario, *listenerS7, "g7-again", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	time.Sleep(settle)
	check(scenario, !h.exists(scenario, keeper(6)), "the next generation-7 start deletes %s", keeper(6))
	check(scenario, len(h.allStored(scenario, seqs)) == 0, "and every message is still stored")
}

// (3) The retention setting: unset and limits leave the retention; interest switches it, a non-CI
// message stays until the keeper and every durable that wants it acknowledge it, and a CI copy
// leaves once its readers acknowledge it.
func scenarioRetention(scenario string, env []string, want nats.RetentionPolicy) {
	h := startHub(scenario)
	l := h.startReady(scenario, *listenerG6, "g6", env...)
	time.Sleep(settle)
	info := h.stream(scenario)
	check(scenario, info.Config.Retention == want, "the stream's retention is %s (%s)", want, info.Config.Retention)
	check(scenario, h.exists(scenario, keeper(6)), "%s exists whatever the setting", keeper(6))
	switched := l.records("envoy nats stream retention switched")
	if want == nats.InterestPolicy {
		check(scenario, len(switched) == 1, "the listener logged the switch once (%d)", len(switched))
		evidence(scenario, l, "retention")
	} else {
		check(scenario, len(switched) == 0, "the listener logged no switch (%d)", len(switched))
	}
	h.addPull(scenario, "dispatch-ci", []string{"notifications.github.*.*.ci.>"})
	h.addPull(scenario, "delivery-events", contracts.GithubFiltersWithoutCI("notifications.github.*.*"))
	review := h.publish(scenario, "notifications.github.example.repo.pr.7.review")
	var others []uint64
	for _, s := range nonCI[1:] {
		others = append(others, h.publish(scenario, s))
	}
	ci := h.publish(scenario, ciCopy)
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	check(scenario, h.kept(scenario, ci), "the CI copy stays while dispatch-ci has not acknowledged it")
	h.ackAll(scenario, "dispatch-ci")
	if want == nats.InterestPolicy {
		check(scenario, h.gone(scenario, ci), "the CI copy leaves once clickhouse-notifications, dispatch-ci and the listener's durable acknowledged it")
	} else {
		check(scenario, h.kept(scenario, ci), "under %s the CI copy stays after every reader acknowledged it", want)
	}
	check(scenario, h.kept(scenario, review), "the review stays while delivery-events has not acknowledged it")
	h.ackAll(scenario, "delivery-events")
	check(scenario, h.kept(scenario, review), "the review stays once every durable but the keeper acknowledged it")
	check(scenario, len(h.allStored(scenario, others)) == 0, "every other non-CI message stays once every durable but the keeper acknowledged it")
	h.restartMember(scenario, 1)
	check(scenario, h.stream(scenario).Config.Retention == want && h.exists(scenario, keeper(6)), "after a member's restart the retention is %s and %s exists", want, keeper(6))
	check(scenario, h.kept(scenario, review) && len(h.allStored(scenario, others)) == 0, "after a member's restart every non-CI message is still stored")
	// Control: once the keeper acknowledges too, nothing wants the non-CI messages.
	h.ackAll(scenario, keeper(6))
	if want == nats.InterestPolicy {
		check(scenario, h.gone(scenario, review), "control: once %s acknowledged it too, the review leaves", keeper(6))
		var left []uint64
		for _, seq := range others {
			if !h.gone(scenario, seq) {
				left = append(left, seq)
			}
		}
		check(scenario, len(left) == 0, "control: once %s acknowledged them, every other non-CI message leaves (left %v)", keeper(6), left)
	} else {
		check(scenario, h.kept(scenario, review), "under %s the review stays after every durable acknowledged it", want)
	}
	note(scenario, "WARN/ERROR lines: %v", l.problems())
	h.census(scenario)
}

// (3) limits on a stream an earlier interest start switched leaves it interest.
func scenarioLimitsOnInterest(scenario string) {
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	for _, row := range []struct{ name, env string }{{"limits", "ENVOY_NOTIFICATIONS_RETENTION=limits"}, {"unset", ""}} {
		var env []string
		if row.env != "" {
			env = append(env, row.env)
		}
		l := h.startReady(scenario, *listenerG6, "g6-"+row.name, env...)
		time.Sleep(settle)
		check(scenario, h.stream(scenario).Config.Retention == nats.InterestPolicy, "%s leaves an interest stream interest (%s)", row.name, h.stream(scenario).Config.Retention)
		check(scenario, len(h.allStored(scenario, seqs)) == 0, "%s changes no stored message", row.name)
		l.stop()
	}
}

// (4) A value other than limits or interest refuses the start with its reason, and writes nothing
// to the hub.
func scenarioUnknownValue(scenario string) {
	h := startHub(scenario)
	for _, value := range []string{"workqueue", "Interest", "INTEREST", "limit", "interest,limits"} {
		l := h.startListener(scenario, *listenerG6, "g6-"+strings.ReplaceAll(value, ",", "-"), "ENVOY_NOTIFICATIONS_RETENTION="+value)
		select {
		case <-l.done:
		case <-time.After(time.Minute):
			fail(scenario, "%q: the listener still runs after a minute", value)
			l.stop()
			continue
		}
		out := l.output()
		code := l.cmd.ProcessState.ExitCode()
		check(scenario, code != 0 && strings.Contains(out, "ENVOY_NOTIFICATIONS_RETENTION must be limits or interest") && strings.Contains(out, value),
			"%q refuses the start (exit %d) naming the variable and the value: %s", value, code, strings.TrimSpace(tail(out, 2)))
	}
	_, err := h.js.StreamInfo(bus.Stream)
	check(scenario, errors.Is(err, nats.ErrStreamNotFound), "the refused starts created no stream (%v)", err)
	// " interest " is trimmed and taken.
	l := h.startReady(scenario, *listenerG6, "g6-spaced", "ENVOY_NOTIFICATIONS_RETENTION= interest ")
	time.Sleep(settle)
	note(scenario, "a value with spaces around interest: retention %s", h.stream(scenario).Config.Retention)
	l.stop()
}

// (6) Rollback: a build before PR B (main, generation 5) started on a stream PR B switched to
// interest leaves the stream, its generation and the keeper as they are; the keeper still keeps
// every non-CI message.
func scenarioRollbackMain(scenario string) {
	if *listenerG5 == "" {
		unknownf(scenario, "no -main binary")
		return
	}
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	subjects := sorted(h.stream(scenario).Config.Subjects)
	g6, _ := h.consumer(keeper(6))
	l.stop()
	l5 := h.startReady(scenario, *listenerG5, "main")
	time.Sleep(settle)
	info := h.stream(scenario)
	check(scenario, generation(info) == "6" && info.Config.Retention == nats.InterestPolicy && slices.Equal(sorted(info.Config.Subjects), subjects),
		"main leaves the generation-6 interest stream's generation, retention and subjects as they are (%q %s)", generation(info), info.Config.Retention)
	check(scenario, len(l5.records("belong to a newer build")) > 0, "main logs that the stream's settings belong to a newer build")
	evidence(scenario, l5, "newer build", "generation")
	g6after, err := h.consumer(keeper(6))
	check(scenario, err == nil && g6 != nil && g6after.Created.Equal(g6.Created), "main leaves %s as it is (%v)", keeper(6), err)
	check(scenario, len(h.allStored(scenario, seqs)) == 0, "every non-CI message stored before is still stored")
	_, err = h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Name: "one-copy-probe", Replicas: 1, AckPolicy: nats.AckExplicitPolicy,
		FilterSubject: "notifications.agent.>", InactiveThreshold: time.Minute})
	check(scenario, apiCode(err) == 10134, "a one-copy consumer, as main's passed-over count asks for, is refused on the three-copy interest stream (%v)", err)
	review := h.publish(scenario, "notifications.github.example.repo.pr.8.review")
	ci := h.publish(scenario, ciCopy)
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	check(scenario, h.kept(scenario, review), "a review published while main runs is kept by %s once every reader acknowledged it", keeper(6))
	check(scenario, h.gone(scenario, ci), "a CI copy published while main runs leaves once its readers acknowledged it (the stream stays interest)")
	note(scenario, "main's WARN/ERROR lines on the interest stream: %v", l5.problems())
	h.census(scenario)
}

// (6) The PR's rollback steps: limits on the listener leaves the stream interest, so the operator
// sets limits on the stream; then main runs on it and the keeper holds nothing back.
func scenarioRollbackProcedure(scenario string) {
	if *listenerG5 == "" {
		unknownf(scenario, "no -main binary")
		return
	}
	h := startHub(scenario)
	l, seqs := interestStream(scenario, h)
	l.stop()
	l = h.startReady(scenario, *listenerG6, "g6-limits", "ENVOY_NOTIFICATIONS_RETENTION=limits")
	time.Sleep(settle)
	check(scenario, h.stream(scenario).Config.Retention == nats.InterestPolicy, "step 1, limits on the listener, leaves the stream interest")
	l.stop()
	cfg := h.stream(scenario).Config
	cfg.Retention = nats.LimitsPolicy
	_, err := h.js.UpdateStream(&cfg)
	check(scenario, err == nil, "step 2, the operator's update to limits retention, is accepted (%v)", err)
	check(scenario, h.stream(scenario).Config.Retention == nats.LimitsPolicy, "the stream reads Limits")
	check(scenario, len(h.allStored(scenario, seqs)) == 0, "the switch back to limits keeps every stored message")
	_, err = h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Name: "one-copy-probe", Replicas: 1, AckPolicy: nats.AckExplicitPolicy,
		FilterSubject: "notifications.agent.>", InactiveThreshold: time.Minute})
	check(scenario, err == nil, "once the stream is limits again, a one-copy consumer is accepted (%v)", err)
	if err == nil {
		must(scenario, h.js.DeleteConsumer(bus.Stream, "one-copy-probe"), "delete the one-copy probe")
	}
	l5 := h.startReady(scenario, *listenerG5, "main")
	time.Sleep(settle)
	info := h.stream(scenario)
	check(scenario, info.Config.Retention == nats.LimitsPolicy && generation(info) == "6", "step 3, main, leaves the stream limits at generation 6 (%s %q)", info.Config.Retention, generation(info))
	check(scenario, h.exists(scenario, keeper(6)), "step 4: %s is kept", keeper(6))
	ci := h.publish(scenario, ciCopy)
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	check(scenario, h.kept(scenario, ci), "under limits a CI copy stays after its readers acknowledged it")
	note(scenario, "main's WARN/ERROR lines on the limits stream: %v", l5.problems())
}

// apiCode is err's JetStream error code, or 0.
func apiCode(err error) int {
	var api *nats.APIError
	if errors.As(err, &api) {
		return int(api.ErrorCode)
	}
	return 0
}

// nats-server refuses one consumer whose filters overlap (error 10138), the reason the keeper's
// filters replace notifications.github.> with each kind but ci.
func scenarioOverlapRefused(scenario string) {
	h := startHub(scenario)
	h.startReady(scenario, *listenerG6, "g6")
	_, err := h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "overlap-probe", AckPolicy: nats.AckExplicitPolicy,
		FilterSubjects: []string{"notifications.legion.>", "notifications.legion.wake"}})
	check(scenario, apiCode(err) == 10138, "a consumer with notifications.legion.> beside notifications.legion.wake is refused with 10138 (%v)", err)
	_, err = h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "overlap-probe", AckPolicy: nats.AckExplicitPolicy,
		FilterSubjects: append(expectedKeeperFilters(h.stream(scenario).Config.Subjects), "notifications.github.>")})
	check(scenario, apiCode(err) == 10138, "the keeper's filters with notifications.github.> added back are refused with 10138 (%v)", err)
}

// Under interest retention with the keeper, a stopped session's consumer delete and a Dispatch
// take-over (delete, then create at the floor) lose no non-CI message, and the session's consumer
// made again at its resume point delivers what was published while it was stopped. With keeper
// false, the keeper is deleted first: the same deletes lose the messages (the control).
func scenarioConsumerDeletes(scenario string, keeperKept bool) {
	h := startHub(scenario)
	h.startReady(scenario, *listenerG6, "g6", "ENVOY_NOTIFICATIONS_RETENTION=interest")
	h.awaitRetention(scenario, nats.InterestPolicy)
	sessionFilters := []string{"notifications.agent.ses_stopped", "notifications.github.example.repo.pr.7.>"}
	h.addPull(scenario, "s-stopped", sessionFilters)
	h.addPull(scenario, "delivery-events", contracts.GithubFiltersWithoutCI("notifications.github.*.*"))
	resume := h.stream(scenario).State.LastSeq + 1
	review := h.publish(scenario, "notifications.github.example.repo.pr.7.review")
	inbox := h.publish(scenario, "notifications.agent.ses_stopped")
	h.drained(scenario, bus.ListenerDurable(machine))
	h.ackAll(scenario, bus.ClickHouseDurable)
	h.ackAll(scenario, "delivery-events")
	if !keeperKept {
		must(scenario, h.js.DeleteConsumer(bus.Stream, keeper(6)), "delete the keeper for the control")
	}
	must(scenario, h.js.DeleteConsumer(bus.Stream, "s-stopped"), "delete the stopped session's consumer")
	if !keeperKept {
		check(scenario, h.gone(scenario, review) && h.gone(scenario, inbox), "control: with no keeper, the stopped session's consumer delete loses the review and the inbox message")
		return
	}
	check(scenario, h.kept(scenario, review) && h.kept(scenario, inbox), "the stopped session's consumer delete keeps the review and the inbox message (%s holds them)", keeper(6))
	floor, err := h.consumer("delivery-events")
	must(scenario, err, "read delivery-events")
	must(scenario, h.js.DeleteConsumer(bus.Stream, "delivery-events"), "the take-over's delete")
	_, err = h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "delivery-events", FilterSubjects: contracts.GithubFiltersWithoutCI("notifications.github.*.*"),
		AckPolicy: nats.AckExplicitPolicy, MaxDeliver: -1, DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: floor.AckFloor.Stream + 1})
	must(scenario, err, "the take-over's create at the floor")
	check(scenario, h.kept(scenario, review), "a Dispatch take-over (delete, then create at its floor) keeps the review")
	_, err = h.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "s-stopped", FilterSubjects: sessionFilters, AckPolicy: nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: resume})
	must(scenario, err, "make the session's consumer again at its resume point")
	sub, err := h.js.PullSubscribe("", "s-stopped", nats.Bind(bus.Stream, "s-stopped"))
	must(scenario, err, "bind the resumed session's consumer")
	defer func() { _ = sub.Unsubscribe() }()
	msgs, err := sub.Fetch(10, nats.MaxWait(5*time.Second))
	var got []string
	for _, msg := range msgs {
		got = append(got, msg.Subject)
	}
	check(scenario, err == nil && slices.Contains(got, "notifications.github.example.repo.pr.7.review") && slices.Contains(got, "notifications.agent.ses_stopped"),
		"the session's consumer made again at its resume point delivers the review and the inbox message published while it was stopped (%v %v)", got, err)
}
