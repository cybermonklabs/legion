package judge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// digestVectors are c-replay-gate's literal vectors: a guidance and the digest of its exact bytes,
// a trailing space and a non-ASCII guidance among them.
var digestVectors = []struct{ guidance, want string }{
	{"abc", "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	{"abc ", "sha256:5488613c42b0d34d60f7aa9e94be317a3ee102a2bbd91ccc73cc79fbc2269955"},
	{"résumé", "sha256:e9f7b5b696661e938834cbc285688cfa43371150ee5261b47b7d60f6ed73a6f5"},
}

// TestTheGuidanceDigestIsOfTheExactBytes: a guidance's digest is "sha256:" and the lowercase hex
// of the SHA-256 of its exact bytes, nothing trimmed, nothing normalised: the literal vectors of
// c-replay-gate. The judge's Digest and cipherd's own rule (requests.GuidanceDigest) give the same
// string, and so do the held answer and the scopes route of a real cipherd for a key whose guidance
// is each vector (the replay's report and the admitted-keys file hold Digest's string, which
// replay's tests read). Serve compares the held key's guidance with the admitted-keys file by that
// string, so one byte more in the guidance between the poll and the read again gives no model
// call: the request goes to its person on the admitted check.
func TestTheGuidanceDigestIsOfTheExactBytes(t *testing.T) {
	t.Parallel()
	t.Run("the judge's digest and cipherd's", func(t *testing.T) {
		for _, row := range digestVectors {
			if got := Digest([]byte(row.guidance)); got != row.want {
				t.Errorf("Digest(%q) = %s; want %s", row.guidance, got, row.want)
			}
			if got := requests.GuidanceDigest(row.guidance); got != row.want {
				t.Errorf("requests.GuidanceDigest(%q) = %s; want %s", row.guidance, got, row.want)
			}
		}
	})

	t.Run("the held answer and the scopes route of a real cipherd", func(t *testing.T) {
		st := storetest.Open(t)
		secrets := make([]memory.Secret, 0, len(digestVectors))
		names := make([]string, 0, len(digestVectors))
		for i, row := range digestVectors {
			name := []string{"KEY_ABC", "KEY_ABC_SPACE", "KEY_RESUME"}[i]
			names = append(names, name)
			secrets = append(secrets, policytest.Judged(policytest.Secret(name, testApprover, policy.TierHuman, "value-"+name), 900, row.guidance))
		}
		local := memory.New(secrets...)
		rig := newBrokerRig(t, st, local, policytest.BoundCurrent(t, local, st))
		for i, row := range digestVectors {
			recordID, _ := rig.hold(t, names[i], testIssue+": run the broker's own tests", 600)
			held, err := rig.client.Record(t.Context(), recordID)
			if err != nil {
				t.Fatalf("the held answer of %s: %v", names[i], err)
			}
			if len(held.Keys) != 1 || held.Keys[0].Guidance != row.guidance || held.Keys[0].GuidanceDigest != row.want {
				t.Errorf("the held answer gives %s as %+v; want its guidance %q with the digest %s", names[i], held.Keys, row.guidance, row.want)
			}
			if scope := rig.scope(t, names[i]); scope.GuidanceDigest != row.want {
				t.Errorf("the scopes route gives %s the digest %s; want %s", names[i], scope.GuidanceDigest, row.want)
			}
		}
	})

	t.Run("one byte more in the guidance gives no model call", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		opts := testOptions(t, dispatch, model, broker)
		retag(broker, &opts, judgedPolicy(t, digestVectors[0].guidance))
		moved := judgedPolicy(t, digestVectors[1].guidance)
		broker.onRecord = func() {
			broker.mu.Lock()
			defer broker.mu.Unlock()
			broker.policy = moved
		}
		New(t.Context(), opts).consider(t.Context(), broker.request(pending()))
		v := theOneRow(t, broker)
		if model.asked() != 0 || asked(v) {
			t.Errorf("the model got %d calls for a key whose guidance gained a byte; want none", model.asked())
		}
		if failed, detail := failedCheck(t, v), failedDetail(t, v); failed != checkAdmitted || !strings.Contains(detail, digestVectors[0].want) || !strings.Contains(detail, digestVectors[1].want) {
			t.Errorf("the verdict names %q failing with %q; want %q, naming the admitted digest %s and the guidance's now, %s", failed, detail, checkAdmitted, digestVectors[0].want, digestVectors[1].want)
		}
	})
}

// scope is GET /v1/judge/scopes's answer for name, as the caller judge reads it.
func (r *brokerRig) scope(t *testing.T, name string) wire.JudgeKey {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.url+"/v1/judge/scopes?name="+name, nil)
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := r.client.Token.Read()
	request.Header.Set("Authorization", "Bearer "+bearer)
	answer, err := r.client.HTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	var key wire.JudgeKey
	if answer.StatusCode != http.StatusOK || json.NewDecoder(answer.Body).Decode(&key) != nil {
		t.Fatalf("GET /v1/judge/scopes?name=%s = %d; want 200 with the key's facts", name, answer.StatusCode)
	}
	return key
}

// TestThePromptDigestIsOfThePromptThenTheSchema: the prompt digest is Digest of systemPrompt's
// bytes followed by finalSchema's, so a change of either moves it.
func TestThePromptDigestIsOfThePromptThenTheSchema(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte(systemPrompt + string(finalSchema)))
	if want := "sha256:" + hex.EncodeToString(sum[:]); PromptDigest() != want {
		t.Errorf("PromptDigest() = %s; want %s, the digest of systemPrompt then finalSchema", PromptDigest(), want)
	}
}
