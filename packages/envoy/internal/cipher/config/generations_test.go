package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/logtest"
)

// switchedPolicy is one policy choice a rollout can change either way: the policy settings of the
// generation that has it on and of the one that has it off, the runtime settings only the first
// uses, and what a Config holds of those.
type switchedPolicy struct {
	name             string
	on, off, runtime map[string]string
	read             func(Config) any
	held, none       any
}

func switchedPolicies() []switchedPolicy {
	type checks struct {
		url, tokenFile  string
		deadline, judge bool
		failureTTL      time.Duration
	}
	base := validEnv()
	judge := judgeEnv()
	return []switchedPolicy{
		{
			name: "sign-in, with a model judge",
			on:   map[string]string{"BROKER_SIGNIN": ""}, off: map[string]string{"BROKER_SIGNIN": "off"},
			runtime: map[string]string{
				"BROKER_SIGNIN_ISSUER": base["BROKER_SIGNIN_ISSUER"], "BROKER_SIGNIN_CLIENT_ID": base["BROKER_SIGNIN_CLIENT_ID"],
				"BROKER_SIGNIN_CLIENT_SECRET_FILE": base["BROKER_SIGNIN_CLIENT_SECRET_FILE"], "BROKER_SIGNIN_DOMAIN": base["BROKER_SIGNIN_DOMAIN"],
				"BROKER_SIGNIN_SESSION_SECONDS": "600",
				"BROKER_JUDGE_MODEL_URL":        judge["BROKER_JUDGE_MODEL_URL"], "BROKER_JUDGE_MODEL": judge["BROKER_JUDGE_MODEL"],
				"BROKER_JUDGE_MODEL_AUDIENCE": judge["BROKER_JUDGE_MODEL_AUDIENCE"], "BROKER_JUDGE_MODEL_PROTOCOL": "anthropic-messages",
			},
			read: func(c Config) any {
				return [2]any{c.SignIn, [3]string{c.JudgeModelURL, c.JudgeModel, c.JudgeModelAudience}}
			},
			held: [2]any{
				approval.SignIn{Issuer: "https://accounts.example.com", ClientID: "broker-client", ClientSecret: signInSecret, Domain: "example.com", SessionLifetime: 600 * time.Second},
				[3]string{judge["BROKER_JUDGE_MODEL_URL"], judge["BROKER_JUDGE_MODEL"], judge["BROKER_JUDGE_MODEL_AUDIENCE"]},
			},
			none: [2]any{approval.SignIn{}, [3]string{}},
		},
		{
			name: "the project checks",
			on:   map[string]string{"BROKER_PROJECT_ACCESS_URL": judge["BROKER_JUDGE_DISPATCH_URL"]}, off: map[string]string{"BROKER_PROJECT_ACCESS_URL": ""},
			runtime: map[string]string{
				"BROKER_PROJECT_ACCESS_TOKEN_FILE": "/run/stack/token", "BROKER_HOLD_REQUIRES_DEADLINE": "true",
				"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL": "50ms", "BROKER_JUDGE_DISPATCH_CHECK": "EX-42,0ca0c519-0940-43a0-8d2d-ea8e99a2a34a",
			},
			read: func(c Config) any {
				return checks{c.ProjectAccessURL, c.ProjectAccessTokenFile, c.HoldRequiresDeadline, c.JudgeDispatchCheck != nil, c.ProjectAccessTestFailureTTL}
			},
			held: checks{judge["BROKER_JUDGE_DISPATCH_URL"], "/run/stack/token", true, true, 50 * time.Millisecond},
			none: checks{},
		},
		{
			name: "the 1Password store",
			on: map[string]string{"BROKER_SECRETS_STORE": "onepassword", "BROKER_SECRETS_PREFIX": "agent-secrets-",
				"BROKER_ONEPASSWORD_VAULT": "fixturevault00000000000000", "BROKER_SECRETS_KMS_KEY_ARN": ""},
			off: map[string]string{"BROKER_SECRETS_STORE": "", "BROKER_SECRETS_PREFIX": base["BROKER_SECRETS_PREFIX"],
				"BROKER_ONEPASSWORD_VAULT": "", "BROKER_SECRETS_KMS_KEY_ARN": base["BROKER_SECRETS_KMS_KEY_ARN"]},
			runtime: map[string]string{"BROKER_ONEPASSWORD_TOKEN_FILE": "/run/stack/onepassword", "BROKER_ONEPASSWORD_DAILY_REQUESTS": "100"},
			read:    func(c Config) any { return c.Secrets.Store() },
			held:    "onepassword", none: "aws-secrets-manager",
		},
	}
}

// under is the environment of a deployment that serves policy and sets every runtime setting of s,
// with a candidate's profiles file mounted where mounted is true. Sign-in is off in it only where
// policy says so.
func (s switchedPolicy) under(policy map[string]string, mounted bool) map[string]string {
	e := validEnv()
	e["BROKER_JUDGE_DISPATCH_URL"], e["BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"] = judgeEnv()["BROKER_JUDGE_DISPATCH_URL"], judgeEnv()["BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"]
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	if mounted {
		e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/candidate/profiles.json"
	}
	maps.Copy(e, s.runtime)
	maps.Copy(e, policy)
	return e
}

