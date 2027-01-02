import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
B='/legion/scratch/tmp/impl/judge-prog/'; C='packages/envoy/cmd/cipherd/'
def rd(p): return open(B+'b5src/'+p).read()
def wr(p,s): open(B+'b8/'+p,'w').write(s)
def sub(s,*pairs):
    for a,c in pairs:
        assert s.count(a)==1,(s.count(a),a); s=s.replace(a,c)
    return s
s=rd(C+'envoy_login_live_test.go')
i=s.index('func TestTheJudgeDecidesAsCipherDoes'); j=s.index('	compared := map[string]bool{}\n')
s=s[:i]+'''// attempt is one sign-in at the hub, and whether it gets in.
type attempt struct {
	who    string
	in     bool
	signIn hubSignIn
}

func (s *judgeStand) tryAll(t *testing.T, attempts []attempt) {
	t.Helper()
	for _, made := range attempts {
		s.try(t, made.who, made.in, made.signIn)
	}
}

// tokenOn is a token of p that names the path want.
func (p pathSession) tokenOn(t *testing.T, want string) string {
	t.Helper()
	token, told, problem := p.token(t, p.brokers[0])
	if told != want || problem != "" {
		t.Fatalf("the token of %s names the path %q and the problem %q, want %q and none", p.name, told, problem, want)
	}
	return token
}

// everySignIn are sign-ins of every kind that the hub lets in, and those that it refuses for what they present. Each
// session has been in once.
func (s *judgeStand) everySignIn(t *testing.T) []attempt {
	t.Helper()
	var attempts []attempt
	programs := s.everyKind(t)
	for _, kind := range slices.Sorted(maps.Keys(programs)) {
		attempts = append(attempts, attempt{kind, true, programs[kind]})
	}
	native, legacy, older, moved := s.session(t, "ses_native"), s.session(t, "ses_legacy"), s.session(t, "ses_older_program"), s.session(t, "ses_moved")
	if status, answer := s.ask(t, legacy.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
		t.Fatalf("the operator's step = %d %v, want 200", status, answer)
	}
	onNative, onLegacy, left := native.tokenOn(t, "native"), legacy.tokenOn(t, "legacy"), moved.tokenOn(t, "native")
	attempts = append(attempts,
		attempt{native.name, true, s.sessionWith(native, onNative)},
		attempt{legacy.name, true, s.sessionWith(legacy, onLegacy)},
		attempt{older.name, true, s.sessionWith(older, older.releasedToken(t, s.brokers[0]))})
	s.tryAll(t, attempts)
	s.try(t, moved.name, true, s.sessionWith(moved, left))
	s.move(t, moved.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})

	thief := native
	thief.proof = legacy.proof
	daemon := programAccount(config.NATSDaemon)
	for who, signIn := range map[string]hubSignIn{
		"a session's token with the proof of another":             s.sessionWith(thief, onNative),
		"a session with a token of the path that it left":         s.sessionWith(moved, left),
		"an account that no entry lists":                          s.program(t, natscred.ServiceUser, podAccount),
		"a program under a user of no kind":                       s.program(t, "example-user", daemon),
		"a program under another kind's":                          s.program(t, string(config.NATSConnectionCut), daemon),
		"a token for another audience":                            s.withToken(natscred.ServiceUser, s.kept(accountToken(t, s.cluster, s.key, daemon))),
		"a password that is no token":                             s.withToken(natscred.ServiceUser, "example-password"),
		"a client that presents no token":                         s.withToken("", ""),
		"a session's token from a program":                        s.withToken(natscred.ServiceUser, onLegacy),
		"a program's token without its user":                      s.withToken("", s.kept(s.platformToken(t, daemon))),
	} {
		attempts = append(attempts, attempt{who, false, signIn})
	}
	return attempts
}

func TestTheJudgeDecidesAsCipherDoes(t *testing.T) {
	t.Parallel()
	s := newJudgeStand(t)
	s.startBroker(t)
	judge := s.startJudge(t)
	s.tryAll(t, s.everySignIn(t))

'''+s[j:]
s=sub(s,
('	for _, kind := range append(slices.Sorted(maps.Keys(programs)), "session on native", "session on legacy") {\n','	for _, kind := range append(slices.Sorted(maps.Keys(s.everyKind(t))), "session on native", "session on legacy") {\n'),
# the stand
('''	const question, anyQueue = "$SYS.REQ.USER.AUTH", `"$SYS.REQ.USER.AUTH"`
	if found := strings.Count(file, anyQueue); found != 1 {
		t.Fatalf("the hub's file names the login's subject %d times, want once:\\n%s", found, file)
	}
	bothQueues := fmt.Sprintf("%q, %q", question+" "+natslevel.Queue(0), question+" "+natslevel.JudgeQueue)
	file = strings.Join(append(serverSettings, strings.Replace(file, anyQueue, bothQueues, 1)), "\\n")
''','''	file = strings.Join(append(serverSettings, withBothQueues(t, file)), "\\n")
'''),
('// newJudgeStand gives each server','''// withBothQueues is a hub's file whose login may stand in its own queue and in the judge's.
func withBothQueues(t *testing.T, file string) string {
	t.Helper()
	const question, anyQueue = "$SYS.REQ.USER.AUTH", `"$SYS.REQ.USER.AUTH"`
	if found := strings.Count(file, anyQueue); found != 1 {
		t.Fatalf("the hub's file names the login's subject %d times, want once:\\n%s", found, file)
	}
	return strings.Replace(file, anyQueue, fmt.Sprintf("%q, %q", question+" "+natslevel.Queue(0), question+" "+natslevel.JudgeQueue), 1)
}

// newJudgeStand gives each server'''),
('		"BROKER_NATS_SERVICES=" + everyProgram() + " connection-cut/-/*=" + cutBroker, config','		"BROKER_NATS_SERVICES=" + everyProgram() + " connection-cut/-/*=" + cutBroker + " connection-cut/-/*=" + judgeAccount, config'),
('''// startJudge starts envoy-login with the broker's settings and those of its own, and waits until it listens at the hub.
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
''','''const judgeListens = "the judge listens in the hub's second queue, and answers nobody"

// startJudge starts envoy-login as the judge, and waits until it listens at today's servers.
func (s *judgeStand) startJudge(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	judge := s.startProgram(t, append([]string{"ENVOY_LOGIN_MODE=judge"}, settings...)...)
	judge.AwaitRecord(t, judgeListens, nil)
	s.joined = time.Now()
	return judge
}

// databaseID is the id of the login's database, which the broker logs.
func (s *judgeStand) databaseID(t *testing.T) string {
	t.Helper()
	return testwait.Until(t, "the broker to log the id of the login's database", func() (string, bool) {
		for _, record := range recordsWith(s.brokers[0].Log(), "the NATS login's database", nil) {
			if id, _ := record["id"].(string); id != "" {
				return id, true
			}
		}
		return "", false
	})
}

// startProgram starts envoy-login with the broker's settings and those of its own. Its build looks again every second.
func (s *judgeStand) startProgram(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	if s.id == "" {
		s.id = s.databaseID(t)
	}
'''),
('''	command := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-login", Target: "../envoy-login"}))
''','''	command := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-login", Target: "../envoy-login", Flags: []string{"-ldflags", "-X github.com/sjawhar/envoy/internal/envoylogin.retryBuild=1s"},
	}))
'''),
('"ENVOY_LOGIN_MODE=judge", "ENVOY_LOGIN_CIPHER_URL=http://" + broker.Addr, "ENVOY_LOGIN_DATABASE_ID=" + id,','"ENVOY_LOGIN_CIPHER_URL=http://" + s.brokers[0].Addr, "ENVOY_LOGIN_DATABASE_ID=" + s.id,'),
('''	judge := &brokerProcess{Process: cmdtest.Start(t, "envoy-login", command)}
	s.programs = append(s.programs, judge)
	judge.AwaitRecord(t, "the judge listens in the hub's second queue, and answers nobody", nil)
	s.joined = time.Now()
	return judge
}
''','''	program := &brokerProcess{Process: cmdtest.Start(t, "envoy-login", command)}
	s.programs = append(s.programs, program)
	return program
}
'''),
('	loginURL string\n','	loginURL string\n	id       string // of the login\'s database, once a program has started\n'),
# pace
('''// pace has a hundred clients a second sign in for three seconds, and is the time in which 99 of 100 were in.
func (s *judgeStand) pace(t *testing.T, signIns []hubSignIn) time.Duration {
	t.Helper()
	const every, clients = 10 * time.Millisecond, 300
''','''// pace has clients sign in, a hundred a second, and is the time in which 99 of 100 were in.
func (s *judgeStand) pace(t *testing.T, signIns []hubSignIn, clients int) time.Duration {
	t.Helper()
	const every = 10 * time.Millisecond
'''),
('''// requireNobodyHeldUp compares''','''// inAHurry are the sign-ins of two services and eight sessions on native.
func (s *judgeStand) inAHurry(t *testing.T) []hubSignIn {
	t.Helper()
	signIns := []hubSignIn{s.program(t, natscred.ServiceUser, programAccount(config.NATSDaemon)), s.program(t, natscred.ServiceUser, pathOperator)}
	for i := range 8 {
		p := s.session(t, fmt.Sprintf("ses_in_a_hurry_%d", i))
		signIns = append(signIns, s.sessionWith(p, p.tokenOn(t, "native")))
	}
	return signIns
}

// requireNobodyHeldUp compares'''),
('''	signIns := []hubSignIn{s.program(t, natscred.ServiceUser, programAccount(config.NATSDaemon)), s.program(t, natscred.ServiceUser, pathOperator)}
	for i := range 8 {
		p := s.session(t, fmt.Sprintf("ses_in_a_hurry_%d", i))
		token, _, _ := p.token(t, s.brokers[0])
		signIns = append(signIns, s.sessionWith(p, token))
	}
	s.pace(t, signIns)
''','''	const clients = 300
	signIns := s.inAHurry(t)
	s.pace(t, signIns, clients)
'''),
('		alone := s.pace(t, signIns)\n','		alone := s.pace(t, signIns, clients)\n'),
('		beside := s.pace(t, signIns)\n','		beside := s.pace(t, signIns, clients)\n'),
('func TestADifferenceIsFound','''func TestTheJudgeSeesBothSets(t *testing.T) {
	t.Parallel()
	sets := newSetsStand(t)
	sets.native.startOn(t, withBothQueues(t, sets.native.file))
	s := newLoginBeside(t, sets.pathStand, sets.onBothSets()...)
	s.start(t, s.settings)
	s.brokers[0].AwaitRecord(t, loginAnswers, map[string]any{"hub": "native"})
	judge := s.startJudge(t)
	judge.AwaitRecord(t, judgeListens, map[string]any{"hub": "native"})
	s.joined = time.Now()

	native, legacy := s.session(t, "ses_native"), s.session(t, "ses_legacy")
	if status, answer := s.ask(t, legacy.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
		t.Fatalf("the operator's step = %d %v, want 200", status, answer)
	}
	service := s.program(t, natscred.ServiceUser, programAccount(config.NATSDispatch))
	for _, made := range []struct {
		who, at string
		signIn  hubSignIn
	}{
		{native.name, sets.native.url(), s.sessionWith(native, native.tokenOn(t, "native"))},
		{legacy.name, s.hub, s.sessionWith(legacy, legacy.tokenOn(t, "legacy"))},
		{"a service at the new servers", sets.native.url(), service},
		{"a service at today's", s.hub, service},
	} {
		conn, err := made.signIn(made.at)
		if err != nil {
			t.Fatalf("the hub refuses %s: %v", made.who, err)
		}
		conn.Close()
		s.tries++
	}
	seen := map[string]int{}
	for _, pair := range s.judged(t, judge) {
		if pair.differ() {
			t.Errorf("the two decide differently:\\n%+v\\n%+v", pair.broker, pair.judge)
		}
		seen[pair.judge.Hub+" "+pair.kind()]++
	}
	if want := map[string]int{"native session on native": 1, " session on legacy": 1, "native dispatch": 1, " dispatch": 1}; !maps.Equal(seen, want) {
		t.Errorf("the judge saw %v, want %v", seen, want)
	}
}

func TestADifferenceIsFound'''),
)
wr(C+'envoy_login_live_test.go',s)
