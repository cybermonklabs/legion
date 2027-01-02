//go:build unix

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	judgeAccount = "system:serviceaccount:example-ns:example-envoy-login"
	judgeListens = "the judge listens in the hub's second queue, and answers nobody"
)

// judgeStand is a broker and envoy-login as its judge, at a hub of three servers whose file has both queues of the
// login. At its end neither program's log holds a token or a seed of the stand.
type judgeStand struct {
	*pathStand
	servers  *testnats.Cluster
	loginURL string
	settings []string
	programs []*brokerProcess
	joined   time.Time
	tries    int

	mu      sync.Mutex
	secrets []string
}

// hubSignIn is one try to sign in at the server with this address.
type hubSignIn func(url string) (*nats.Conn, error)

// newJudgeStand gives each server of the hub serverSettings beside those of the login.
func newJudgeStand(t *testing.T, serverSettings ...string) *judgeStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	readySeed, readyKey := testnats.User(t)
	file := testnats.CalloutAuthorization(keys, testnats.StaticUser{NKey: readyKey, Publish: []string{"$JS.API.INFO"}, Subscribe: []string{"_INBOX.>"}})
	const question, anyQueue = "$SYS.REQ.USER.AUTH", `"$SYS.REQ.USER.AUTH"`
	if found := strings.Count(file, anyQueue); found != 1 {
		t.Fatalf("the hub's file names the login's subject %d times, want once:\n%s", found, file)
	}
	bothQueues := fmt.Sprintf("%q, %q", question+" "+natslevel.Queue(0), question+" "+natslevel.JudgeQueue)
	file = strings.Join(append(serverSettings, strings.Replace(file, anyQueue, bothQueues, 1)), "\n")
	servers := testnats.StartClusterConfigWithSeed(t, 3, file, readySeed)
	var urls, names []string
	for i, server := range servers.Servers {
		urls, names = append(urls, server.URL()), append(names, servers.Name(i))
	}
	s := &judgeStand{servers: servers, loginURL: storetest.DatabaseURL(t), secrets: []string{keys.ServiceSeed, keys.IssuerSeed, keys.XKeySeed}}
	t.Cleanup(func() { s.requireNoSecretLogged(t) })
	s.pathStand = newPathStandAt(t, storetest.DatabaseURL(t), deployedTimesBuild(), keys, strings.Join(urls, ","))
	s.settings = []string{
		offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + s.loginURL, "BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount,
		"BROKER_NATS_SERVICES=" + everyProgram() + " connection-cut/-/*=" + cutBroker, config.NATSWakeReadersVariable + "=" + natsgrant.SessionWatchDurable,
		config.NATSServerNamesVariable + "=" + strings.Join(names, ","),
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.kept(s.platformToken(t, cutBroker))+"\n")),
	}
	return s
}

// kept is the token, which no log may hold.
func (s *judgeStand) kept(token string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets = append(s.secrets, token)
	return token
}

func (s *judgeStand) requireNoSecretLogged(t *testing.T) {
	t.Helper()
	for i, program := range s.programs {
		log := program.Log()
		for _, secret := range s.secrets {
			if signature := secret[strings.LastIndexByte(secret, '.')+1:]; strings.Contains(log, signature) {
				t.Errorf("the log of program %d of the stand holds a secret of %d characters", i, len(secret))
			}
		}
	}
}

// startBroker starts the broker, and waits until it answers and has signed in at each server to cut connections.
func (s *judgeStand) startBroker(t *testing.T) {
	t.Helper()
	s.start(t, s.settings)
	s.programs = append(s.programs, s.brokers...)
	for i := range s.servers.Servers {
		s.brokers[0].AwaitRecord(t, cutSignedIn, map[string]any{"server": s.servers.Name(i)})
	}
}

// startJudge starts envoy-login with the broker's settings and those of its own, and waits until it listens at the hub.
func (s *judgeStand) startJudge(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	broker := s.brokers[0]
	id := testwait.Until(t, "the broker to log the id of the login's database", func() (string, bool) {
		for _, record := range recordsWith(broker.Log(), "the NATS login's database", nil) {
			if id, _ := record["id"].(string); id != "" {
				return id, true
			}
		}
		return "", false
	})
	judge := s.startProgram(t, append([]string{"ENVOY_LOGIN_CIPHER_URL=http://" + broker.Addr, "ENVOY_LOGIN_DATABASE_ID=" + id}, settings...)...)
	judge.AwaitRecord(t, judgeListens, nil)
	s.joined = time.Now()
	return judge
}

