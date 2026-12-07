// packages/envoy/internal/cipher/proxy/github_meter_test.go
// The airlock's GitHub calls on the process's meter (githubmeter): the profile rig's broker, a
// real requests.Machine on a schema of its own, whose two GitHub minters register on one meter
// each token they mint or read, its proxy built on that meter (Options.GitHubMeter), and the
// GitHub stand-in over TLS behind GitHub's two API hosts. Each row reads the meter's stop line of
// its call's installation, which carries the calls and the content writes the meter counted there
// by consumer: airlock, the name the call was carried under, and the grant's runner, here the
// name of the ServiceAccount a person's pod runs as.
package proxy

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/githubmeter"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The pod these rows' grants are released to: a person's pod, which BROKER_POD_OPERATORS maps
// to profileOperator, running as the ServiceAccount whose name is the runner of every call its
// grants carry.
const (
	meterPodAccount = "system:serviceaccount:legion:legion-implementer"
	meterPodService = "person-ada"
	meterRunner     = "legion-implementer"
)

// The profiles of these rows: GITHUB_WRITE, a profile of profileSource's App on ada that may
// write commit statuses, and GITHUB_INSTALLATIONS, a profile of mintedSource's stored tokens.
const (
	meterWrite  = "GITHUB_WRITE"
	meterStored = "GITHUB_INSTALLATIONS"
)

// meterKindsJSON is the kinds part of these rows' profiles files: the github kind on GitHub's API
// host and its uploads host, with no allow of its own.
const meterKindsJSON = `[{"name": "` + profileKind + `", "hosts": ["` + gitHubHost + `", "` + gitHubUploadsHost + `"], "ways": ["swap", "mint"]}]`

// meterFile is the profiles file of these rows: meterWrite, as one value token of ada's
// installation, and meterStored, ada's stored token where the target names ada.
var meterFile = policytest.KindsFileOf(meterKindsJSON,
	`{"name": "`+meterWrite+`", "source": "`+profileSource+`", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read", "statuses": "write"}, "value": "token"}}`,
	`{"name": "`+meterStored+`", "source": "`+mintedSource+`", "github": {"accounts": ["acme", "ada"], "permissions": `+readOnly+`, "value": "token"}}`,
)