//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestEachGenerationHoldsOnlyTheRuntimeSettingsItsOwnPolicyUses(t *testing.T) {
	for _, s := range switchedPolicies() {
		for _, turnsOn := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/turned on=%t", s.name, turnsOn), func(t *testing.T) {
				capture := &logtest.Recorder{}
				logtest.SetDefault(t, capture)
				serves, next, wantActive, wantCandidate, leavesOut, whole := s.on, s.off, s.held, s.none, "candidate_without", "active_without"
				if turnsOn {
					serves, next, wantActive, wantCandidate, leavesOut, whole = s.off, s.on, s.none, s.held, whole, leavesOut
				}
				active, candidate, err := LoadGenerations(env(s.under(serves, true)), next)
				if err != nil || candidate == nil {
					t.Fatalf("LoadGenerations = candidate %v, %v; want both generations loaded", candidate, err)
				}
				if got := s.read(active); got != wantActive {
					t.Errorf("the active generation holds %v; want %v", got, wantActive)
				}
				if got := s.read(*candidate); got != wantCandidate {
					t.Errorf("the candidate holds %v; want %v", got, wantCandidate)
				}
				if active.ProfilesFile != "/etc/broker/profiles.json" || candidate.ProfilesFile != "/etc/broker/candidate/profiles.json" || candidate.CandidateProfilesFile != "" {
					t.Errorf("the profiles files are %q and %q, the candidate's own candidate %q; want each generation's own and none", active.ProfilesFile, candidate.ProfilesFile, candidate.CandidateProfilesFile)
				}
				var lines []map[string]any
				for _, record := range capture.Records() {
					if record.Message != generationSettingsMessage {
						continue
					}
					if record.Level != slog.LevelInfo {
						t.Errorf("the line is at %s; want INFO", record.Level)
					}
					fields := map[string]any{}
					record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
					lines = append(lines, fields)
				}
				if len(lines) != 1 || len(lines[0]) != 2 {
					t.Fatalf("LoadGenerations logged %v; want one line of the settings left out of each generation", lines)
				}
				if got, _ := lines[0][leavesOut].([]string); !slices.Equal(got, slices.Sorted(maps.Keys(s.runtime))) {
					t.Errorf("%s names %q; want each of %q and no value", leavesOut, got, slices.Sorted(maps.Keys(s.runtime)))
				}
				if got, _ := lines[0][whole].([]string); len(got) != 0 {
					t.Errorf("%s names %q; want none, that generation using them all", whole, got)
				}
			})
		}
	}
}

func TestARuntimeSettingNeitherGenerationUsesIsRefused(t *testing.T) {
	for _, s := range switchedPolicies() {
		_, want := Load(env(s.under(s.off, false)))
		if want == nil || !slices.ContainsFunc(slices.Collect(maps.Keys(s.runtime)), func(name string) bool { return strings.Contains(want.Error(), name) }) {
			t.Fatalf("%s: Load of a policy with it off, beside its runtime settings, = %v; want one of them refused", s.name, want)
		}
		for _, row := range []struct {
			name    string
			mounted bool
		}{{"with no candidate", false}, {"with a candidate that has it off too", true}} {
			if _, candidate, err := LoadGenerations(env(s.under(s.off, row.mounted)), s.off); err == nil || err.Error() != want.Error() || candidate != nil {
				t.Errorf("%s, %s: LoadGenerations = %v; want Load's own refusal, %v", s.name, row.name, err, want)
			}
		}
	}
}

// TestABadCandidateLeavesTheActiveGenerationLoaded: active turns each choice off, and the
// environment sets the runtime settings that only its candidate would use.
//
//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestABadCandidateLeavesTheActiveGenerationLoaded(t *testing.T) {
	for _, s := range switchedPolicies() {
		for _, row := range []struct {
			name string
			load func(getenv func(string) string) (Config, error)
		}{
			{"its policy settings cannot be read", LoadActive},
			{"it names no store there is", func(getenv func(string) string) (Config, error) {
				active, candidate, err := LoadGenerations(getenv, map[string]string{"BROKER_SECRETS_STORE": "no-such-store"})
				if !errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "no-such-store") || candidate != nil {
					return active, fmt.Errorf("LoadGenerations = candidate %v, %w; want ErrCandidate naming the store, and no candidate", candidate, err)
				}
				return active, nil
			}},
		} {
			t.Run(s.name+"/"+row.name, func(t *testing.T) {
				capture := &logtest.Recorder{}
				logtest.SetDefault(t, capture)
				active, err := row.load(env(s.under(s.off, true)))
				if err != nil {
					t.Fatalf("the active generation beside a bad candidate: %v; want it loaded", err)
				}
				if got := s.read(active); got != s.none || active.ProfilesFile != "/etc/broker/profiles.json" {
					t.Errorf("the active generation of %q holds %v; want its own profiles file and %v", active.ProfilesFile, got, s.none)
				}
				var named [][]string
				for _, record := range capture.Records() {
					if record.Message != activeAloneMessage || record.Level != slog.LevelInfo {
						continue
					}
					record.Attrs(func(attr slog.Attr) bool {
						if attr.Key == "active_without" {
							names, _ := attr.Value.Any().([]string)
							named = append(named, names)
						}
						return true
					})
				}
				if want := slices.Sorted(maps.Keys(s.runtime)); len(named) != 1 || !slices.Equal(named[0], want) {
					t.Errorf("the INFO lines name %q; want one line naming %q and no value", named, want)
				}
			})
		}
		_, want := Load(env(s.under(s.off, false)))
		if _, err := LoadActive(env(s.under(s.off, false))); want == nil || err == nil || err.Error() != want.Error() {
			t.Errorf("%s: LoadActive with no candidate mounted = %v; want Load's own refusal, %v", s.name, err, want)
		}
	}
}

