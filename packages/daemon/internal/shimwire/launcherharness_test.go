package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	harnessTestClaim  = "legion-acme-acme-945-implementer"
	harnessTestNonce  = "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc"
	harnessTestURL    = "https://broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce
	harnessTestProof  = "aGVhZA.Ym9keQ.c2lnbmF0dXJl"
	harnessTestRoot   = "3ec692e9-3f21-4908-bc46-3dc4972c6d4f"
	harnessTestChild  = "9b2f0c1e-5d6a-4f3b-8c7d-2e1f0a9b8c7d"
	harnessTestOther  = "4a1d7e20-8b3c-4d5e-9f60-718293a4b5c6"
	harnessTestRun    = "5f0c3a52-6d3e-4a53-9a51-0f3c2f1f7a10"
	harnessTestIncarn = "0d9c8b7a-6f5e-4d3c-8b2a-190807060504"
)

func harnessWorkspace() LauncherHarnessWorkspace {
	return LauncherHarnessWorkspace{Revision: 4, ExecutorID: harnessTestClaim + "/9", ExecutorIncarnation: harnessTestIncarn, HostRef: "pod:uid-1"}
}

func harnessHello() LauncherHello {
	return LauncherHello{AgentPrograms: []string{AgentProgramGoHarness}, Orders: []string{LauncherOrderCancelTurn, LauncherOrderCompact, LauncherOrderAdmission},
		Claim: harnessTestClaim, HarnessRegister: true, HarnessState: true, WorkspaceRelease: true, ExecutorRetire: true}
}

func harnessState() LauncherHarnessState {
	ws := harnessWorkspace()
	return LauncherHarnessState{ID: "st-1", Generation: 9, Revision: 4, Sessions: []LauncherHarnessSession{
		{Session: harnessTestRoot, KeepIdentity: true, Workspace: &ws},
		{Session: harnessTestChild, Parent: harnessTestRoot, Workspace: &ws},
	}}
}

func harnessRelease() LauncherWorkspaceRelease {
	return LauncherWorkspaceRelease{ID: "rel-1", LauncherLifecycleTarget: LauncherLifecycleTarget{
		Generation: 9, OpID: ReleaseOpID(harnessTestRun, 3), Session: harnessTestRoot, Workspace: harnessWorkspace()}}
}

func harnessRetire() LauncherExecutorRetire {
	return LauncherExecutorRetire{ID: "ret-1", Generation: 9, OpID: RetireOpID(harnessTestIncarn), Session: harnessTestRoot,
		ExecutorID: harnessTestClaim + "/9", ExecutorIncarnation: harnessTestIncarn, HostRef: "pod:uid-1",
		Ended: LauncherExecutorEnded{PodUID: "uid-1", ContainerIncarnation: "container-3", Source: "node"}}
}

func harnessStart() LauncherStart {
	return LauncherStart{ID: "start-9", Generation: 9, Claim: harnessTestClaim, Files: map[string]string{"system-prompt.md": "You implement."},
		Agent: &LauncherAgentOrder{Program: AgentProgramGoHarness, Issue: "ACME-945", Role: "implementer", RoleType: "implementer",
			Directory: "/legion/work/ACME-945", RoleTextFile: "/state/g9/system-prompt.md", Executor: &LauncherAgentExecutor{PodUID: "uid-1", HostRef: "pod:uid-1"}}}
}