// meterWorld is the world of these rows: the App behind the github kind by its proxy tag, the
// stand-in answering as GitHub's two API hosts, with an ETag on each answer to a GET, so the
// airlock's conditional store reads GitHub's own 304, and ada's installation holding statuses at
// write beside contents and metadata.
func meterWorld() profileWorld {
	return profileWorld{
		stored: []memory.Secret{policytest.Proxied(policytest.TypeSecret(profileSource, profileOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)},
		person: profileOperator,
		hosts:  []string{gitHubHost, gitHubUploadsHost},
		github: proxyrulestest.GitHubOptions{
			Installations: profileInstallations, DistinctTokens: true, ETags: true,
			Permissions: map[string]map[string]string{"ada": {"contents": "read", "metadata": "read", "statuses": "write"}},
		},
	}
}

// meterLog is what the rig's meter writes its lines to: each a JSON record, as cipherd's handler
// writes them, kept whole.
type meterLog struct {
	mu      sync.Mutex
	written bytes.Buffer
}

func (l *meterLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written.Write(p)
}

func (l *meterLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written.String()
}

// meterLine is the part of one github_rate_reading line these rows read: whose it is, whether it
// is the stop line, and the calls and content writes the meter counted in the installation's core
// window, by consumer.
type meterLine struct {
	Msg            string         `json:"msg"`
	InstallationID string         `json:"installation_id"`
	Final          bool           `json:"final"`
	CoreOwn        map[string]int `json:"core_own"`
	CoreOwnWrites  map[string]int `json:"core_own_writes"`
}

// meterRig is the profile rig with a meter: the proxy built on it, the broker's minters
// registering on it, and the session asking for the profiles a person's pod of meterPodAccount.
type meterRig struct {
	*profileRig
	meter *githubmeter.Meter
	log   *meterLog
}

// newMeterRig is newProfileRig over meterWorld and meterFile with a meter of its own, whose lines
// go to the rig's log, given to the proxy, and the rig's broker in place of the one newProfileRig
// built: the same broker, its github-app minter aimed at the plain stand-in and its
// github-installations minter both on the meter, and BROKER_POD_OPERATORS mapping
// meterPodAccount to profileOperator, whose pod's session asks in place of newProfileRig's.
// stored is put in the broker's store before it loads its policy.
func newMeterRig(t *testing.T, stored ...func(pr *profileRig) memory.Secret) *meterRig {
	t.Helper()
	log := &meterLog{}
	// No source: the meter reads nothing of GitHub, and its stop line names the installations
	// whose tokens the minters registered.
	meter := githubmeter.New(githubmeter.Options{Log: slog.New(slog.NewJSONHandler(log, nil))})
	pr := newProfileRig(t, meterFile, meterWorld(), Options{GitHubMeter: meter})
	for _, secret := range stored {
		pr.local.Put(secret(pr))
	}
	m := pr.machine(t, meterFile)
	m.Minters = map[string]requests.Minter{
		policy.TypeGitHubApp:           secrets.GitHubApp{Base: pr.minting.URL(), Meter: meter}.Mint,
		policy.TypeGitHubInstallations: secrets.GitHubInstallations{Meter: meter}.Mint,
	}
	m.PodOperators = map[string]string{meterPodAccount: profileOperator}
	pr.grants.machine.Store(m)
	pr.enrollmentID, pr.key = enrolPersonPod(t, pr.st, profileOperator, meterPodAccount)
	return &meterRig{profileRig: pr, meter: meter, log: log}
}

// enrolPersonPod writes the rows a person's pod writes when its token login enrols it, as
// requests' person-pod rows write them: a launcher credential of person, of a login service of
// person's own, whose subject is account and whose pod is the pod's, and a live pod enrollment
// under it of person and account. It answers the enrollment and the key its requests are signed
// with.
func enrolPersonPod(t *testing.T, st *store.Store, person, account string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	podUID, credentialID, enrollmentID := uuid.NewString(), uuid.New(), uuid.NewString()
	host := strings.ReplaceAll(strings.TrimPrefix(account, "system:serviceaccount:"), ":", "/")
	if _, err := st.Pool.Exec(t.Context(), `insert into launcher_credentials (id, operator, service, host, subject, pod_uid, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,$3,$4,$5,$6,$7,'{}'::jsonb, now() + interval '1 hour')`, credentialID, person, meterPodService, host, account, podUID, uuid.NewString()); err != nil {
		t.Fatalf("insert the launcher credential of %s's pod: %v", person, err)
	}
	if _, err := st.Pool.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at)
		values ($1,'pod',$2,$3,$4,$5,$6, now() + interval '1 hour')`, enrollmentID, podUID, person, thumbprint, account, credentialID); err != nil {
		t.Fatalf("insert the enrollment of %s's pod: %v", person, err)
	}
	return enrollmentID, key
}

// stopLine ends the rig's meter as cipherd's stop does (BeginLast, then its finish) and answers
// the one line it wrote of installation, failing t unless it wrote exactly one, the stop line.
func (r *meterRig) stopLine(t *testing.T, installation string) meterLine {
	t.Helper()
	r.meter.BeginLast()()
	var of []meterLine
	for written := range strings.Lines(r.log.String()) {
		var line meterLine
		if err := json.Unmarshal([]byte(written), &line); err != nil {
			t.Fatalf("the meter wrote a line that is no JSON object: %q", written)
		}
		if line.Msg == githubrate.Msg && line.InstallationID == installation {
			of = append(of, line)
		}
	}
	if len(of) != 1 || !of[0].Final {
		t.Fatalf("the meter wrote %+v of installation %s; want its one stop line:\n%s", of, installation, r.log.String())
	}
	return of[0]
}

// window is the stand-in's open window of installation, failing t unless it has one.
func (r *meterRig) window(t *testing.T, installation string) proxyrulestest.GitHubWindow {
	t.Helper()
	for _, window := range r.stand.Windows() {
		if window.Installation == installation && window.Open {
			return window
		}
	}
	t.Fatalf("the stand-in holds no open window of installation %s: %+v", installation, r.stand.Windows())
	return proxyrulestest.GitHubWindow{}
}

// requireCounted fails t unless the line counts calls calls and writes writes under consumer and
// nothing under any other, and the stand-in's open window of the installation counts the same.
func requireCounted(t *testing.T, line meterLine, window proxyrulestest.GitHubWindow, consumer string, calls, writes int) {
	t.Helper()
	if want := map[string]int{consumer: calls}; !maps.Equal(line.CoreOwn, want) {
		t.Errorf("the stop line of installation %s counts core_own %v; want %v", line.InstallationID, line.CoreOwn, want)
	}
	wantWrites := map[string]int{}
	if writes > 0 {
		wantWrites[consumer] = writes
	}
	if !maps.Equal(line.CoreOwnWrites, wantWrites) {
		t.Errorf("the stop line of installation %s counts core_own_writes %v; want %v", line.InstallationID, line.CoreOwnWrites, wantWrites)
	}
	if window.Calls != calls || window.Writes != writes {
		t.Errorf("the stand-in counted %d calls and %d writes of installation %s; want %d and %d, what the meter counted", window.Calls, window.Writes, line.InstallationID, calls, writes)
	}
}

// TestAirlockCallsAreCountedUnderTheirConsumer: the airlock's transport to GitHub's API hosts is
// the meter's (githubmeter.Meter.AirlockTransport), below every other transport of the chain, and
// each call it carries goes out under the consumer airlock:<name>:<runner>, the runner a pod's
// ServiceAccount name. A POST to the API host counts one call and one write under
// airlock:GITHUB_WRITE:legion-implementer. A GET the conditional store revalidates is answered
// GitHub's own 304, which the meter counts no call for, so two GETs of one repository count one
// call. A stored github-installations token the broker read is counted under its installation.
// A POST to uploads.github.com, which the kind binds beside the API host, counts a call and a
// write. In each row the stand-in's window of the installation counts what the meter counted.
//
// The named reverts: take the meter's transport off the airlock's (gitHubUpstream as upstream),
// and nothing is counted; put it above githubConditionalTransport, and the second GET, which the
// store serves, counts a call too; build the github-installations minter on no meter, and the
// stored token's call is counted under no installation.
func TestAirlockCallsAreCountedUnderTheirConsumer(t *testing.T) {
	ada := strconv.FormatInt(profileInstallations["ada"], 10)
	write := "airlock:" + meterWrite + ":" + meterRunner

	t.Run("a POST counts a call and a write under its consumer", func(t *testing.T) {
		r := newMeterRig(t)
		_, released := r.grant(t, meterWrite, "")
		held := placeholderOf(t, released, meterWrite, requests.SlotValue)
		answer, body := r.do(r.client(released.ProxyPassword), http.MethodPost, "https://"+gitHubHost+"/repos/ada/proofs/statuses/"+proxyrulestest.GitHubCommitSHA,
			`{"state": "success", "context": "meter"}`, "Authorization", "Bearer "+held)
		if answer.StatusCode != http.StatusCreated {
			t.Fatalf("POST a commit status through the proxy = %d %s; want 201", answer.StatusCode, body)
		}
		requireCounted(t, r.stopLine(t, ada), r.window(t, ada), write, 1, 1)
	})

	t.Run("a GET GitHub answers 304 is not counted", func(t *testing.T) {
		r := newMeterRig(t)
		_, released := r.grant(t, meterWrite, "")
		held := placeholderOf(t, released, meterWrite, requests.SlotValue)
		client := r.client(released.ProxyPassword)
		var first string
		for i := range 2 {
			answer, body := r.get(client, "https://"+gitHubHost+profileRepository, "Authorization", "Bearer "+held)
			if answer.StatusCode != http.StatusOK {
				t.Fatalf("GET %s through the proxy, call %d = %d %s; want 200", profileRepository, i+1, answer.StatusCode, body)
			}
			if i == 0 {
				first = body
			} else if body != first {
				t.Fatalf("the second GET of %s answered %q; want the stored body %q", profileRepository, body, first)
			}
		}
		if calls := r.logs.callsAtLeast(t, 2); calls[1].fields["cache"] != "revalidated" || calls[1].fields["upstream_status"] != int64(http.StatusNotModified) {
			t.Fatalf("the second GET's line = %v; want the store revalidated by GitHub's own 304", calls[1].fields)
		}
		requireCounted(t, r.stopLine(t, ada), r.window(t, ada), write, 1, 0)
	})

	t.Run("a stored github-installations token the broker read is counted under its installation", func(t *testing.T) {
		var adaToken string
		r := newMeterRig(t, func(pr *profileRig) memory.Secret {
			var value string
			value, adaToken = mintAhead(t, pr.minting)
			return policytest.Proxied(policytest.TypeSecret(mintedSource, profileOperator, policy.TierAgent, policy.TypeGitHubInstallations, value), profileKind)
		})
		_, released := r.grant(t, meterStored, "https://github.com/ada")
		held := placeholderOf(t, released, meterStored, requests.SlotValue)
		from := len(r.requests())
		answer, body := r.get(r.client(released.ProxyPassword), "https://"+gitHubHost+profileRepository, "Authorization", "Bearer "+held)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("GET %s through the proxy = %d %s; want 200, the stand-in reading the stored token", profileRepository, answer.StatusCode, body)
		}
		if carried := r.upstream(from); len(carried) != 1 || carried[0].Header.Get("Authorization") != "Bearer "+adaToken {
			t.Fatalf("the stand-in was sent %+v; want one call carrying ada's stored token", carried)
		}
		requireCounted(t, r.stopLine(t, ada), r.window(t, ada), "airlock:"+meterStored+":"+meterRunner, 1, 0)
	})

	t.Run("a POST to uploads.github.com counts a call and a write", func(t *testing.T) {
		r := newMeterRig(t)
		_, released := r.grant(t, meterWrite, "")
		held := placeholderOf(t, released, meterWrite, requests.SlotValue)
		from := len(r.requests())
		r.do(r.client(released.ProxyPassword), http.MethodPost, "https://"+gitHubUploadsHost+"/repos/ada/proofs/releases/1/assets?name=proof.txt",
			"a release asset", "Authorization", "Bearer "+held)
		if carried := r.upstream(from); len(carried) != 1 || carried[0].Host != gitHubUploadsHost {
			t.Fatalf("the stand-in was sent %+v; want one call to %s", carried, gitHubUploadsHost)
		}
		requireCounted(t, r.stopLine(t, ada), r.window(t, ada), write, 1, 1)
	})
}