// A rollout that adds a machine account pins it in the settings both generations share, and only the
// candidate lists it. Where the candidate's own settings cannot be read, the pod must still serve.
func TestABadCandidateLeavesItsMachinesPinsOutOfTheActiveGeneration(t *testing.T) {
	const listed, added = "old-fleet@example-project.iam.gserviceaccount.com", "new-fleet@example-project.iam.gserviceaccount.com"
	e := validEnv()
	e["BROKER_PROFILES_FILE"], e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/profiles.json", "/etc/broker/candidate/profiles.json"
	e["BROKER_GOOGLE_OIDC_AUDIENCE"], e["BROKER_VM_SERVICES"] = "example-broker", "old-fleet="+listed
	e["BROKER_VM_PROJECTS"] = listed + "=example-project " + added + "=example-project"
	e["BROKER_VM_INSTANCES"] = listed + "=example-vm-* " + added + "=example-vm-*"
	active, err := LoadActive(env(e))
	if err != nil {
		t.Fatalf("LoadActive beside a candidate that cannot be read = %v; want the served generation loaded", err)
	}
	if got := active.Identity.MachineServices(); !maps.Equal(got, map[string]string{listed: "old-fleet"}) {
		t.Errorf("the served generation's machines = %v; want %s alone", got, listed)
	}
	delete(e, "BROKER_CANDIDATE_PROFILES_FILE")
	if _, err := LoadActive(env(e)); err == nil || !strings.Contains(err.Error(), added) {
		t.Errorf("control: LoadActive with no candidate mounted = %v; want the pin refused, naming %s", err, added)
	}
}

func TestAFaultOfTheActiveGenerationIsNotTheCandidates(t *testing.T) {
	e := validEnv()
	e["BROKER_CANDIDATE_PROFILES_FILE"], e["BROKER_SECRETS_STORE"] = "/etc/broker/candidate/profiles.json", "no-such-store"
	for _, row := range []struct {
		name      string
		candidate map[string]string
	}{
		{"beside a candidate that loads", map[string]string{"BROKER_SECRETS_STORE": ""}},
		{"beside a candidate with the same fault", nil},
	} {
		if _, candidate, err := LoadGenerations(env(e), row.candidate); err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "no-such-store") || candidate != nil {
			t.Errorf("%s: LoadGenerations = candidate %v, %v; want active's own error, which is not ErrCandidate", row.name, candidate, err)
		}
	}
}

func TestLoadGenerationsLoadsOneConfigWhereNoCandidateIsMounted(t *testing.T) {
	active, candidate, err := LoadGenerations(env(validEnv()), nil)
	if err != nil || candidate != nil || active.SignIn.Issuer != validEnv()["BROKER_SIGNIN_ISSUER"] {
		t.Fatalf("LoadGenerations = sign-in %q, candidate %v, %v; want the one configuration and no candidate", active.SignIn.Issuer, candidate, err)
	}
}

func TestAPrivateDestinationIsLeftOutOfTheGenerationThatDoesNotBindIt(t *testing.T) {
	const setting = "dispatch.test=http://dispatch.dispatch.svc.cluster.local:8766"
	e := airlockEnv()
	delete(e, "BROKER_PROFILES_FILE")
	e["BROKER_CANDIDATE_PROFILES_FILE"], e["BROKER_PROXY_PRIVATE_UPSTREAM"] = "/etc/broker/candidate/profiles.json", setting
	active, candidate, err := LoadGenerations(env(e), nil)
	if err != nil || len(active.ProxyPrivateUpstreams) != 0 || candidate == nil || len(candidate.ProxyPrivateUpstreams) != 1 {
		t.Fatalf("LoadGenerations of a first profiles file and its private destination = %v, %v, %v; want the destination on the candidate alone", active.ProxyPrivateUpstreams, candidate, err)
	}

	bound := proxyrules.Rules{Names: []proxyrules.Binding{privateEntry()}}
	moved := privateEntry()
	moved.Inline.Hosts = []string{"Other.test"}
	other := proxyrules.Rules{Names: []proxyrules.Binding{moved}}
	upstreams, err := ParsePrivateUpstreams(setting + " other.test=http://10.0.0.9:8766 unbound.test=http://10.0.0.9:8767")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name       string
		own, other proxyrules.Rules
		want       []string
	}{
		{"the active generation", bound, other, []string{"dispatch.test", "unbound.test"}},
		{"the candidate", other, bound, []string{"other.test", "unbound.test"}},
		{"a generation that binds none", proxyrules.Rules{}, bound, []string{"other.test", "unbound.test"}},
		{"two generations that bind one", bound, bound, []string{"dispatch.test", "other.test", "unbound.test"}},
	} {
		var hosts []string
		for _, upstream := range UpstreamsOf(row.own, row.other, upstreams) {
			hosts = append(hosts, upstream.Host)
		}
		if !slices.Equal(hosts, row.want) {
			t.Errorf("%s keeps %q; want %q", row.name, hosts, row.want)
		}
	}
	if len(upstreams) != 3 {
		t.Fatalf("UpstreamsOf left its argument with %d destinations; want its 3", len(upstreams))
	}
	if kept := UpstreamsOfActive(bound, upstreams); len(kept) != 1 || kept[0].Host != "dispatch.test" {
		t.Errorf("an active generation beside a candidate whose profiles cannot be read keeps %v; want dispatch.test alone", kept)
	}
}