func TestTheLinesOfAHarnessRoundTripTheirWireLine(t *testing.T) {
	t.Parallel()
	registered := &claim.RegisterResponse{ClaimToken: harnessTestClaim, Tree: "ACME-900", Issue: "ACME-945", Role: claim.RoleImplementer,
		Generation: 9, Secret: "capability", PromptAgents: []string{"implementer"}}
	workspace := `{"revision":4,"executorId":"` + harnessTestClaim + `/9","executorIncarnation":"` + harnessTestIncarn + `","hostRef":"pod:uid-1"}`
	for _, tc := range []struct {
		name, line string
		frame      Frame
	}{
		{"the challenge", `{"type":"launcher_harness_challenge","proofURL":"` + harnessTestURL + `"}`, LauncherHarnessChallenge{ProofURL: harnessTestURL}},
		{"the proof", `{"type":"launcher_harness_proof","proof":"` + harnessTestProof + `"}`, LauncherHarnessProof{Proof: harnessTestProof}},
		{"a registration", `{"type":"launcher_register","id":"reg-1","generation":9,"session":"` + harnessTestRoot + `","pluginContract":300}`,
			LauncherRegister{ID: "reg-1", Generation: 9, Session: harnessTestRoot, PluginContract: 300}},
		{"its answer", `{"type":"launcher_register_answer","claimToken":"` + harnessTestClaim + `","tree":"ACME-900","issue":"ACME-945","role":"implementer",` +
			`"generation":9,"secret":"capability","promptAgents":["implementer"],"id":"reg-1"}`,
			LauncherRegisterAnswer{RegisterResponse: registered, ID: "reg-1"}},
		{"a refused registration", `{"type":"launcher_register_answer","id":"reg-1","error":"another session holds generation 9"}`,
			LauncherRegisterAnswer{ID: "reg-1", Error: "another session holds generation 9"}},
		{"a controller's answer", `{"type":"launcher_register_answer","claimToken":"legion-acme-controller","tree":"","issue":"","role":"controller",` +
			`"generation":3,"secret":"capability","promptAgents":null,"id":"reg-1"}`,
			LauncherRegisterAnswer{RegisterResponse: &claim.RegisterResponse{ClaimToken: "legion-acme-controller", Role: claim.RoleController,
				Generation: 3, Secret: "capability"}, ID: "reg-1"}},
		{"a state", `{"type":"launcher_harness_state","id":"st-1","generation":9,"revision":4,"sessions":[` +
			`{"session":"` + harnessTestRoot + `","keepIdentity":true,"workspace":` + workspace + `},` +
			`{"session":"` + harnessTestChild + `","parent":"` + harnessTestRoot + `","keepIdentity":false,"workspace":` + workspace + `}]}`, harnessState()},
		{"a saved state", `{"type":"launcher_harness_state_answer","id":"st-1","revision":4}`, LauncherHarnessStateAnswer{ID: "st-1", Revision: 4}},
		{"a refused state", `{"type":"launcher_harness_state_answer","id":"st-1","error":"revision 3 is below 4"}`, LauncherHarnessStateAnswer{ID: "st-1", Error: "revision 3 is below 4"}},
		{"a release", `{"type":"launcher_workspace_release","id":"rel-1","generation":9,"opId":"launch-stop:` + harnessTestRun + `:3","session":"` + harnessTestRoot +
			`","workspace":` + workspace + `}`, harnessRelease()},
		{"a released workspace", `{"type":"launcher_workspace_release_answer","id":"rel-1","opId":"launch-stop:` + harnessTestRun + `:3","state":"released","workspaceRevision":4}`,
			LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: ReleaseOpID(harnessTestRun, 3), State: LifecycleReleased, WorkspaceRevision: 4}},
		{"a retirement", `{"type":"launcher_executor_retire","id":"ret-1","generation":9,"opId":"executor-end:` + harnessTestIncarn + `","session":"` + harnessTestRoot +
			`","executorId":"` + harnessTestClaim + `/9","executorIncarnation":"` + harnessTestIncarn + `","hostRef":"pod:uid-1",` +
			`"ended":{"podUid":"uid-1","containerIncarnation":"container-3","source":"node"}}`, harnessRetire()},
		{"a refused retirement", `{"type":"launcher_executor_retire_answer","id":"ret-1","opId":"executor-end:` + harnessTestIncarn + `","state":"refused","reason":"another executor holds the host"}`,
			LauncherExecutorRetireAnswer{ID: "ret-1", OpID: RetireOpID(harnessTestIncarn), State: LifecycleRefused, Reason: "another executor holds the host"}},
		{"an acknowledgement that accepts the harness's lines", `{"type":"launcher_hello_ack","agentRuns":true,"harnessRegister":true,"harnessState":true,"workspaceRelease":true,"executorRetire":true}`,
			LauncherHelloAck{AgentRuns: true, HarnessRegister: true, HarnessState: true, WorkspaceRelease: true, ExecutorRetire: true}},
		{"a start to a harness", `{"type":"launcher_start","id":"start-9","generation":9,"claim":"` + harnessTestClaim + `","argv":null,"env":null,"files":{"system-prompt.md":"You implement."},` +
			`"agent":{"program":"go-harness","issue":"ACME-945","role":"implementer","roleType":"implementer","directory":"/legion/work/ACME-945",` +
			`"roleTextFile":"/state/g9/system-prompt.md","executor":{"podUid":"uid-1","hostRef":"pod:uid-1"}}}`, harnessStart()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := Decode([]byte(tc.line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.frame)
			}
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal = %s, want %s", encoded, tc.line)
			}
			if start, ok := tc.frame.(LauncherStart); ok {
				err = start.ValidateEnrolledHarness()
			} else if valid, ok := tc.frame.(interface{ Validate() error }); ok {
				err = valid.Validate()
			}
			if err != nil {
				t.Fatalf("Validate = %v", err)
			}
		})
	}
}