func loginCommand(t *testing.T, arguments ...string) *exec.Cmd {
	t.Helper()
	return exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-login", Target: "../envoy-login"}), arguments...)
}

func (s *judgeStand) startProgram(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	token := s.kept(accountToken(t, s.cluster, s.key, judgeAccount))
	command := loginCommand(t)
	command.Env = slices.Concat(os.Environ(), s.env, s.settings, []string{
		"ENVOY_LOGIN_MODE=judge",
		"ENVOY_LOGIN_CIPHER_TOKEN_FILE=" + writeTempFile(t, "cipher-token", []byte(token+"\n")),
		fmt.Sprintf("ENVOY_LOGIN_HUB_KEYS=user=%s,issuer=%s,xkey=%s", s.keys.ServicePublic, s.keys.IssuerPublic, s.keys.XKeyPublic),
		"ENVOY_LOGIN_METRICS_LISTEN_ADDR=127.0.0.1:0",
	}, settings)
	program := &brokerProcess{Process: cmdtest.Start(t, "envoy-login", command)}
	s.programs = append(s.programs, program)
	return program
}

func TestTheProgramJoinsWithoutCipher(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"active": false, "login": {"path": {}, "records": {}}}`)
	}))
	t.Cleanup(service.Close)
	program := s.startProgram(t, "ENVOY_LOGIN_CIPHER_URL="+service.URL, "ENVOY_LOGIN_WITHOUT_CIPHER=true")
	program.AwaitRecord(t, "envoy-login: ENVOY_LOGIN_WITHOUT_CIPHER is true, so the program checks less: it joins the hub's login also where the answer about a token names no database", nil)
	program.AwaitRecord(t, "the NATS login's database lacks tables: this program decides no sign-in until the broker or envoy-login migrate has made them", nil)

	command := loginCommand(t, "migrate")
	command.Env = append(os.Environ(), config.NATSLoginDatabaseVariable+"="+s.loginURL)
	id, err := command.Output()
	if err != nil {
		t.Fatalf("envoy-login migrate: %v", err)
	}
	program.AwaitRecord(t, judgeListens, nil)
	program.AwaitRecord(t, "envoy-login: ENVOY_LOGIN_DATABASE_ID is not set, so nothing shows whether this is the right database: set it to this id at the next deploy", map[string]any{"id": strings.TrimSpace(string(id))})
}

func (s *judgeStand) program(t *testing.T, user, account string) hubSignIn {
	t.Helper()
	return s.withToken(user, s.kept(s.platformToken(t, account)))
}

func (s *judgeStand) withToken(user, token string) hubSignIn {
	return func(url string) (*nats.Conn, error) {
		return nats.Connect(url, nats.UserInfo(user, token), nats.NoReconnect(), nats.IgnoreDiscoveredServers(), nats.Timeout(10*time.Second))
	}
}

func (s *judgeStand) sessionWith(p pathSession, token string) hubSignIn {
	s.kept(token)
	return func(url string) (*nats.Conn, error) { return p.signInAt(url, token, nats.IgnoreDiscoveredServers()) }
}

// everyKind are the sign-ins of every kind of program that the hub lets in, by the kind's name.
func (s *judgeStand) everyKind(t *testing.T) map[string]hubSignIn {
	t.Helper()
	signIns := map[string]hubSignIn{string(config.NATSConnectionCut): s.program(t, string(config.NATSConnectionCut), cutBroker)}
	for _, p := range everyProgramAs() {
		signIns[string(p.kind)] = s.program(t, p.user, programAccount(p.kind))
	}
	return signIns
}

func (s *judgeStand) try(t *testing.T, who string, in bool, signIn hubSignIn) {
	t.Helper()
	conn, err := signIn(s.servers.Servers[s.tries%len(s.servers.Servers)].URL())
	s.tries++
	switch {
	case err == nil:
		conn.Close()
		if !in {
			t.Errorf("the hub lets in %s", who)
		}
	case in:
		t.Errorf("the hub refuses %s: %v", who, err)
	case !errors.Is(err, nats.ErrAuthorization):
		t.Errorf("the sign-in of %s ends with %v, want the hub's refusal", who, err)
	}
}

func linesOf(t *testing.T, program *brokerProcess) []signinlog.Line {
	t.Helper()
	var lines []signinlog.Line
	for text := range strings.Lines(program.Log()) {
		var record struct {
			Message string         `json:"message"`
			Line    signinlog.Line `json:"sign_in"`
		}
		if json.Unmarshal([]byte(text), &record) == nil && record.Message == signinlog.Message {
			lines = append(lines, record.Line)
		}
	}
	return lines
}

// judged is what the broker and the judge say of one connection. NewLink and newList say that the broker gave the
// label at this very sign-in, so that the judge cannot know it.
type judged struct {
	broker, judge    signinlog.Line
	newLink, newList bool
}

func (j judged) kind() string {
	kind, _, _ := strings.Cut(j.broker.Name, "/")
	if kind == "session" {
		return kind + " on " + cmp.Or(j.broker.Path, "legacy")
	}
	return kind
}

// differ leaves out what each program says of itself. The length of a login is rounded up from the moment at which each
// took the request, so one second apart is the same.
func (j judged) differ() bool {
	judge := j.judge
	judge.At, judge.Program, judge.Release, judge.Level, judge.Took = j.broker.At, j.broker.Program, j.broker.Release, j.broker.Level, j.broker.Took
	if apart := judge.Lasts - j.broker.Lasts; apart == 1 || apart == -1 {
		judge.Lasts = j.broker.Lasts
	}
	if j.newLink {
		judge.Link = j.broker.Link
	}
	if j.newList {
		judge.List = j.broker.List
	}
	return judge != j.broker
}

// judged waits until both logs have a line of each sign-in since the judge joined.
func (s *judgeStand) judged(t *testing.T, judge *brokerProcess) []judged {
	t.Helper()
	known := map[string]string{}
	isNew := func(label, connection string) bool {
		if _, seen := known[label]; !seen {
			known[label] = connection
		}
		return label != "" && known[label] == connection
	}
	return testwait.Until(t, fmt.Sprintf("both logs to have the lines of %d sign-ins", s.tries), func() ([]judged, bool) {
		clear(known)
		lines := map[string]signinlog.Line{}
		for _, line := range linesOf(t, judge) {
			lines[line.Connection] = line
		}
		var pairs []judged
		for _, line := range slices.SortedStableFunc(slices.Values(linesOf(t, s.brokers[0])), func(a, b signinlog.Line) int { return cmp.Compare(a.At, b.At) }) {
			pair := judged{broker: line, newLink: isNew(line.Link, line.Connection), newList: isNew(line.List, line.Connection)}
			if line.At < s.joined.UnixMilli() {
				delete(lines, line.Connection)
				continue
			}
			beside, found := lines[line.Connection]
			if !found {
				return pairs, false
			}
			delete(lines, line.Connection)
			pair.judge = beside
			pairs = append(pairs, pair)
		}
		return pairs, len(pairs) >= s.tries && len(lines) == 0
	})
}

func TestTheJudgeDecidesAsCipherDoes(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	judge := s.startJudge(t)

	programs := s.everyKind(t)
	for _, kind := range slices.Sorted(maps.Keys(programs)) {
		s.try(t, kind, true, programs[kind])
	}
	native, legacy, older := s.session(t, "ses_native"), s.session(t, "ses_legacy"), s.session(t, "ses_older_program")
	if status, answer := s.ask(t, legacy.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
		t.Fatalf("the operator's step = %d %v, want 200", status, answer)
	}
	tokenOf := func(p pathSession, want string) string {
		token, told, problem := p.token(t, s.brokers[0])
		if told != want || problem != "" {
			t.Fatalf("the token of %s names the path %q and the problem %q, want %q and none", p.name, told, problem, want)
		}
		return token
	}
	onNative, onLegacy := tokenOf(native, "native"), tokenOf(legacy, "legacy")
	for range 2 {
		s.try(t, native.name, true, s.sessionWith(native, onNative))
		s.try(t, legacy.name, true, s.sessionWith(legacy, onLegacy))
		s.try(t, older.name, true, s.sessionWith(older, older.releasedToken(t, s.brokers[0])))
	}

	thief := native
	thief.proof = legacy.proof
	s.try(t, "a session's token with the proof of another", false, s.sessionWith(thief, onNative))
	s.move(t, native.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
	s.try(t, "a session with a token of the path that it left", false, s.sessionWith(native, onNative))
	daemon := programAccount(config.NATSDaemon)
	for who, signIn := range map[string]hubSignIn{
		"an account that no entry lists":     s.program(t, natscred.ServiceUser, podAccount),
		"a program under a user of no kind":  s.program(t, "example-user", daemon),
		"a program under another kind's":     s.program(t, string(config.NATSConnectionCut), daemon),
		"a token for another audience":       s.withToken(natscred.ServiceUser, s.kept(accountToken(t, s.cluster, s.key, daemon))),
		"a password that is no token":        s.withToken(natscred.ServiceUser, "example-password"),
		"a client that presents no token":    s.withToken("", ""),
		"a session's token from a program":   s.withToken(natscred.ServiceUser, onLegacy),
		"a program's token without its user": s.withToken("", s.kept(s.platformToken(t, daemon))),
	} {
		s.try(t, who, false, signIn)
	}

	compared := map[string]bool{}
	for _, pair := range s.judged(t, judge) {
		if pair.differ() {
			t.Errorf("the two decide differently:\n%+v\n%+v", pair.broker, pair.judge)
		} else if pair.broker.Answer == signinlog.Yes {
			compared[pair.kind()] = true
		}
	}
	for _, kind := range append(slices.Sorted(maps.Keys(programs)), "session on native", "session on legacy") {
		if !compared[kind] {
			t.Errorf("no sign-in of the kind %s was compared with a yes of both", kind)
		}
	}
}

func TestTheJudgeTakesTheRulesOfTheServersLayout(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t, fmt.Sprintf("server_tags: [%q]", natslayout.StepTag(natslayout.StepNative)))
	s.startBroker(t)
	judge := s.startJudge(t)
	legacy := s.session(t, "ses_legacy")
	if status, answer := s.ask(t, legacy.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
		t.Fatalf("the operator's step = %d %v, want 200", status, answer)
	}
	token, told, problem := legacy.token(t, s.brokers[0])
	if told != "legacy" || problem != "" {
		t.Fatalf("the token names the path %q and the problem %q, want legacy and none", told, problem)
	}
	s.try(t, "a service", true, s.program(t, string(config.NATSConnectionCut), cutBroker))
	s.try(t, "a session on legacy, at a server of the layout native", false, s.sessionWith(legacy, token))
	for _, pair := range s.judged(t, judge) {
		if pair.differ() {
			t.Errorf("the two decide differently:\n%+v\n%+v", pair.broker, pair.judge)
		}
	}
}

func TestADifferenceIsFound(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	entries := slices.DeleteFunc(strings.Fields(everyProgram()), func(entry string) bool { return strings.HasPrefix(entry, string(config.NATSDaemon)+"/") })
	judge := s.startJudge(t, "BROKER_NATS_SERVICES="+strings.Join(entries, " ")+" connection-cut/-/*="+cutBroker)
	programs := s.everyKind(t)
	const rounds = 2
	for range rounds {
		for _, kind := range slices.Sorted(maps.Keys(programs)) {
			s.try(t, kind, true, programs[kind])
		}
	}
	different := 0
	for _, pair := range s.judged(t, judge) {
		if lacks := pair.kind() == string(config.NATSDaemon); pair.differ() != lacks {
			t.Errorf("the judge, whose settings lack the daemon's entry, decides differently: %t, want %t:\n%+v\n%+v", !lacks, lacks, pair.broker, pair.judge)
		} else if lacks {
			different++
		}
	}
	if different != rounds {
		t.Errorf("%d sign-ins of the daemon are different, want %d", different, rounds)
	}
}

func rowsOfEachTable(t *testing.T, conn *pgx.Conn) map[string]string {
	t.Helper()
	found, err := conn.Query(t.Context(), `select tablename from pg_tables where schemaname = current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("the login's database has the tables %q (%v), want some", tables, err)
	}
	rows := map[string]string{}
	for _, table := range tables {
		var held string
		if err := conn.QueryRow(t.Context(), `select coalesce(string_agg(t::text, E'\n' order by t::text), '') from `+pgx.Identifier{table}.Sanitize()+` t`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		rows[table] = held
	}
	return rows
}