// A pool whose policy names hosts and a mounted intermediate each sign for one generation's hosts, so
// a candidate that binds others is given an authority of its own. The served generation never reads
// it, and one the candidate cannot use leaves the served one loaded.
func TestTheCandidateSignsFromItsOwnAuthority(t *testing.T) {
	type authority struct{ pool, certificate, key string }
	const (
		pools       = "projects/example-project/locations/us-west1/caPools/"
		nextPool    = "BROKER_CANDIDATE_PROXY_CA_POOL"
		nextCert    = "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE"
		nextKey     = "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE"
		servingPool = "BROKER_PROXY_CA_POOL"
	)
	mounted := airlockEnv()
	pair := authority{certificate: mounted["BROKER_AIRLOCK_CA_CERT_FILE"], key: mounted["BROKER_AIRLOCK_CA_KEY_FILE"]}
	pooled := pair
	pooled.pool = pools + "proxy"
	pooledNext := pair
	pooledNext.pool = pools + "proxy-next"
	for _, row := range []struct {
		name              string
		more              map[string]string
		active, candidate authority
		refused           string
	}{
		{"one pair for both", nil, pair, pair, ""},
		{"a pair each", map[string]string{nextCert: " /etc/broker/next/tls.crt", nextKey: "/etc/broker/next/tls.key\n"}, pair, authority{certificate: "/etc/broker/next/tls.crt", key: "/etc/broker/next/tls.key"}, ""},
		{"one pool for both", map[string]string{servingPool: pooled.pool}, pooled, pooled, ""},
		{"a pool each", map[string]string{servingPool: pooled.pool, nextPool: pooledNext.pool}, pooled, pooledNext, ""},
		{"half a pair", map[string]string{nextCert: "/etc/broker/next/tls.crt"}, pair, authority{}, "set both or neither"},
		{"a pair beside a pool", map[string]string{servingPool: pooled.pool, nextCert: "/etc/broker/next/tls.crt", nextKey: "/etc/broker/next/tls.key"}, pooled, authority{}, "beside " + servingPool},
		{"a pool beside a pair", map[string]string{nextPool: pooledNext.pool}, pair, authority{}, "without " + servingPool},
		{"a pool that is no resource name", map[string]string{servingPool: pooled.pool, nextPool: "proxy-next"}, pooled, authority{}, `"proxy-next"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := airlockEnv()
			e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/candidate/profiles.json"
			maps.Copy(e, row.more)
			active, candidate, err := LoadGenerations(env(e), nil)
			if got := (authority{active.ProxyCAPool, active.AirlockCACertFile, active.AirlockCAKeyFile}); got != row.active {
				t.Errorf("the served generation signs from %+v; want %+v, whatever the candidate is given", got, row.active)
			}
			if row.refused != "" {
				if !errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), row.refused) || candidate != nil {
					t.Fatalf("LoadGenerations = candidate %v, %v; want ErrCandidate saying %s", candidate, err, row.refused)
				}
				return
			}
			if err != nil || candidate == nil {
				t.Fatalf("LoadGenerations = candidate %v, %v; want both generations", candidate, err)
			}
			if got := (authority{candidate.ProxyCAPool, candidate.AirlockCACertFile, candidate.AirlockCAKeyFile}); got != row.candidate {
				t.Errorf("the candidate signs from %+v; want %+v", got, row.candidate)
			}
		})
	}
	for _, name := range []string{nextPool, nextCert, nextKey} {
		e := airlockEnv()
		e[name] = "/etc/broker/next"
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "BROKER_CANDIDATE_PROFILES_FILE") {
			t.Errorf("Load with %s and no candidate = %v; want a refusal naming both settings", name, err)
		}
		if slices.Contains(PolicySettings(), name) {
			t.Errorf("PolicySettings lists %s; want it out of the policy inputs", name)
		}
	}
}

// TestTheAccessDigestFollowsWhatEachGenerationAllows: an entry the candidate's settings take away
// changes the candidate's digest alone, and an entry of a setting read once at the start, which both
// generations are held under, changes both. No digest of the policy says that either changed, which is
// why this one is recorded.
func TestTheAccessDigestFollowsWhatEachGenerationAllows(t *testing.T) {
	const kept, dropped = "kept-fleet=kept-fleet@example-project.iam.gserviceaccount.com", "kept-fleet=dropped-fleet@example-project.iam.gserviceaccount.com"
	load := func(pairs, next string) (active, candidate Config) {
		t.Helper()
		e := validEnv()
		e["BROKER_PROFILES_FILE"], e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/profiles.json", "/etc/broker/candidate/profiles.json"
		e["BROKER_GOOGLE_OIDC_AUDIENCE"], e["BROKER_VM_SERVICES"] = "example-broker", kept+" "+dropped
		e["BROKER_SESSION_ACCOUNT_PAIRS"] = pairs
		active, held, err := LoadGenerations(env(e), map[string]string{"BROKER_VM_SERVICES": next})
		if err != nil || held == nil {
			t.Fatalf("LoadGenerations = candidate %v, %v; want both generations", held, err)
		}
		return active, *held
	}
	active, same := load("", "\n"+kept+"\n\t"+dropped+" ")
	if active.AccessDigest == "" || same.AccessDigest != active.AccessDigest {
		t.Errorf("two generations of the same entries have the digests %q and %q; want one, whatever the white space", active.AccessDigest, same.AccessDigest)
	}
	served, removed := load("", kept)
	if served.AccessDigest != active.AccessDigest || removed.AccessDigest == active.AccessDigest {
		t.Errorf("with an account the candidate drops, the digests are %q and %q; want the served generation's still %q and the candidate's another", served.AccessDigest, removed.AccessDigest, active.AccessDigest)
	}
	_, before, err := same.PolicyConfiguration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if _, after, err := removed.PolicyConfiguration.Descriptor(); err != nil || after != before {
		t.Errorf("the configuration's digest with the account dropped = %s, %v; want %s still, or this case shows nothing", after, err, before)
	}
	pairedActive, pairedNext := load("system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-next:example-worker", kept+" "+dropped)
	if pairedActive.AccessDigest == active.AccessDigest || pairedNext.AccessDigest != pairedActive.AccessDigest {
		t.Errorf("with a pair of accounts added, the digests are %q and %q; want one, and not %q", pairedActive.AccessDigest, pairedNext.AccessDigest, active.AccessDigest)
	}
	// The groups whose members' pods act for them: a namespace taken away moves no digest of the policy.
	rosters := func(groups string) string {
		return accessDigest(env(map[string]string{"BROKER_PERSON_ROSTER_GROUPS": groups}))
	}
	if one := rosters("engineering=engineering@example.com"); one == rosters("engineering=engineering@example.com research=research@example.com") {
		t.Errorf("with a roster namespace dropped, the digest is %q still; want another", one)
	}
	// A machine id written as JSON may hold spaces, and two ids that differ only in them are two machines.
	machines := func(ids string) string {
		return accessDigest(env(map[string]string{"BROKER_NATS_LISTENER_MACHINE_IDS": ids}))
	}
	one := machines(`json=["example host"]`)
	if one == machines(`json=["example  host"]`) {
		t.Errorf("with another machine id, one space longer, the digest is %q still; want another", one)
	}
	if around := machines(" \tjson=[\"example host\"]\n"); around != one {
		t.Errorf("with white space around the list, the digest is %q; want %q still", around, one)
	}
}

func TestRemovingAnAmazonRoleKeepsTheServiceButChangesTheAccessDigest(t *testing.T) {
	const (
		setting = "BROKER_AWS_MACHINE_ROLES"
		kept    = "worker=arn:aws:iam::111122223333:role/workloads/kept"
		dropped = "worker=arn:aws:iam::111122223333:role/workloads/dropped"
	)
	if !slices.Contains(PolicySettings(), setting) {
		return // This build omits the Amazon identity provider.
	}
	e := validEnv()
	e["BROKER_PROFILES_FILE"], e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/profiles.json", "/etc/broker/candidate/profiles.json"
	e["BROKER_AWS_OIDC_ISSUER"], e["BROKER_AWS_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
	e[setting] = kept + " " + dropped
	active, candidate, err := LoadGenerations(env(e), map[string]string{setting: kept})
	if err != nil || candidate == nil {
		t.Fatalf("LoadGenerations = candidate %v, %v; want both generations", candidate, err)
	}
	_, before, err := active.PolicyConfiguration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if _, after, err := candidate.PolicyConfiguration.Descriptor(); err != nil || after != before {
		t.Fatalf("configuration digest = %q, %v after the role removal; want %q still", after, err, before)
	}
	if candidate.AccessDigest == active.AccessDigest {
		t.Errorf("removing the role left the same access digest %q", active.AccessDigest)
	}
}

// A setting that is empty adds nothing to the digest: an image whose list has one name more agrees
// with an earlier image's process at the same address until a deployment sets that name.
func TestAnUnsetAccessSettingLeavesTheAccessDigestAsItIs(t *testing.T) {
	without := env(map[string]string{"BROKER_SERVICES": "example-service=system:serviceaccount:example:example-sa"})
	digest, listed := accessDigest(without), accessSettings
	t.Cleanup(func() { accessSettings = listed })
	accessSettings = append(slices.Clone(listed), "BROKER_NAMED_BY_A_LATER_IMAGE")
	if got := accessDigest(without); got != digest {
		t.Errorf("with one more name on the list, and that one unset, the digest is %s; want %s still", got, digest)
	}
	with := env(map[string]string{"BROKER_SERVICES": "example-service=system:serviceaccount:example:example-sa", "BROKER_NAMED_BY_A_LATER_IMAGE": "example"})
	if got := accessDigest(with); got == digest {
		t.Errorf("with that one set, the digest is %s still; want another", got)
	}
}

// One environment pins the machines of both generations, and each refuses a pin of an account it does
// not list. A rollout that replaces a machine's service must load both, each with its own pins.
func TestEachGenerationHoldsTheEntriesOfItsOwnMachines(t *testing.T) {
	const dropped, added = "old-fleet@example-project.iam.gserviceaccount.com", "new-fleet@example-project.iam.gserviceaccount.com"
	pinned := func(accounts ...string) map[string]string {
		e := validEnv()
		e["BROKER_PROFILES_FILE"], e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/profiles.json", "/etc/broker/candidate/profiles.json"
		e["BROKER_GOOGLE_OIDC_AUDIENCE"], e["BROKER_VM_SERVICES"] = "example-broker", "old-fleet="+dropped
		for _, account := range accounts {
			e["BROKER_VM_PROJECTS"] += " " + account + "=example-project"
			e["BROKER_VM_INSTANCES"] += " " + account + "=example-vm-*"
			e["BROKER_VM_EXCHANGE_ACCOUNTS"] += " " + account + "=EXAMPLE=ada@example.com"
		}
		return e
	}
	next := map[string]string{"BROKER_VM_SERVICES": "new-fleet=" + added}

	active, candidate, err := LoadGenerations(env(pinned(dropped, added)), next)
	if err != nil || candidate == nil {
		t.Fatalf("LoadGenerations of a rollout that replaces a pinned machine account = candidate %v, %v; want both generations", candidate, err)
	}
	if got := active.Identity.MachineServices(); !maps.Equal(got, map[string]string{dropped: "old-fleet"}) {
		t.Errorf("the served generation's machines = %v; want %s alone", got, dropped)
	}
	if got := candidate.Identity.MachineServices(); !maps.Equal(got, map[string]string{added: "new-fleet"}) {
		t.Errorf("the candidate's machines = %v; want %s alone", got, added)
	}

	const unlisted = "other-fleet@example-project.iam.gserviceaccount.com"
	if _, _, err := LoadGenerations(env(pinned(dropped, added, unlisted)), next); err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), unlisted) {
		t.Errorf("LoadGenerations with a pin of an account neither generation lists = %v; want the served generation's refusal, naming %s", err, unlisted)
	}
	if _, err := Load(env(pinned(dropped, added))); err == nil || !strings.Contains(err.Error(), added) {
		t.Errorf("control: Load with both generations' pins = %v; want it refused, naming %s", err, added)
	}
}

// The same holds for each other setting whose entries are about an account or a secret that the
// policy settings list: a generation that does not list it would refuse the entry the other needs.
func TestEachGenerationHoldsTheEntriesOfItsOwnAccountsAndSecrets(t *testing.T) {
	const (
		sources  = "BROKER_SERVICE_ACCOUNT_MINT_SOURCES"
		bindings = "BROKER_SERVICE_ACCOUNT_SECRETS"
		people   = "BROKER_POD_OPERATORS"
		logins   = "BROKER_SERVICE_LOGINS"
		minter   = "minter@example-project.iam.gserviceaccount.com"
		ada      = "system:serviceaccount:example-ns:ada"
		grace    = "system:serviceaccount:example-ns:grace"
	)
	e := validEnv()
	e["BROKER_PROFILES_FILE"], e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/profiles.json", "/etc/broker/candidate/profiles.json"
	e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://cluster.example", "fixture-pod-audience"
	e[bindings], e[logins] = "OLD_KEY=old-reader@example-project.iam.gserviceaccount.com", "ada-pods="+ada
	e[sources] = "OLD_KEY=" + minter + " NEW_KEY=" + minter
	e[people] = "ada@example.com=" + ada + " grace@example.com=" + grace
	next := map[string]string{bindings: "NEW_KEY=new-reader@example-project.iam.gserviceaccount.com", logins: "grace-pods=" + grace}

	active, candidate, err := LoadGenerations(env(e), next)
	if err != nil || candidate == nil {
		t.Fatalf("LoadGenerations of a rollout that replaces a bound secret and a mapped account = candidate %v, %v; want both generations", candidate, err)
	}
	for _, row := range []struct {
		generation string
		cfg        Config
		secret     string
		account    string
	}{{"served generation", active, "OLD_KEY", ada}, {"candidate", *candidate, "NEW_KEY", grace}} {
		if got := slices.Collect(maps.Keys(row.cfg.PolicyConfiguration.GoogleMintSources)); !slices.Equal(got, []string{row.secret}) {
			t.Errorf("the %s holds the minting sources of %v; want %s alone", row.generation, got, row.secret)
		}
		if got := slices.Collect(maps.Keys(row.cfg.PodOperators)); !slices.Equal(got, []string{row.account}) {
			t.Errorf("the %s maps the accounts %v to people; want %s alone", row.generation, got, row.account)
		}
	}
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "NEW_KEY") {
		t.Errorf("control: Load with both generations' entries = %v; want it refused, naming NEW_KEY", err)
	}
	e[sources] += " OTHER_KEY=" + minter
	if _, _, err := LoadGenerations(env(e), next); err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "OTHER_KEY") {
		t.Errorf("LoadGenerations with a source of a secret neither generation binds = %v; want the served generation's refusal, naming OTHER_KEY", err)
	}
}

func TestACandidateThatCannotLoadIsNamedAsTheCandidate(t *testing.T) {
	e := edgeEnv()
	e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/candidate/profiles.json"
	active, candidate, err := LoadGenerations(env(e), map[string]string{"BROKER_SIGNIN": "off"})
	if !errors.Is(err, ErrCandidate) || candidate != nil || !strings.Contains(err.Error(), "BROKER_CANDIDATE_PROFILES_FILE") || !strings.Contains(err.Error(), "BROKER_EDGE_LISTEN_ADDR") {
		t.Fatalf("LoadGenerations with an edge and a candidate that turns sign-in off = %v; want ErrCandidate, naming the edge's address", err)
	}
	if active.SignIn.Issuer != e["BROKER_SIGNIN_ISSUER"] {
		t.Errorf("the active generation beside it signs in at %q; want it loaded, at %q", active.SignIn.Issuer, e["BROKER_SIGNIN_ISSUER"])
	}
}

const (
	awsGenerationRoleSetting = "BROKER_AWS_MACHINE_ROLES"
	awsGenerationRole        = "arn:aws:iam::111122223333:role/workloads/Worker"
	awsGenerationIssuer      = "https://issuer.example"
	awsGenerationAudience    = "example-broker"
)

func awsGenerationEnv(t *testing.T, e map[string]string) {
	t.Helper()
	if !slices.Contains(PolicySettings(), awsGenerationRoleSetting) {
		t.Skip("this build omits the AWS identity provider")
	}
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/candidate/profiles.json"
	e["BROKER_AWS_OIDC_ISSUER"] = awsGenerationIssuer
	e["BROKER_AWS_OIDC_AUDIENCE"] = awsGenerationAudience
}

func TestLoadGenerationsAWSMachineRoles(t *testing.T) {
	const worker = "worker=" + awsGenerationRole
	for _, row := range []struct {
		name, activeRoles, candidateRoles string
		activeHasRole, candidateHasRole   bool
	}{
		{"first_role_added", "", worker, false, true},
		{"last_role_removed", worker, "", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			awsGenerationEnv(t, e)
			e[awsGenerationRoleSetting] = row.activeRoles
			active, candidate, err := LoadGenerations(env(e), map[string]string{awsGenerationRoleSetting: row.candidateRoles})
			if err != nil || candidate == nil {
				t.Fatalf("LoadGenerations = candidate %v, %v; want both generations loaded", candidate != nil, err)
			}
			for _, generation := range []struct {
				name    string
				cfg     Config
				hasRole bool
			}{{"active", active, row.activeHasRole}, {"candidate", *candidate, row.candidateHasRole}} {
				var want map[string]string
				if generation.hasRole {
					want = map[string]string{awsGenerationRole: "worker"}
				}
				if got := generation.cfg.Identity.MachineServices(); !maps.Equal(got, want) {
					t.Errorf("%s machine services = %v, want %v", generation.name, got, want)
				}
			}
			shared, omitted := active.Identity.WithMachinesOf(candidate.Identity)
			if len(omitted) != 0 {
				t.Fatalf("the shared verifier omits %v, want no omitted AWS role", omitted)
			}
			opened, err := boot.Open(t.Context(), shared, nil)
			if err != nil {
				t.Fatalf("open the shared verifier: %v", err)
			}
			if got := opened.SettingsFields["aws_exchange_issuer"]; got != awsGenerationIssuer {
				t.Errorf("the shared AWS exchange issuer = %q, want %q", got, awsGenerationIssuer)
			}
			if got := opened.SettingsFields["aws_exchange_audience"]; got != awsGenerationAudience {
				t.Errorf("the shared AWS exchange audience = %q, want %q", got, awsGenerationAudience)
			}
		})
	}
}

func TestLoadGenerationsRejectsUnusedOrMalformedAWSPair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		mounted          bool
		issuer, audience string
		candidateRole    string
		wantFault        string
	}{
		{"unused_without_candidate", false, awsGenerationIssuer, awsGenerationAudience, "", "BROKER_AWS_OIDC_AUDIENCE"},
		{"unused_in_both_generations", true, awsGenerationIssuer, awsGenerationAudience, "", "BROKER_AWS_OIDC_AUDIENCE"},
		{"missing_issuer_without_candidate", false, "", awsGenerationAudience, "", "BROKER_AWS_OIDC_ISSUER"},
		{"missing_audience_without_candidate", false, awsGenerationIssuer, "", "", "BROKER_AWS_OIDC_AUDIENCE"},
		{"invalid_issuer_without_candidate", false, "https://issuer.example?invalid=1", awsGenerationAudience, "", "BROKER_AWS_OIDC_ISSUER"},
		{"invalid_issuer_with_first_role", true, "https://issuer.example?invalid=1", awsGenerationAudience, "worker=" + awsGenerationRole, "BROKER_AWS_OIDC_ISSUER"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := validEnv()
			awsGenerationEnv(t, e)
			e["BROKER_AWS_OIDC_ISSUER"], e["BROKER_AWS_OIDC_AUDIENCE"] = row.issuer, row.audience
			if !row.mounted {
				delete(e, "BROKER_CANDIDATE_PROFILES_FILE")
			}
			_, candidate, err := LoadGenerations(env(e), map[string]string{awsGenerationRoleSetting: row.candidateRole})
			if candidate != nil || err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), row.wantFault) {
				t.Errorf("LoadGenerations = candidate %v, %v, want the process setting %s refused", candidate != nil, err, row.wantFault)
			}
		})
	}
}

func TestAnUnusableCandidateCanIntroduceTheFirstAWSRole(t *testing.T) {
	t.Parallel()
	e := validEnv()
	awsGenerationEnv(t, e)
	e["BROKER_EXCHANGE_INTROSPECTORS"] = awsGenerationRole + "=nats"

	assertActive := func(t *testing.T, active Config) {
		t.Helper()
		if active.ProfilesFile != "/etc/broker/profiles.json" {
			t.Errorf("served profiles = %q, want the active generation", active.ProfilesFile)
		}
		if machines := active.Identity.MachineServices(); len(machines) != 0 {
			t.Errorf("served machine identities = %v, want none", machines)
		}
		if len(active.Introspectors) != 0 {
			t.Errorf("served introspectors = %v, want none", active.Introspectors)
		}
	}
	t.Run("unreadable_settings", func(t *testing.T) {
		t.Parallel()
		active, err := LoadActive(env(e))
		if err != nil {
			t.Fatalf("LoadActive with only the candidate's AWS issuer, audience and binding: %v", err)
		}
		assertActive(t, active)
	})
	t.Run("malformed_roles", func(t *testing.T) {
		t.Parallel()
		settings := map[string]string{awsGenerationRoleSetting: "worker=" + awsGenerationRole + " malformed-role-entry"}
		active, candidate, err := LoadGenerations(env(e), settings)
		if candidate != nil || !errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "malformed-role-entry") {
			t.Fatalf("LoadGenerations = candidate %v, %v, want ErrCandidate naming the malformed role entry", candidate != nil, err)
		}
		assertActive(t, active)
	})
}

func TestLoadGenerationsAWSIntrospectors(t *testing.T) {
	t.Parallel()
	const (
		setting  = "BROKER_EXCHANGE_INTROSPECTORS"
		retained = "arn:aws:iam::111122223333:role/workloads/Retained"
		unknown  = "arn:aws:iam::111122223333:role/workloads/Unknown"
	)
	role := identity.Account{Kind: "aws", Address: awsGenerationRole}
	pod := identity.Account{Kind: "kubernetes", Address: introspectedWorker}
	listener := identity.Account{Kind: "kubernetes", Address: testDispatch}
	for _, row := range []struct {
		name, activeRoles, candidateRoles string
		activeHasRestricted               bool
	}{
		{"candidate_role", "worker=" + retained, "worker=" + retained + " worker=" + awsGenerationRole, false},
		{"active_role", "worker=" + retained + " worker=" + awsGenerationRole, "worker=" + retained, true},
		{"first_role_added", "", "worker=" + awsGenerationRole, false},
		{"last_role_removed", "worker=" + awsGenerationRole, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := introspectorsEnv()
			awsGenerationEnv(t, e)
			e[awsGenerationRoleSetting] = row.activeRoles
			next := map[string]string{awsGenerationRoleSetting: row.candidateRoles}
			e[setting] = awsGenerationRole + "=" + testDispatch + ",nats " + introspectedWorker + "=" + testDispatch

			active, candidate, err := LoadGenerations(env(e), next)
			if err != nil || candidate == nil {
				t.Fatalf("LoadGenerations = candidate %v, %v; want both generations loaded", candidate != nil, err)
			}
			for _, generation := range []struct {
				name    string
				cfg     Config
				hasRole bool
			}{{"active", active, row.activeHasRestricted}, {"candidate", *candidate, !row.activeHasRestricted}} {
				want := map[identity.Account][]identity.Account{pod: {listener}}
				if generation.hasRole {
					want[role] = []identity.Account{listener, {Kind: "nats", Address: "auth"}}
				}
				if got := generation.cfg.Introspectors; !maps.EqualFunc(got, want, slices.Equal) {
					t.Errorf("%s introspectors = %v, want %v", generation.name, got, want)
				}
			}
			e[setting] += " " + unknown + "=nats"
			if _, candidate, err := LoadGenerations(env(e), next); candidate != nil || err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), unknown) {
				t.Errorf("LoadGenerations = candidate %v, %v, want the binding to the unknown role %s refused", candidate != nil, err, unknown)
			}
			e[setting] = "arn:aws:iam::111122223333:user/NotARole=nats"
			if _, candidate, err := LoadGenerations(env(e), next); candidate != nil || err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "complete IAM role ARN") {
				t.Errorf("LoadGenerations with a malformed role = candidate %v, %v, want the malformed role refused", candidate != nil, err)
			}
		})
	}
}

func TestLoadActiveAWSIntrospectorsWithUnreadableCandidateSettings(t *testing.T) {
	t.Parallel()
	const activeRole = "arn:aws:iam::111122223333:role/workloads/Active"
	e := introspectorsEnv()
	awsGenerationEnv(t, e)
	e[awsGenerationRoleSetting] = "worker=" + activeRole
	e["BROKER_EXCHANGE_INTROSPECTORS"] = activeRole + "=nats " + awsGenerationRole + "=nats"

	legacy := maps.Clone(e)
	delete(legacy, "BROKER_CANDIDATE_PROFILES_FILE")
	if _, err := LoadActive(env(legacy)); err == nil || !strings.Contains(err.Error(), awsGenerationRole) {
		t.Fatalf("LoadActive without a mounted candidate = %v, want refusal naming %s", err, awsGenerationRole)
	}

	active, err := LoadActive(env(e))
	if err != nil {
		t.Fatalf("LoadActive with unreadable candidate settings: %v", err)
	}
	want := map[identity.Account][]identity.Account{
		{Kind: "aws", Address: activeRole}: {{Kind: "nats", Address: "auth"}},
	}
	if !maps.EqualFunc(active.Introspectors, want, slices.Equal) {
		t.Errorf("active introspectors = %v, want %v", active.Introspectors, want)
	}

	for _, bad := range []string{activeRole + "=", awsGenerationRole, "arn:aws:iam::111122223333:user/NotARole=nats"} {
		e["BROKER_EXCHANGE_INTROSPECTORS"] = bad
		if _, err := LoadActive(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_EXCHANGE_INTROSPECTORS") {
			t.Errorf("LoadActive with malformed binding %q = %v, want an introspector refusal", bad, err)
		}
	}
}

func TestLoadGenerationsAWSIntrospectorsWithMalformedCandidateRoles(t *testing.T) {
	t.Parallel()
	const activeRole = "arn:aws:iam::111122223333:role/workloads/Active"
	e := introspectorsEnv()
	awsGenerationEnv(t, e)
	e[awsGenerationRoleSetting] = "worker=" + activeRole
	e["BROKER_EXCHANGE_INTROSPECTORS"] = activeRole + "=nats " + awsGenerationRole + "=nats"
	next := map[string]string{awsGenerationRoleSetting: "worker=" + awsGenerationRole}
	if _, candidate, err := LoadGenerations(env(e), next); err != nil || candidate == nil {
		t.Fatalf("LoadGenerations before the candidate role list was malformed = candidate %v, %v", candidate != nil, err)
	}

	next[awsGenerationRoleSetting] += " malformed-role-entry"
	active, candidate, err := LoadGenerations(env(e), next)
	if candidate != nil || !errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), "malformed-role-entry") {
		t.Fatalf("LoadGenerations = candidate %v, %v, want ErrCandidate naming the malformed role entry", candidate != nil, err)
	}
	want := map[identity.Account][]identity.Account{
		{Kind: "aws", Address: activeRole}: {{Kind: "nats", Address: "auth"}},
	}
	if !maps.EqualFunc(active.Introspectors, want, slices.Equal) {
		t.Errorf("active introspectors = %v, want %v", active.Introspectors, want)
	}

	const unknown = "arn:aws:iam::111122223333:role/workloads/Unknown"
	e["BROKER_EXCHANGE_INTROSPECTORS"] += " " + unknown + "=nats"
	if _, candidate, err := LoadGenerations(env(e), next); candidate != nil || err == nil || errors.Is(err, ErrCandidate) || !strings.Contains(err.Error(), unknown) {
		t.Errorf("LoadGenerations with a binding neither generation declares = candidate %v, %v, want the active refusal naming %s", candidate != nil, err, unknown)
	}
}

func TestLoadGenerationsGoogleIntrospectors(t *testing.T) {
	t.Parallel()
	const (
		activeAccount    = "old-fleet@example-project.iam.gserviceaccount.com"
		candidateAccount = "new-fleet@example-project.iam.gserviceaccount.com"
	)
	e := introspectorsEnv()
	e["BROKER_PROFILES_FILE"] = "/etc/broker/profiles.json"
	e["BROKER_CANDIDATE_PROFILES_FILE"] = "/etc/broker/candidate/profiles.json"
	e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "example-broker"
	e["BROKER_VM_SERVICES"] = "old-fleet=" + activeAccount
	e["BROKER_VM_EXCHANGE_ACCOUNTS"] = activeAccount + "=EXAMPLE=ada@example.com " + candidateAccount + "=EXAMPLE=ada@example.com"
	e["BROKER_EXCHANGE_INTROSPECTORS"] = "google:" + candidateAccount + "=nats"
	next := map[string]string{"BROKER_VM_SERVICES": "new-fleet=" + candidateAccount}

	active, candidate, err := LoadGenerations(env(e), next)
	if err != nil || candidate == nil {
		t.Fatalf("LoadGenerations = candidate %v, %v, want both configurations", candidate != nil, err)
	}
	if len(active.Introspectors) != 0 {
		t.Errorf("active introspectors = %v, want none", active.Introspectors)
	}
	want := map[identity.Account][]identity.Account{
		{Kind: "google", Address: candidateAccount}: {{Kind: "nats", Address: "auth"}},
	}
	if !maps.EqualFunc(candidate.Introspectors, want, slices.Equal) {
		t.Errorf("candidate introspectors = %v, want %v", candidate.Introspectors, want)
	}
}