func TestAHarnessHelloRoundTripsAndPassesOnlyTheEnrolledCheck(t *testing.T) {
	t.Parallel()
	line := `{"type":"launcher_hello","agentPrograms":["go-harness"],"orders":["cancel-turn","compact","admission"],"claim":"` + harnessTestClaim +
		`","harnessRegister":true,"harnessState":true,"workspaceRelease":true,"executorRetire":true}`
	decoded, err := Decode([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, harnessHello()) {
		t.Fatalf("Decode = %#v, want %#v", decoded, harnessHello())
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != line {
		t.Fatalf("the harness's hello encodes as %s, want %s (no pod field, not even empty)", encoded, line)
	}
	again, err := Decode(encoded)
	if err != nil || !reflect.DeepEqual(again, decoded) {
		t.Fatalf("the hello did not survive its own line %s: %#v, %v", encoded, again, err)
	}
	if err := harnessHello().ValidateEnrolled(); err != nil {
		t.Fatalf("ValidateEnrolled = %v", err)
	}
	if err := harnessHello().Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "ValidateEnrolled") {
		t.Fatalf("the check of a pod's hello took a harness's hello: %v", err)
	}
}

func TestAPodsHelloThatOffersAHarnessLineIsMalformed(t *testing.T) {
	t.Parallel()
	pod := func(change func(*LauncherHello)) error {
		hello := LauncherHello{Token: "t", Sandbox: "s", Role: "r", PodUID: "u", LauncherID: "l", AgentPrograms: []string{AgentProgramClaudeCode}}
		change(&hello)
		return hello.Validate()
	}
	if err := pod(func(*LauncherHello) {}); err != nil {
		t.Fatalf("a pod's hello: %v", err)
	}
	for name, change := range map[string]func(*LauncherHello){
		"a claim":             func(h *LauncherHello) { h.Claim = harnessTestClaim },
		"harnessRegister":     func(h *LauncherHello) { h.HarnessRegister = true },
		"harnessState":        func(h *LauncherHello) { h.HarnessState = true },
		"workspaceRelease":    func(h *LauncherHello) { h.WorkspaceRelease = true },
		"executorRetire":      func(h *LauncherHello) { h.ExecutorRetire = true },
		"the harness program": func(h *LauncherHello) { h.AgentPrograms = append(h.AgentPrograms, AgentProgramGoHarness) },
	} {
		if err := pod(change); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "ValidateEnrolled") {
			t.Errorf("a pod's hello with %s: Validate = %v, want ErrMalformedFrame that names ValidateEnrolled", name, err)
		}
	}
}