func TestAJudgeStoresNothing(t *testing.T) {
	t.Parallel()
	const clients = 50
	s := newJudgeStand(t)
	s.brokers = []*brokerProcess{s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms,
		config.NATSLoginDatabaseVariable+"="+s.loginURL, "BROKER_NATS_LOGIN_ACCOUNT="+judgeAccount)}
	s.programs = append(s.programs, s.brokers...)
	judge := s.startJudge(t)
	var signIns []hubSignIn
	for i := range clients / 2 {
		p := s.session(t, fmt.Sprintf("ses_judged_%d", i))
		token, _, _ := p.token(t, s.brokers[0])
		signIns = append(signIns, s.sessionWith(p, token), s.program(t, natscred.ServiceUser, programAccount(config.NATSDaemon)))
	}
	login := connectTo(t, s.loginURL)
	before := rowsOfEachTable(t, login)
	var together sync.WaitGroup
	for i, signIn := range signIns {
		together.Go(func() {
			if conn, err := signIn(s.servers.Servers[i%len(s.servers.Servers)].URL()); err == nil {
				conn.Close()
				t.Errorf("client %d got in at a hub with a judge alone", i)
			}
		})
	}
	together.Wait()
	lines := testwait.Until(t, "the judge's line of each client", func() ([]signinlog.Line, bool) {
		lines := linesOf(t, judge)
		return lines, len(lines) >= clients
	})
	if len(lines) != clients || slices.ContainsFunc(lines, func(line signinlog.Line) bool { return line.Answer != signinlog.Yes }) {
		t.Errorf("the judge logged %d lines, want %d that say yes: %+v", len(lines), clients, lines)
	}
	for table, held := range rowsOfEachTable(t, login) {
		if held != before[table] {
			t.Errorf("the rows of %s were\n%s\nand are\n%s\nafter a judge saw %d sign-ins", table, before[table], held, clients)
		}
	}
}

