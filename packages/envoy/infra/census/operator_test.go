package census

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
	"github.com/stretchr/testify/require"
)

func holdKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return public, private
}

func signedRelease(t *testing.T, key ed25519.PrivateKey, gen int64) natsholdwire.Read {
	t.Helper()
	signedAt := wtime().Add(-2 * time.Hour)
	sig, err := signedrecord.Sign(key, signedrecord.HoldRow(uint64(gen), "released", "", signedAt))
	require.NoError(t, err)
	at := signedAt.Format(time.RFC3339Nano)
	return natsholdwire.Read{
		Row: natsholdwire.Row{Gen: gen, Phase: "released", Reason: "the operator released the hold", UpdatedAt: at, UpdatedBy: "operator", SignedAt: at, Sig: sig},
		Now: wtime().Format(time.RFC3339Nano), Effective: natsholdwire.Effective{Phase: "released", At: at},
	}
}

func answerHold(t *testing.T, w *startWorld, read natsholdwire.Read) {
	t.Helper()
	body, err := json.Marshal(read)
	require.NoError(t, err)
	w.fixture.SetHoldResponse(http.StatusOK, body)
}

func operatorWorld(t *testing.T, keys ...ed25519.PublicKey) *startWorld {
	t.Helper()
	w := newStartWorld(t)
	credential, err := OperatorReader(w.fixture.CredentialsFile, w.fixture.ReaderServiceAccount, "operators", "envoy-operator", w.fixture.BrokerAudience, keys)
	require.NoError(t, err)
	w.req.Credential = credential
	w.fixture.SetHoldOperator("operators", "envoy-operator")
	return w
}

func TestOperatorRowVerifiesItsSignature(t *testing.T) {
	t.Parallel()
	operator, operatorKey := holdKey(t)
	retired, _ := holdKey(t)
	_, strangerKey := holdKey(t)
	signed := signedRelease(t, operatorKey, 7)
	strangers := signed
	strangers.Sig = signedRelease(t, strangerKey, 7).Sig
	otherGen := signed
	otherGen.Sig = signedRelease(t, operatorKey, 8).Sig
	for _, row := range []struct {
		name string
		read natsholdwire.Read
		want ReasonCode
	}{
		{"the operator's signed row", signed, ""},
		{"the row signed by a key the operator does not hold", strangers, ReasonHoldUnreadable},
		{"the operator's signature over another gen", otherGen, ReasonHoldUnreadable},
		{"a negative gen the operator signed as its uint64", signedRelease(t, operatorKey, -1), ReasonHoldUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := operatorWorld(t, retired, operator)
			answerHold(t, w, row.read)
			result := w.run(t)
			if row.want == "" {
				require.NotNil(t, result.Reading)
				require.Equal(t, 2, w.fixture.Effects().HoldReads)
				return
			}
			noReading(t, result, row.want)
			require.Equal(t, 1, w.fixture.Effects().HoldReads, "the route admitted the operator and answered the row")
		})
	}
}

func TestOperatorRequiresSnapshotAcknowledgmentWithItsLocalSignatureCheck(t *testing.T) {
	t.Parallel()
	for _, acknowledged := range []bool{true, false} {
		t.Run(fmt.Sprintf("acknowledged=%v", acknowledged), func(t *testing.T) {
			t.Parallel()
			public, private := holdKey(t)
			w := operatorWorld(t, public)
			read := signedRelease(t, private, 7)
			reads := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/v1/nats-hold" {
					return false
				}
				require.Equal(t, []string{"1"}, r.Header.Values(natsholdwire.SnapshotHeader))
				reads++
				if acknowledged {
					out.Header().Set(natsholdwire.SnapshotHeader, "1")
				}
				response(out, http.StatusOK, read)
				return true
			}
			result := w.run(t)
			if acknowledged {
				require.NotNil(t, result.Reading)
				require.Equal(t, 2, reads)
			} else {
				noReading(t, result, ReasonHoldUnreadable)
				require.Contains(t, result.NoReading.Message, "acknowledgment")
				require.Equal(t, 1, reads)
				require.Zero(t, w.fixture.Effects().Jobs)
			}
		})
	}
}