func TestAHarnessHelloRefusesWhatOnlyAPodNames(t *testing.T) {
	t.Parallel()
	hello := func(change func(*LauncherHello)) error {
		h := harnessHello()
		change(&h)
		return h.ValidateEnrolled()
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"no claim", "claim", hello(func(h *LauncherHello) { h.Claim = "" })},
		{"a claim that is no claim token", "claim", hello(func(h *LauncherHello) { h.Claim = "Legion/945" })},
		{"a claim that is too long", "claim", hello(func(h *LauncherHello) { h.Claim = "l" + strings.Repeat("a", 128) })},
		{"a token", "token", hello(func(h *LauncherHello) { h.Token = "t" })},
		{"a sandbox", "sandbox", hello(func(h *LauncherHello) { h.Sandbox = "s" })},
		{"a role", "role", hello(func(h *LauncherHello) { h.Role = "implementer" })},
		{"a pod UID", "podUid", hello(func(h *LauncherHello) { h.PodUID = "u" })},
		{"a launcher", "launcherId", hello(func(h *LauncherHello) { h.LauncherID = "l" })},
		{"a pool", "pool", hello(func(h *LauncherHello) { h.Pool = true })},
		{"an actor", "actor", hello(func(h *LauncherHello) { h.Actor = true })},
		{"a leak check tag", "leak check", hello(func(h *LauncherHello) { h.LeakCheckTag = "tag" })},
		{"an installed leak check", "leak check", hello(func(h *LauncherHello) { h.LeakCheckInstalled = true })},
		{"no program", "agentPrograms", hello(func(h *LauncherHello) { h.AgentPrograms = nil })},
		{"another program beside it", "agentPrograms", hello(func(h *LauncherHello) { h.AgentPrograms = append(h.AgentPrograms, AgentProgramClaudeCode) })},
		{"another program", "agentPrograms", hello(func(h *LauncherHello) { h.AgentPrograms = []string{AgentProgramOhMyPi} })},
		{"no registration offer", "all of", hello(func(h *LauncherHello) { h.HarnessRegister = false })},
		{"no state offer", "all of", hello(func(h *LauncherHello) { h.HarnessState = false })},
		{"no release offer", "all of", hello(func(h *LauncherHello) { h.WorkspaceRelease = false })},
		{"no retirement offer", "all of", hello(func(h *LauncherHello) { h.ExecutorRetire = false })},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: ValidateEnrolled = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

func TestTheChallengeNamesOnlyAnEnrolmentProofOfItsClaim(t *testing.T) {
	t.Parallel()
	challenge := func(url string) LauncherHarnessChallenge { return LauncherHarnessChallenge{ProofURL: url} }
	for name, url := range map[string]string{
		"an https broker":               harnessTestURL,
		"an http broker of a local rig": "http://127.0.0.1:8080/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce,
		"a broker under a path":         "https://broker.example/cipher/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce,
	} {
		if err := challenge(url).ValidateFor(harnessTestClaim); err != nil {
			t.Errorf("%s: ValidateFor = %v", name, err)
		}
	}
	base := "https://broker.example/v1/harness-enrollments/"
	for _, tc := range []struct {
		name, url, says string
	}{
		{"no URL", "", "empty"},
		{"a URL that is too long", base + harnessTestClaim + "/" + harnessTestNonce + strings.Repeat("a", maxProofURLBytes), "longer"},
		{"a URL that does not parse", "https://broker.example/%zz", "parse"},
		{"another scheme", "ftp://broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce, "scheme"},
		{"no host", "https:///v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce, "host"},
		{"a user", "https://me@broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce, "user"},
		{"a query", harnessTestURL + "?x=1", "query"},
		{"an empty query", harnessTestURL + "?", "query"},
		{"a fragment", harnessTestURL + "#x", "fragment"},
		{"an escaped path", "https://broker.example/v1/harness-enrollments/" + harnessTestClaim + "%2F/" + harnessTestNonce, "escaped"},
		{"a form that is not canonical", "HTTPS://broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce, "canonical"},
		{"another route of the broker", "https://broker.example/v1/secrets/" + harnessTestClaim + "/" + harnessTestNonce, "route"},
		{"no nonce", base + harnessTestClaim, "nonce"},
		{"an empty nonce", base + harnessTestClaim + "/", "nonce"},
		{"a nonce of 31 bytes", base + harnessTestClaim + "/BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBw", "nonce"},
		{"a padded nonce", base + harnessTestClaim + "/" + harnessTestNonce + "=", "nonce"},
		{"a nonce that is no canonical base64url", base + harnessTestClaim + "/" + harnessTestNonce[:42] + "d", "32 bytes"},
		{"a path after the nonce", base + harnessTestClaim + "/" + harnessTestNonce + "/more", "nonce"},
		{"a claim that is no claim token", base + "Legion_945/" + harnessTestNonce, "claim"},
		{"another claim", base + "legion-acme-acme-946-implementer/" + harnessTestNonce, "serves"},
	} {
		err := challenge(tc.url).ValidateFor(harnessTestClaim)
		if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: ValidateFor = %v, want ErrMalformedFrame that names %s", tc.name, err, tc.says)
		}
	}
	if err := challenge(base + "legion-acme-acme-946-implementer/" + harnessTestNonce).Validate(); err != nil {
		t.Errorf("a challenge of another claim is still a well-formed challenge: %v", err)
	}
}

func TestTheLargestProofFitsTheLineBeforeTheAcknowledgement(t *testing.T) {
	t.Parallel()
	largest := LauncherHarnessProof{Proof: strings.Repeat("a", MaxHarnessProofBytes-4) + ".b.c"}
	if err := largest.Validate(); err != nil {
		t.Fatalf("the largest proof: %v", err)
	}
	line, err := json.Marshal(largest)
	if err != nil {
		t.Fatal(err)
	}
	if len(line)+1 > MaxHelloBytes {
		t.Fatalf("the largest proof's line has %d bytes, and a line before the acknowledgement has at most %d", len(line)+1, MaxHelloBytes)
	}
	for name, proof := range map[string]string{
		"no proof":                 "",
		"a proof that is too long": strings.Repeat("a", MaxHarnessProofBytes-3) + ".b.c",
		"two parts":                "a.b",
		"four parts":               "a.b.c.d",
		"an empty part":            "a..c",
		"padding":                  "a.b.c=",
		"a line break":             "a.b\n.c",
	} {
		if err := (LauncherHarnessProof{Proof: proof}).Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "compact JWS") {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names a compact JWS", name, err)
		}
	}
}

func TestARegistrationAndItsAnswerRefuseTheirMalformedForms(t *testing.T) {
	t.Parallel()
	register := LauncherRegister{ID: "reg-1", Generation: 9, Session: harnessTestRoot, PluginContract: 300}
	registered := func(change func(*claim.RegisterResponse)) LauncherRegisterAnswer {
		response := &claim.RegisterResponse{ClaimToken: harnessTestClaim, Tree: "ACME-900", Issue: "ACME-945", Role: claim.RoleImplementer,
			Generation: 9, Secret: "capability", PromptAgents: []string{}}
		change(response)
		return LauncherRegisterAnswer{RegisterResponse: response, ID: "reg-1"}
	}
	if err := (LauncherRegister{ID: "reg-1", Generation: 9, Session: harnessTestRoot}).Validate(); err != nil {
		t.Errorf("a registration of plugin contract 0: %v", err)
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"a registration without an id", "id", func() error { f := register; f.ID = ""; return f.Validate() }()},
		{"a registration without a generation", "generation", func() error { f := register; f.Generation = 0; return f.Validate() }()},
		{"a registration without a session", "session", func() error { f := register; f.Session = ""; return f.Validate() }()},
		{"a registration whose session is no UUID", "canonical UUID", func() error { f := register; f.Session = "ses_1"; return f.Validate() }()},
		{"a registration whose session is in capitals", "canonical UUID", func() error { f := register; f.Session = strings.ToUpper(harnessTestRoot); return f.Validate() }()},
		{"a registration of the nil UUID", "canonical UUID", func() error { f := register; f.Session = "00000000-0000-0000-0000-000000000000"; return f.Validate() }()},
		{"a registration of a negative plugin contract", "pluginContract", func() error { f := register; f.PluginContract = -1; return f.Validate() }()},
		{"an answer without an id", "id", func() error { f := registered(func(*claim.RegisterResponse) {}); f.ID = ""; return f.Validate() }()},
		{"an answer that says nothing", "exactly one", (LauncherRegisterAnswer{ID: "reg-1"}).Validate()},
		{"an answer with a registration and an error", "exactly one", func() error {
			f := registered(func(*claim.RegisterResponse) {})
			f.Error = "refused"
			return f.Validate()
		}()},
		{"a registration without its claim", "claimToken", registered(func(r *claim.RegisterResponse) { r.ClaimToken = "" }).Validate()},
		{"a registration without its generation", "claimToken", registered(func(r *claim.RegisterResponse) { r.Generation = 0 }).Validate()},
		{"a registration without its secret", "claimToken", registered(func(r *claim.RegisterResponse) { r.Secret = "" }).Validate()},
		{"a registration without its tree", "tree", registered(func(r *claim.RegisterResponse) { r.Tree = "" }).Validate()},
		{"a registration without its issue", "issue", registered(func(r *claim.RegisterResponse) { r.Issue = "" }).Validate()},
		{"a registration without its role", "role", registered(func(r *claim.RegisterResponse) { r.Role = "" }).Validate()},
		{"a registration without its promptAgents", "promptAgents", registered(func(r *claim.RegisterResponse) { r.PromptAgents = nil }).Validate()},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
	route := `{"type":"launcher_register_answer","id":"reg-1","claimToken":"legion-acme-controller","role":"controller","generation":3,"secret":"capability"}`
	decoded, err := Decode([]byte(route))
	if err != nil {
		t.Fatalf("Decode(%s): %v", route, err)
	}
	if answer, ok := decoded.(LauncherRegisterAnswer); !ok || answer.Validate() != nil {
		t.Errorf("the route's answer for a controller decodes as %#v, want a valid registration", decoded)
	}
}

func TestAHarnessStateRefusesWhatTheDaemonCanKnowIsWrong(t *testing.T) {
	t.Parallel()
	state := func(change func(*LauncherHarnessState)) error {
		f := harnessState()
		change(&f)
		return f.Validate()
	}
	workspace := func(change func(*LauncherHarnessWorkspace)) error {
		return state(func(f *LauncherHarnessState) {
			ws := harnessWorkspace()
			change(&ws)
			f.Sessions[1].Workspace = &ws
		})
	}
	for name, err := range map[string]error{
		"an empty state":                      (LauncherHarnessState{ID: "st-1", Generation: 9, Revision: 1}).Validate(),
		"a session without a workspace":       state(func(f *LauncherHarnessState) { f.Sessions[1].Workspace, f.Sessions[1].KeepIdentity = nil, true }),
		"a parent that the state omits":       state(func(f *LauncherHarnessState) { f.Sessions[1].Parent = harnessTestOther }),
		"a child with a workspace of its own": workspace(func(w *LauncherHarnessWorkspace) { w.Revision = 7 }),
		"a second executor on another host": workspace(func(w *LauncherHarnessWorkspace) {
			w.ExecutorID, w.ExecutorIncarnation, w.HostRef = "other/1", harnessTestOther, "host:box-2"
		}),
		"a chain of three": state(func(f *LauncherHarnessState) {
			f.Sessions = append(f.Sessions, LauncherHarnessSession{Session: harnessTestOther, Parent: harnessTestChild, KeepIdentity: true})
		}),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"no id", "id", state(func(f *LauncherHarnessState) { f.ID = "" })},
		{"no generation", "generation", state(func(f *LauncherHarnessState) { f.Generation = 0 })},
		{"no revision", "revision", state(func(f *LauncherHarnessState) { f.Revision = 0 })},
		{"a session that is no UUID", "canonical UUID", state(func(f *LauncherHarnessState) { f.Sessions[0].Session = "root" })},
		{"a session twice", "twice", state(func(f *LauncherHarnessState) { f.Sessions[1] = f.Sessions[0] })},
		{"a parent that is no UUID", "parent", state(func(f *LauncherHarnessState) { f.Sessions[1].Parent = "root" })},
		{"its own parent", "circle", state(func(f *LauncherHarnessState) { f.Sessions[1].Parent = harnessTestChild })},
		{"two sessions that are each other's parent", "circle", state(func(f *LauncherHarnessState) { f.Sessions[0].Parent = harnessTestChild })},
		{"a circle of three", "circle", state(func(f *LauncherHarnessState) {
			f.Sessions[0].Parent = harnessTestOther
			f.Sessions = append(f.Sessions, LauncherHarnessSession{Session: harnessTestOther, Parent: harnessTestChild, KeepIdentity: true})
		})},
		{"an idle session", "neither keeps its identity nor holds a workspace", state(func(f *LauncherHarnessState) { f.Sessions[1].Workspace = nil })},
		{"a workspace without its revision", "revision", workspace(func(w *LauncherHarnessWorkspace) { w.Revision = 0 })},
		{"a workspace without an executor", "executorId", workspace(func(w *LauncherHarnessWorkspace) { w.ExecutorID = "" })},
		{"a workspace whose executor has a space", "executorId", workspace(func(w *LauncherHarnessWorkspace) { w.ExecutorID = "a b" })},
		{"a workspace whose incarnation is no UUID", "executorIncarnation", workspace(func(w *LauncherHarnessWorkspace) { w.ExecutorIncarnation = "inc-1" })},
		{"a workspace without a host", "hostRef", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "" })},
		{"a workspace on an unknown kind of host", "hostRef", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "vm:1" })},
		{"a workspace on a pod without its UID", "hostRef", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "pod:" })},
		{"a workspace on a pod whose UID has a colon", "hostRef", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "pod:a:b" })},
		{"a workspace on a host without its name", "hostRef", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "host:" })},
		{"one incarnation of two executors", "executorIncarnation", workspace(func(w *LauncherHarnessWorkspace) { w.ExecutorID = "other/1" })},
		{"one incarnation on two hosts", "executorIncarnation", workspace(func(w *LauncherHarnessWorkspace) { w.HostRef = "pod:uid-2" })},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
	for name, err := range map[string]error{
		"an answer without an id":                (LauncherHarnessStateAnswer{Revision: 4}).Validate(),
		"an answer that says nothing":            (LauncherHarnessStateAnswer{ID: "st-1"}).Validate(),
		"an answer with a revision and an error": (LauncherHarnessStateAnswer{ID: "st-1", Revision: 4, Error: "refused"}).Validate(),
	} {
		if !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", name, err)
		}
	}
}