// pace has a hundred clients a second sign in for three seconds, and is the time in which 99 of 100 were in.
func (s *judgeStand) pace(t *testing.T, signIns []hubSignIn) time.Duration {
	t.Helper()
	const every, clients = 10 * time.Millisecond, 300
	took := make([]time.Duration, clients)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var together sync.WaitGroup
	for i := range took {
		<-ticker.C
		together.Go(func() {
			began := time.Now()
			conn, err := signIns[i%len(signIns)](s.servers.Servers[i%len(s.servers.Servers)].URL())
			took[i] = time.Since(began)
			if err != nil {
				t.Errorf("sign-in %d is refused: %v", i, err)
				return
			}
			conn.Close()
		})
	}
	together.Wait()
	slices.Sort(took)
	return took[clients*99/100-1]
}

// requireNobodyHeldUp compares sign-ins without a judge with those beside the one that start gives it. Where that judge
// can log, its log has to show that questions reached it.
func (s *judgeStand) requireNobodyHeldUp(t *testing.T, logs bool, start func() *brokerProcess) {
	t.Helper()
	signIns := []hubSignIn{s.program(t, natscred.ServiceUser, programAccount(config.NATSDaemon)), s.program(t, natscred.ServiceUser, pathOperator)}
	for i := range 8 {
		p := s.session(t, fmt.Sprintf("ses_in_a_hurry_%d", i))
		token, _, _ := p.token(t, s.brokers[0])
		signIns = append(signIns, s.sessionWith(p, token))
	}
	s.pace(t, signIns)
	inTime, rounds := false, []string{}
	for range 3 {
		alone := s.pace(t, signIns)
		judge := start()
		beside := s.pace(t, signIns)
		if logs {
			testwait.Until(t, "a line of the judge about one of the sign-ins", func() (int, bool) {
				lines := len(linesOf(t, judge))
				return lines, lines > 0
			})
		}
		if err := judge.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		judge.WaitExit(t, "its kill")
		inTime = inTime || beside <= alone*12/10+20*time.Millisecond
		rounds = append(rounds, fmt.Sprintf("%s without a judge and %s beside one", alone, beside))
	}
	t.Logf("99 of 100 sign-ins were in after %s", strings.Join(rounds, ", "))
	if !inTime {
		t.Errorf("99 of 100 sign-ins were in after %s, want in one round at most 1.2 times as long and 20ms", strings.Join(rounds, ", "))
	}
}

func TestARunningJudgeHoldsUpNobody(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	s.requireNobodyHeldUp(t, true, func() *brokerProcess { return s.startJudge(t) })
}

func TestAFrozenJudgeHoldsUpNobody(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	s.requireNobodyHeldUp(t, false, func() *brokerProcess {
		judge := s.startJudge(t)
		if err := judge.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		return judge
	})
}

func TestAJudgeWithoutItsDatabaseHoldsUpNobody(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	through, address, database := awayFrom(t, s.loginURL)
	s.requireNobodyHeldUp(t, true, func() *brokerProcess {
		through.route(database)
		judge := s.startJudge(t, config.NATSLoginDatabaseVariable+"="+address)
		through.takeAway(false)
		return judge
	})
}