func TestAHarnessSessionWithoutKeepIdentityIsMalformed(t *testing.T) {
	t.Parallel()
	line := `{"type":"launcher_harness_state","id":"st-1","generation":9,"revision":4,"sessions":[{"session":"` + harnessTestRoot + `"}]}`
	if _, err := Decode([]byte(line)); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "keepIdentity") {
		t.Fatalf("Decode = %v, want ErrMalformedFrame that names keepIdentity", err)
	}
}

func TestAHarnessStateCarriesItsSessionsArrayEvenWhenEmpty(t *testing.T) {
	t.Parallel()
	const head = `{"type":"launcher_harness_state","id":"st-1","generation":9,"revision":4`
	for name, line := range map[string]string{
		"no sessions":   head + `}`,
		"null sessions": head + `,"sessions":null}`,
	} {
		if _, err := Decode([]byte(line)); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "sessions array") {
			t.Errorf("%s: Decode = %v, want ErrMalformedFrame that names the sessions array", name, err)
		}
	}
	for _, tc := range []struct{ name, line string }{
		{"sessions that are no array", head + `,"sessions":{}}`},
		{"a keepIdentity that is no bool", head + `,"sessions":[{"session":"` + harnessTestRoot + `","keepIdentity":"false"}]}`},
		{"a revision that is no number", `{"type":"launcher_harness_state","id":"st-1","generation":9,"revision":"4","sessions":[]}`},
	} {
		if _, err := Decode([]byte(tc.line)); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Decode = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
	nullHost := head + `,"sessions":[{"session":"` + harnessTestRoot + `","keepIdentity":true,"workspace":` +
		`{"revision":4,"executorId":"` + harnessTestClaim + `/9","executorIncarnation":"` + harnessTestIncarn + `","hostRef":null}}]}`
	for key, line := range map[string]string{
		"id":         `{"type":"launcher_harness_state","id":null,"generation":9,"revision":4,"sessions":[]}`,
		"generation": `{"type":"launcher_harness_state","id":"st-1","generation":null,"revision":4,"sessions":[]}`,
		"revision":   `{"type":"launcher_harness_state","id":"st-1","generation":9,"revision":null,"sessions":[]}`,
		"session":    head + `,"sessions":[{"session":null,"keepIdentity":true}]}`,
		"hostRef":    nullHost,
	} {
		if _, err := Decode([]byte(line)); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "null for "+key) {
			t.Errorf("a null %s: Decode = %v, want ErrMalformedFrame that names null for %s", key, err, key)
		}
	}
	empty := head + `,"sessions":[]}`
	decoded, err := Decode([]byte(empty))
	if err != nil {
		t.Fatalf("an empty state: %v", err)
	}
	if state, ok := decoded.(LauncherHarnessState); !ok || state.Sessions == nil || len(state.Sessions) != 0 {
		t.Fatalf("an empty state decodes as %#v, want no session in a non-nil array", decoded)
	}
	encoded, err := json.Marshal(LauncherHarnessState{ID: "st-1", Generation: 9, Revision: 4})
	if err != nil || string(encoded) != empty {
		t.Fatalf("a state of no session encodes as %s (%v), want %s", encoded, err, empty)
	}
}

func TestAReleaseAndARetirementCarryTheirOwnOpID(t *testing.T) {
	t.Parallel()
	release := func(change func(*LauncherWorkspaceRelease)) error {
		f := harnessRelease()
		change(&f)
		return f.Validate()
	}
	retire := func(change func(*LauncherExecutorRetire)) error {
		f := harnessRetire()
		change(&f)
		return f.Validate()
	}
	for name, err := range map[string]error{
		"the release of a launch whose run is no UUID": release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:run-1:3" }),
		"the retirement of a pane's executor": retire(func(f *LauncherExecutorRetire) {
			f.HostRef, f.Ended = "host:box-1", LauncherExecutorEnded{Source: "cgroup-owner", Statement: "the executor's cgroup is empty"}
		}),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"a release without an id", "id", release(func(f *LauncherWorkspaceRelease) { f.ID = "" })},
		{"a release without a generation", "generation", release(func(f *LauncherWorkspaceRelease) { f.Generation = 0 })},
		{"a release under the opId of a retirement", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = RetireOpID(harnessTestIncarn) })},
		{"a release without its launch", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:" + harnessTestRun })},
		{"a release of launch 0", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = ReleaseOpID(harnessTestRun, 0) })},
		{"a release of a launch with a leading zero", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:" + harnessTestRun + ":03" })},
		{"a release of a launch that is no number", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:" + harnessTestRun + ":x" })},
		{"a release with a third part", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:" + harnessTestRun + ":3:4" })},
		{"a release without a run", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop::3" })},
		{"a release whose run has a space", "opId", release(func(f *LauncherWorkspaceRelease) { f.OpID = "launch-stop:run 1:3" })},
		{"a release whose session is no UUID", "session", release(func(f *LauncherWorkspaceRelease) { f.Session = "ses_1" })},
		{"a release of a workspace without its revision", "revision", release(func(f *LauncherWorkspaceRelease) { f.Workspace.Revision = 0 })},
		{"a release of a workspace on no host", "hostRef", release(func(f *LauncherWorkspaceRelease) { f.Workspace.HostRef = "" })},
		{"a retirement without an id", "id", retire(func(f *LauncherExecutorRetire) { f.ID = "" })},
		{"a retirement without a generation", "generation", retire(func(f *LauncherExecutorRetire) { f.Generation = 0 })},
		{"a retirement whose session is no UUID", "session", retire(func(f *LauncherExecutorRetire) { f.Session = "ses_1" })},
		{"a retirement without an executor", "executorId", retire(func(f *LauncherExecutorRetire) { f.ExecutorID = "" })},
		{"a retirement whose incarnation is no UUID", "executorIncarnation", retire(func(f *LauncherExecutorRetire) { f.ExecutorIncarnation = "inc-1" })},
		{"a retirement under the opId of a release", "opId", retire(func(f *LauncherExecutorRetire) { f.OpID = ReleaseOpID(harnessTestRun, 3) })},
		{"a retirement under another executor's opId", "opId", retire(func(f *LauncherExecutorRetire) { f.OpID = RetireOpID(harnessTestOther) })},
		{"a retirement on no host", "hostRef", retire(func(f *LauncherExecutorRetire) { f.HostRef = "" })},
		{"a retirement without a source", "ended", retire(func(f *LauncherExecutorRetire) { f.Ended.Source = "" })},
		{"a retirement of another pod", "ended", retire(func(f *LauncherExecutorRetire) { f.Ended.PodUID = "uid-2" })},
		{"a retirement of a pod without its container", "ended", retire(func(f *LauncherExecutorRetire) { f.Ended.ContainerIncarnation = "" })},
		{"a retirement of a pod with a pane's statement", "ended", retire(func(f *LauncherExecutorRetire) { f.Ended.Statement = "gone" })},
		{"a retirement of a pane without its statement", "ended", retire(func(f *LauncherExecutorRetire) {
			f.HostRef, f.Ended = "host:box-1", LauncherExecutorEnded{Source: "cgroup-owner"}
		})},
		{"a retirement of a pane with a pod's facts", "ended", retire(func(f *LauncherExecutorRetire) {
			f.HostRef, f.Ended.Statement = "host:box-1", "the executor's cgroup is empty"
		})},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

func TestTheAnswersToAReleaseAndARetirementRefuseTheirMalformedForms(t *testing.T) {
	t.Parallel()
	op := ReleaseOpID(harnessTestRun, 3)
	end := RetireOpID(harnessTestIncarn)
	for name, err := range map[string]error{
		"a pending release":    (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecyclePending}).Validate(),
		"a stale release":      (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleStale, Reason: "revision 5"}).Validate(),
		"a refused release":    (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleRefused, Reason: "another host"}).Validate(),
		"a retired executor":   (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: end, State: LifecycleRetired}).Validate(),
		"a pending retirement": (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: end, State: LifecyclePending}).Validate(),
		"a stale retirement":   (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: end, State: LifecycleStale}).Validate(),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"a released workspace without its revision", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleReleased}).Validate()},
		{"a released workspace with its revision", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleReleased, WorkspaceRevision: 4}).Validate()},
		{"a pending release with a revision", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecyclePending, WorkspaceRevision: 4}).Validate()},
		{"a refused release without a reason", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleRefused}).Validate()},
		{"a refused retirement without a reason", (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: end, State: LifecycleRefused}).Validate()},
	} {
		if tc.err != nil {
			t.Errorf("%s: %v", tc.name, tc.err)
		}
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"a release's answer without an id", "id", (LauncherWorkspaceReleaseAnswer{OpID: op, State: LifecyclePending}).Validate()},
		{"a release's answer without an opId", "opId", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", State: LifecyclePending}).Validate()},
		{"a release's answer with a retirement's opId", "launch-stop", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: end, State: LifecyclePending}).Validate()},
		{"a release's answer of an unknown state", "state", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: "done"}).Validate()},
		{"a release's answer that it retired", "state", (LauncherWorkspaceReleaseAnswer{ID: "rel-1", OpID: op, State: LifecycleRetired}).Validate()},
		{"a retirement's answer without an id", "id", (LauncherExecutorRetireAnswer{OpID: end, State: LifecycleRetired}).Validate()},
		{"a retirement's answer without an opId", "opId", (LauncherExecutorRetireAnswer{ID: "ret-1", State: LifecycleRetired}).Validate()},
		{"a retirement's answer with a release's opId", "executor-end", (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: op, State: LifecyclePending}).Validate()},
		{"a retirement's answer that it released", "state", (LauncherExecutorRetireAnswer{ID: "ret-1", OpID: end, State: LifecycleReleased}).Validate()},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

func TestAStartToAHarnessCarriesNoSecret(t *testing.T) {
	t.Parallel()
	start := func(change func(*LauncherStart)) error {
		f := harnessStart()
		change(&f)
		return f.ValidateEnrolledHarness()
	}
	if err := start(func(f *LauncherStart) { f.Agent.Executor = nil }); err != nil {
		t.Errorf("a start without its executor: %v", err)
	}
	for _, tc := range []struct {
		name, says string
		err        error
	}{
		{"no id", "id", start(func(f *LauncherStart) { f.ID = "" })},
		{"no generation", "generation", start(func(f *LauncherStart) { f.Generation = 0 })},
		{"no agent", AgentProgramGoHarness, start(func(f *LauncherStart) { f.Agent = nil })},
		{"an agent of another program", AgentProgramGoHarness, start(func(f *LauncherStart) { f.Agent.Program = AgentProgramClaudeCode; f.Agent.Executor = nil })},
		{"no claim", "claim", start(func(f *LauncherStart) { f.Claim = "" })},
		{"a claim that is no claim token", "claim", start(func(f *LauncherStart) { f.Claim = "Legion-945" })},
		{"an argv", "argv", start(func(f *LauncherStart) { f.Argv = []string{"/bin/true"} })},
		{"env", "env", start(func(f *LauncherStart) { f.Env = []string{"LEGION_BOOT_TOKEN=x"} })},
		{"a GitHub credential", "gitHubCredential", start(func(f *LauncherStart) {
			f.GitHubCredential = &LauncherGitHubCredential{HostsFile: "hosts.yml", TokenDigest: "d", WaitMs: 1}
		})},
		{"a resume session ID", "resumeSessionId", start(func(f *LauncherStart) { f.ResumeSessionID = "ses_1" })},
		{"a resume file", "resumeFile", start(func(f *LauncherStart) { f.ResumeFile = "session.jsonl" })},
		{"a resume session", "resumeSession", start(func(f *LauncherStart) { f.ResumeSession = "ses_1" })},
		{"a providers directory", "providerEnvDir", start(func(f *LauncherStart) { f.Agent.ProviderEnvDir = "/var/run/legion/providers" })},
		{"tool servers", "toolServers", start(func(f *LauncherStart) {
			f.Agent.ToolServers = []LauncherToolServer{{Name: "legion", Command: "/opt/bun", Env: map[string]string{"TOKEN": "x"}}}
		})},
		{"an executable", "executable", start(func(f *LauncherStart) { f.Agent.Executable = "/usr/local/bin/omp" })},
		{"beside commands", "beside", start(func(f *LauncherStart) { f.Agent.Beside = [][]string{{"/bin/sh", "-c", "echo $TOKEN"}} })},
		{"plugin directories", "pluginDirs", start(func(f *LauncherStart) { f.Agent.PluginDirs = []string{"/opt/plugin"} })},
		{"a skill installer", "skillInstaller", start(func(f *LauncherStart) { f.Agent.SkillInstaller = "/usr/local/bin/activate-role" })},
		{"no role text file", "roleTextFile", start(func(f *LauncherStart) { f.Agent.RoleTextFile = "" })},
		{"no files", "files", start(func(f *LauncherStart) { f.Files = nil })},
		{"a boot token in place of the role's text", "roleTextFile", start(func(f *LauncherStart) {
			f.Agent.RoleTextFile, f.Files = "/state/g9/LEGION_BOOT_TOKEN", map[string]string{"LEGION_BOOT_TOKEN": "x"}
		})},
		{"a file beside the role's text", "files", start(func(f *LauncherStart) { f.Files["boot-token"] = "x" })},
		{"another file in place of the role's text", "files", start(func(f *LauncherStart) { f.Files = map[string]string{"boot-token": "x"} })},
		{"an executor without a pod", "podUid", start(func(f *LauncherStart) { f.Agent.Executor.PodUID, f.Agent.Executor.HostRef = "", "pod:" })},
		{"an executor whose pod has a colon", "podUid", start(func(f *LauncherStart) { f.Agent.Executor.PodUID, f.Agent.Executor.HostRef = "a:b", "pod:a:b" })},
		{"an executor on another pod", "hostRef", start(func(f *LauncherStart) { f.Agent.Executor.HostRef = "pod:uid-2" })},
		{"an executor on a host", "hostRef", start(func(f *LauncherStart) { f.Agent.Executor.HostRef = "host:box-1" })},
	} {
		if !errors.Is(tc.err, ErrMalformedFrame) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: ValidateEnrolledHarness = %v, want ErrMalformedFrame that names %s", tc.name, tc.err, tc.says)
		}
	}
}

func TestAPodsStartTakesNoOrderForAHarness(t *testing.T) {
	t.Parallel()
	harness := harnessStart()
	harness.Argv = []string{"/bin/true"}
	if err := harness.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "ValidateEnrolledHarness") {
		t.Errorf("a pod's start took an order for the harness: %v", err)
	}
	claude := agentOrder()
	claude.Agent.Executor = &LauncherAgentExecutor{PodUID: "uid-1", HostRef: "pod:uid-1"}
	if err := claude.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "executor") {
		t.Errorf("an order for Claude Code took an executor: %v", err)
	}
}
